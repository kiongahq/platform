package httpapi

import (
	"net/http"
	"strings"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// pipelineRunView is a run as the run endpoints return it: the stored run,
// with owner_subject presented for the caller (see ownerLabels), plus
// owner_label, a display name for the owner resolved at read time. Nothing
// here is stored.
type pipelineRunView struct {
	api.PipelineRun
	OwnerLabel string `json:"owner_label,omitempty"`
}

// userDirectoryPath is the endpoint that lists every person's access profile,
// email included. Whoever may read it may see any owner's email.
const userDirectoryPath = "/api/v1/admin/users"

// cancelledBy is the run log line the store writes when a run is cancelled,
// followed by who cancelled it.
const cancelledBy = "Run cancelled by "

// runOwnerSubject is who a new run belongs to: the caller's subject, never
// their token email, so the email stays behind the owner_label rule. Without
// a subject it falls back to the actor header, as actor does.
func runOwnerSubject(r *http.Request) string {
	if value, ok := auth.PrincipalFrom(r.Context()); ok && value.Subject != "" {
		return value.Subject
	}
	if value := strings.TrimSpace(r.Header.Get("X-Kionga-Actor")); value != "" {
		return value
	}
	return "anonymous"
}

// ownerLabels presents a run's owner to one caller without widening who can
// see an email.
//
// owner_label resolves owner_subject to a display label:
//
//   - a caller who may read the user directory (GET /api/v1/admin/users:
//     administrators and operators) gets the email on the owner's access
//     profile;
//   - the owner gets their own email;
//   - everyone else, project co-members included, gets owner_subject
//     unchanged, because no endpoint they can call maps a subject to an email.
//
// An owner with no access profile, or a profile without an email, is labelled
// with owner_subject.
//
// New runs store the submitter's subject. Runs recorded before that stored
// the submitter's token email when the token carried one. Those rows are not
// rewritten; they are resolved here instead. A stored owner is such a legacy
// email when it looks like an email, is not the caller's subject and is not
// the subject of an access profile. For a legacy email:
//
//   - the caller whose token email or profile email it is, is the owner:
//     owner_subject is presented as their subject, so "is this my run"
//     matches, and owner_label is their email;
//   - otherwise, when exactly one access profile carries that email (compared
//     without case), owner_subject is presented as that profile's subject and
//     labelled by the rule above;
//   - otherwise a directory reader gets the stored email in both fields, and
//     everyone else gets neither field: the email is never returned to them.
//
// The same mapping applies to the "Run cancelled by <email>" log line older
// cancellations wrote.
type ownerLabels struct {
	store     store.Repository
	caller    auth.Principal
	directory bool
	emails    map[string]string
	profiles  map[string]bool
	byEmail   map[string]string
}

func (s *Server) ownerLabelsFor(r *http.Request) *ownerLabels {
	caller := principal(r)
	return &ownerLabels{store: s.store, caller: caller, directory: auth.Allowed(caller, http.MethodGet, userDirectoryPath)}
}

// profile loads a subject's access profile once per request.
func (o *ownerLabels) profile(subject string) {
	if o.emails == nil {
		o.emails, o.profiles = map[string]string{}, map[string]bool{}
	}
	if _, known := o.profiles[subject]; known {
		return
	}
	access, err := o.store.AccessFor(subject)
	o.profiles[subject] = err == nil
	if err == nil {
		o.emails[subject] = access.Email
	}
}

// profileEmail returns the email on a subject's access profile, or "".
func (o *ownerLabels) profileEmail(subject string) string {
	o.profile(subject)
	return o.emails[subject]
}

// hasProfile reports whether subject is the subject of an access profile.
func (o *ownerLabels) hasProfile(subject string) bool {
	o.profile(subject)
	return o.profiles[subject]
}

// subjectForEmail returns the subject of the one access profile whose email
// is email (compared without case), or "" when none or several match.
func (o *ownerLabels) subjectForEmail(email string) string {
	if o.byEmail == nil {
		o.byEmail = map[string]string{}
		ambiguous := map[string]bool{}
		// Without the list nobody matches, which shows less, never more.
		profiles, _ := o.store.UserAccess()
		for _, access := range profiles {
			key := strings.ToLower(strings.TrimSpace(access.Email))
			if key == "" || access.Subject == "" {
				continue
			}
			if previous, seen := o.byEmail[key]; seen && previous != access.Subject {
				ambiguous[key] = true
			}
			o.byEmail[key] = access.Subject
		}
		for key := range ambiguous {
			o.byEmail[key] = ""
		}
	}
	return o.byEmail[strings.ToLower(email)]
}

// looksLikeEmail is true for local@domain with both parts present.
func looksLikeEmail(value string) bool {
	at := strings.LastIndex(value, "@")
	return at > 0 && at < len(value)-1
}

// legacy reports whether a stored owner is a token email recorded before runs
// stored subjects (see ownerLabels).
func (o *ownerLabels) legacy(owner string) bool {
	return looksLikeEmail(owner) && owner != o.caller.Subject && !o.hasProfile(owner)
}

// callerEmail is the caller's token email, else their profile email.
func (o *ownerLabels) callerEmail() string {
	if o.caller.Email != "" {
		return o.caller.Email
	}
	if o.caller.Subject == "" {
		return ""
	}
	return o.profileEmail(o.caller.Subject)
}

// subject maps a stored owner to the owner_subject this caller receives; ""
// means the caller receives no owner.
func (o *ownerLabels) subject(owner string) string {
	if owner == "" || !o.legacy(owner) {
		return owner
	}
	if o.caller.Subject != "" && strings.EqualFold(owner, o.callerEmail()) {
		return o.caller.Subject
	}
	if subject := o.subjectForEmail(owner); subject != "" {
		return subject
	}
	if o.directory {
		return owner
	}
	return ""
}

// label is owner_label for an owner_subject as subject presents it.
func (o *ownerLabels) label(owner string) string {
	if owner == "" {
		return ""
	}
	if o.caller.Subject != "" && owner == o.caller.Subject {
		if email := o.callerEmail(); email != "" {
			return email
		}
		return owner
	}
	if o.directory {
		if email := o.profileEmail(owner); email != "" {
			return email
		}
	}
	return owner
}

// logs rewrites a legacy "Run cancelled by <email>" line with subject. It
// copies the slice only when a line changes.
func (o *ownerLabels) logs(items []api.RunLog) []api.RunLog {
	var out []api.RunLog
	for i, item := range items {
		by, found := strings.CutPrefix(item.Message, cancelledBy)
		if !found || !o.legacy(by) {
			continue
		}
		message := "Run cancelled"
		if subject := o.subject(by); subject != "" {
			message = cancelledBy + subject
		}
		if out == nil {
			out = append([]api.RunLog(nil), items...)
		}
		out[i].Message = message
	}
	if out == nil {
		return items
	}
	return out
}

// audit presents the actor of pipeline run events the way owner_subject is
// presented: the audit trail records the actor's token email, and a run's
// submitter is its owner, so a caller who may not see the owner's email must
// not read it there either. Other events are returned unchanged.
func (o *ownerLabels) audit(items []api.AuditEvent) []api.AuditEvent {
	if o.directory {
		return items
	}
	out := make([]api.AuditEvent, 0, len(items))
	for _, item := range items {
		if item.Resource == "pipeline_run" {
			item.Actor = o.subject(item.Actor)
		}
		out = append(out, item)
	}
	return out
}

func (o *ownerLabels) run(run api.PipelineRun) pipelineRunView {
	run.OwnerSubject = o.subject(run.OwnerSubject)
	run.Logs = o.logs(run.Logs)
	return pipelineRunView{PipelineRun: run, OwnerLabel: o.label(run.OwnerSubject)}
}

func (o *ownerLabels) runs(items []api.PipelineRun) []pipelineRunView {
	out := make([]pipelineRunView, 0, len(items))
	for _, item := range items {
		out = append(out, o.run(item))
	}
	return out
}

// present returns runs with owner_subject and logs as this caller may see
// them, for responses that carry plain runs (the dashboard).
func (o *ownerLabels) present(items []api.PipelineRun) []api.PipelineRun {
	out := make([]api.PipelineRun, 0, len(items))
	for _, item := range items {
		out = append(out, o.run(item).PipelineRun)
	}
	return out
}
