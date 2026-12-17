package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/pkg/api"
)

// ownerFixture adds runs owned by different people to the first project.
// Stored owners:
//
//   - user-1: a subject whose profile email is user-1@example.com;
//   - ghost: a subject with no access profile;
//   - someone@corp.example: a legacy token email no profile carries, on a
//     run whose log names the same email as its canceller;
//   - USER-1@example.com: a legacy token email that is user-1's profile email
//     in another case;
//   - dup@example.com: a legacy token email two profiles carry.
type ownerFixture struct {
	*iamFixture
	byOwner map[string]string
}

const (
	legacyUnknown = "someone@corp.example"
	legacyUser1   = "USER-1@example.com"
	legacyShared  = "dup@example.com"
)

func newOwnerFixture(t *testing.T) *ownerFixture {
	t.Helper()
	f := &ownerFixture{iamFixture: newIAMFixture(t), byOwner: map[string]string{}}
	f.provision("user-2", "user", []string{f.p1}, "overview", "projects", "pipelines")
	for _, subject := range []string{"dup-a", "dup-b"} {
		if _, err := f.repo.UpsertUserAccess(subject, api.UpsertUserAccessRequest{Email: legacyShared, Role: "user", Services: []string{"pipelines"}, Compute: api.ComputeGrant{Profile: "starter"}}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	for _, owner := range []string{"user-1", "ghost", legacyUnknown, legacyUser1, legacyShared} {
		// Stored the way the store recorded owners before runs kept subjects.
		run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, Name: "train"}, owner)
		if err != nil {
			t.Fatal(err)
		}
		f.byOwner[owner] = run.ID
	}
	if _, err := f.repo.CancelRun(f.byOwner[legacyUnknown], legacyUnknown, legacyUnknown); err != nil {
		t.Fatal(err)
	}
	return f
}

type presented struct{ subject, label string }

func (f *ownerFixture) call(caller auth.Principal, method, path string) *httptest.ResponseRecorder {
	f.t.Helper()
	request := newTestRequest(method, path, nil)
	request = request.WithContext(auth.WithPrincipal(request.Context(), caller))
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

// labels returns owner_subject and owner_label by stored owner, from the list
// and (checked to agree) from each run's detail response.
func (f *ownerFixture) labels(caller auth.Principal) map[string]presented {
	f.t.Helper()
	get := func(path string) *httptest.ResponseRecorder {
		response := f.call(caller, http.MethodGet, path)
		expectStatus(f.t, response, http.StatusOK, caller.Subject+" "+path)
		return response
	}
	owners := map[string]string{}
	for owner, id := range f.byOwner {
		owners[id] = owner
	}
	out := map[string]presented{}
	for _, run := range decodeBody[[]pipelineRunView](f.t, get("/api/v1/pipelines/runs")) {
		owner, known := owners[run.ID]
		if !known {
			continue
		}
		detail := decodeBody[pipelineRunView](f.t, get("/api/v1/pipelines/runs/"+run.ID))
		if detail.OwnerLabel != run.OwnerLabel || detail.OwnerSubject != run.OwnerSubject {
			f.t.Fatalf("%s: list says %q/%q, detail says %q/%q", run.ID, run.OwnerSubject, run.OwnerLabel, detail.OwnerSubject, detail.OwnerLabel)
		}
		out[owner] = presented{run.OwnerSubject, run.OwnerLabel}
	}
	if len(out) != len(f.byOwner) {
		f.t.Fatalf("%s sees %d of %d fixture runs", caller.Subject, len(out), len(f.byOwner))
	}
	return out
}

func TestRunOwnerLabelFollowsWhoMayReadTheUserDirectory(t *testing.T) {
	f := newOwnerFixture(t)
	f.provision("ops-1", "operator", nil, "pipelines")
	f.provision("eng-1", "engineer", nil, "pipelines")
	f.provision("view-1", "viewer", nil, "pipelines")
	f.provision("sub-9", "user", []string{f.p1}, "pipelines")

	directory := map[string]presented{
		"user-1":      {"user-1", "user-1@example.com"},
		"ghost":       {"ghost", "ghost"},
		legacyUnknown: {legacyUnknown, legacyUnknown},
		legacyUser1:   {"user-1", "user-1@example.com"},
		legacyShared:  {legacyShared, legacyShared},
	}
	coMember := map[string]presented{
		"user-1":      {"user-1", "user-1"},
		"ghost":       {"ghost", "ghost"},
		legacyUnknown: {"", ""},
		legacyUser1:   {"user-1", "user-1"},
		legacyShared:  {"", ""},
	}
	for _, tc := range []struct {
		name   string
		caller auth.Principal
		want   map[string]presented
	}{
		{"administrator", auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}, directory},
		{"operator", auth.Principal{Subject: "ops-1", Roles: []string{auth.RoleUser}}, directory},
		{"project co-member", auth.Principal{Subject: "user-2", Roles: []string{auth.RoleUser}}, coMember},
		{"engineer", auth.Principal{Subject: "eng-1", Roles: []string{auth.RoleUser}}, coMember},
		{"viewer", auth.Principal{Subject: "view-1", Roles: []string{auth.RoleUser}}, coMember},
		{"machine identity", auth.Principal{Subject: "runner", Roles: []string{auth.RoleService}}, coMember},
		// The owner is matched on a legacy email by their profile email,
		// without case, and owner_subject becomes their subject.
		{"owner without a token email", auth.Principal{Subject: "user-1", Roles: []string{auth.RoleUser}}, map[string]presented{
			"user-1": {"user-1", "user-1@example.com"}, "ghost": {"ghost", "ghost"}, legacyUnknown: {"", ""},
			legacyUser1: {"user-1", "user-1@example.com"}, legacyShared: {"", ""}}},
		{"owner with a token email", auth.Principal{Subject: "user-1", Email: "u1@idp.example", Roles: []string{auth.RoleUser}}, map[string]presented{
			"user-1": {"user-1", "u1@idp.example"}, "ghost": {"ghost", "ghost"}, legacyUnknown: {"", ""},
			legacyUser1: {"user-1", "u1@idp.example"}, legacyShared: {"", ""}}},
		// A project member whose token email is the legacy owner is the
		// owner, though no profile carries that email.
		{"legacy owner by token email", auth.Principal{Subject: "sub-9", Email: legacyUnknown, Roles: []string{auth.RoleUser}}, map[string]presented{
			"user-1": {"user-1", "user-1"}, "ghost": {"ghost", "ghost"}, legacyUnknown: {"sub-9", legacyUnknown},
			legacyUser1: {"user-1", "user-1"}, legacyShared: {"", ""}}},
	} {
		got := f.labels(tc.caller)
		for owner, want := range tc.want {
			if got[owner] != want {
				t.Errorf("%s: owner %q presented as %+v, want %+v", tc.name, owner, got[owner], want)
			}
		}
	}
}

// emails are the owner emails a caller without directory access must never
// receive, compared without case.
var ownerEmails = []string{"user-1@example.com", legacyUnknown, legacyShared}

func assertNoOwnerEmail(t *testing.T, who, where, body string) {
	t.Helper()
	for _, email := range ownerEmails {
		if strings.Contains(strings.ToLower(body), strings.ToLower(email)) {
			t.Fatalf("%s received %s in %s: %s", who, email, where, body)
		}
	}
}

func TestRunOwnerEmailNeverReachesCoMembers(t *testing.T) {
	f := newOwnerFixture(t)
	f.provision("eng-1", "engineer", nil, "pipelines")
	f.provision("view-1", "viewer", nil, "pipelines")
	for _, caller := range []string{"user-2", "eng-1", "view-1"} {
		who := auth.Principal{Subject: caller, Roles: []string{auth.RoleUser}}
		for _, path := range []string{"/api/v1/pipelines/runs", "/api/v1/dashboard?project_id=" + f.p1} {
			response := f.call(who, http.MethodGet, path)
			expectStatus(t, response, http.StatusOK, caller+" "+path)
			assertNoOwnerEmail(t, caller, path, response.Body.String())
		}
		for _, id := range f.byOwner {
			response := f.call(who, http.MethodGet, "/api/v1/pipelines/runs/"+id)
			expectStatus(t, response, http.StatusOK, caller+" run")
			assertNoOwnerEmail(t, caller, "run "+id, response.Body.String())
		}
	}

	// A legacy cancellation line names nobody for a co-member, the subject
	// for the owner, and the email for an administrator.
	cancelled := f.byOwner[legacyUnknown]
	logLine := func(caller auth.Principal) string {
		run := decodeBody[pipelineRunView](t, f.call(caller, http.MethodGet, "/api/v1/pipelines/runs/"+cancelled))
		for _, item := range run.Logs {
			if strings.HasPrefix(item.Message, "Run cancelled") {
				return item.Message
			}
		}
		t.Fatalf("no cancellation line for %s: %+v", caller.Subject, run.Logs)
		return ""
	}
	f.provision("sub-9", "user", []string{f.p1}, "pipelines")
	for _, tc := range []struct {
		caller auth.Principal
		want   string
	}{
		{auth.Principal{Subject: "user-2", Roles: []string{auth.RoleUser}}, "Run cancelled"},
		{auth.Principal{Subject: "sub-9", Email: legacyUnknown, Roles: []string{auth.RoleUser}}, "Run cancelled by sub-9"},
		{auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}, "Run cancelled by " + legacyUnknown},
	} {
		if got := logLine(tc.caller); got != tc.want {
			t.Errorf("%s sees %q, want %q", tc.caller.Subject, got, tc.want)
		}
	}
	// The stored log line is not rewritten.
	stored, err := f.repo.Run(cancelled)
	if err != nil || stored.OwnerSubject != legacyUnknown || stored.Logs[len(stored.Logs)-1].Message != "Run cancelled by "+legacyUnknown {
		t.Fatalf("stored run changed: %+v %v", stored, err)
	}

	// The audit trail's pipeline run actors follow the same rule.
	for _, caller := range []string{"eng-1", "view-1"} {
		response := f.call(auth.Principal{Subject: caller, Roles: []string{auth.RoleUser}}, http.MethodGet, "/api/v1/audit")
		expectStatus(t, response, http.StatusOK, caller+" audit")
		assertNoOwnerEmail(t, caller, "audit", response.Body.String())
	}
	adminAudit := f.call(auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}, http.MethodGet, "/api/v1/audit")
	if !strings.Contains(adminAudit.Body.String(), legacyUnknown) {
		t.Fatalf("administrator audit lost the actor: %s", adminAudit.Body.String())
	}

	// Mutating responses carry the presented run too.
	coMember := auth.Principal{Subject: "user-2", Roles: []string{auth.RoleUser}}
	for _, owner := range []string{legacyShared, "user-1"} {
		cancel := f.call(coMember, http.MethodPost, "/api/v1/pipelines/runs/"+f.byOwner[owner]+"/cancel")
		expectStatus(t, cancel, http.StatusOK, "co-member cancel")
		assertNoOwnerEmail(t, "user-2", "cancel response", cancel.Body.String())
	}
	if got := decodeBody[pipelineRunView](t, f.call(coMember, http.MethodGet, "/api/v1/pipelines/runs/"+f.byOwner[legacyShared])); got.OwnerSubject != "" || got.OwnerLabel != "" {
		t.Fatalf("cancelled legacy run: %+v", got)
	}
}

func TestNewRunsStoreTheSubmitterSubject(t *testing.T) {
	prefect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/deployments/name/"):
			_, _ = w.Write([]byte(`{"id":"dep-1"}`))
		case r.URL.Path == "/api/deployments/dep-1/create_flow_run":
			_, _ = w.Write([]byte(`{"id":"fr-1"}`))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer prefect.Close()
	t.Setenv("PREFECT_API_URL", prefect.URL)
	f := newOwnerFixture(t)
	f.provision("ops-1", "operator", []string{f.p1}, "pipelines")
	owner := auth.Principal{Subject: "ops-1", Email: "ops@idp.example", Roles: []string{auth.RoleUser}}

	submitRequest := newTestRequest(http.MethodPost, "/api/v1/pipelines/submit", strings.NewReader(`{"project_id":"`+f.p1+`","name":"train"}`))
	submitRequest = submitRequest.WithContext(auth.WithPrincipal(submitRequest.Context(), owner))
	submitted := httptest.NewRecorder()
	f.handler.ServeHTTP(submitted, submitRequest)
	expectStatus(t, submitted, http.StatusAccepted, "submit")
	run := decodeBody[pipelineRunView](t, submitted)
	if run.OwnerSubject != "ops-1" || run.OwnerLabel != "ops@idp.example" {
		t.Fatalf("submit response: %+v", run)
	}

	retried := f.call(owner, http.MethodPost, "/api/v1/pipelines/runs/"+run.ID+"/retry")
	expectStatus(t, retried, http.StatusAccepted, "retry")
	retry := decodeBody[pipelineRunView](t, retried)
	if retry.OwnerSubject != "ops-1" || retry.OwnerLabel != "ops@idp.example" {
		t.Fatalf("retry response: %+v", retry)
	}

	cancel := f.call(owner, http.MethodPost, "/api/v1/pipelines/runs/"+retry.ID+"/cancel")
	expectStatus(t, cancel, http.StatusOK, "cancel")

	for _, id := range []string{run.ID, retry.ID} {
		stored, err := f.repo.Run(id)
		if err != nil || stored.OwnerSubject != "ops-1" {
			t.Fatalf("stored owner of %s: %+v %v", id, stored, err)
		}
		for _, item := range stored.Logs {
			if strings.Contains(item.Message, "ops@idp.example") {
				t.Fatalf("run log stores the email: %+v", stored.Logs)
			}
		}
	}
	// The audit trail keeps naming the actor as before.
	actors := map[string]string{}
	for _, event := range f.repo.Audit() {
		if event.ResourceID == run.ID || event.ResourceID == retry.ID {
			actors[event.Action] = event.Actor
		}
	}
	for _, action := range []string{"pipeline.submitted", "pipeline.retried", "pipeline.cancelled"} {
		if actors[action] != "ops@idp.example" {
			t.Errorf("audit %s actor %q", action, actors[action])
		}
	}

	// Audit readers without the user directory get the actor's subject when
	// an access profile carries the actor's email, and no actor otherwise:
	// ops-1's token email is not on their profile.
	f.provision("eng-1", "engineer", nil, "pipelines")
	f.provision("ops-2", "operator", nil, "pipelines")
	if _, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, Name: "train", OwnerSubject: "ops-2"}, "ops-2@example.com"); err != nil {
		t.Fatal(err)
	}
	audit := decodeBody[api.Page[api.AuditEvent]](t, f.call(auth.Principal{Subject: "eng-1", Roles: []string{auth.RoleUser}}, http.MethodGet, "/api/v1/audit"))
	seen := 0
	for _, event := range audit.Items {
		if event.Resource != "pipeline_run" {
			continue
		}
		switch {
		case event.ResourceID == run.ID || event.ResourceID == retry.ID:
			seen++
			if event.Actor != "" {
				t.Errorf("engineer sees audit %s actor %q", event.Action, event.Actor)
			}
		case strings.HasPrefix(event.Actor, "ops-2"):
			seen++
			if event.Actor != "ops-2" {
				t.Errorf("engineer sees audit actor %q, want ops-2", event.Actor)
			}
		}
	}
	if seen != 4 {
		t.Fatalf("engineer saw %d of 4 audit events: %+v", seen, audit.Items)
	}

	// A co-member sees the subject and never the email.
	for _, id := range []string{run.ID, retry.ID} {
		response := f.call(auth.Principal{Subject: "user-2", Roles: []string{auth.RoleUser}}, http.MethodGet, "/api/v1/pipelines/runs/"+id)
		expectStatus(t, response, http.StatusOK, "co-member read")
		view := decodeBody[pipelineRunView](t, response)
		if view.OwnerSubject != "ops-1" || view.OwnerLabel != "ops-1" || strings.Contains(response.Body.String(), "ops@idp.example") {
			t.Fatalf("co-member sees %s", response.Body.String())
		}
	}
}

func TestRunOwnerLabelEdges(t *testing.T) {
	f := newOwnerFixture(t)
	admin := auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}

	// A profile without an email resolves to the subject.
	if _, err := f.repo.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{Role: "user", Services: []string{"pipelines"}, ProjectIDs: []string{f.p1}, Compute: api.ComputeGrant{Profile: "starter"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := f.labels(admin)["user-1"]; got != (presented{"user-1", "user-1"}) {
		t.Fatalf("profile without an email: %+v", got)
	}

	// A run with no recorded owner has no label, and the label is not stored.
	labels := &ownerLabels{store: f.repo, caller: admin, directory: true}
	if view := labels.run(api.PipelineRun{ID: "old"}); view.OwnerLabel != "" || view.OwnerSubject != "" {
		t.Fatalf("run without an owner got %+v", view)
	}
	stored, err := f.repo.Run(f.byOwner["ghost"])
	if err != nil || stored.OwnerSubject != "ghost" {
		t.Fatalf("stored run changed: %+v %v", stored, err)
	}

	// An empty caller subject never matches an empty or unrelated owner, and
	// an anonymous caller never receives a legacy email.
	anonymous := &ownerLabels{store: f.repo, caller: auth.Principal{}}
	if got := anonymous.label("user-2"); got != "user-2" {
		t.Fatalf("anonymous caller: %q", got)
	}
	if got := anonymous.subject(legacyUnknown); got != "" {
		t.Fatalf("anonymous caller got legacy email %q", got)
	}

	// An email-shaped subject that has an access profile is a subject, not a
	// legacy email, and an email-shaped caller subject is the caller.
	if _, err := f.repo.UpsertUserAccess("idp|a@b.example", api.UpsertUserAccessRequest{Role: "user", Services: []string{"pipelines"}, Compute: api.ComputeGrant{Profile: "starter"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	coMember := &ownerLabels{store: f.repo, caller: auth.Principal{Subject: "user-2"}}
	if got := coMember.subject("idp|a@b.example"); got != "idp|a@b.example" {
		t.Fatalf("profiled email-shaped subject: %q", got)
	}
	self := &ownerLabels{store: f.repo, caller: auth.Principal{Subject: "x@y.example"}}
	if got := self.subject("x@y.example"); got != "x@y.example" {
		t.Fatalf("own email-shaped subject: %q", got)
	}

	// An email-shaped subject with no access profile cannot be told apart
	// from a legacy token email, so it fails closed: hidden from callers who
	// may not read the user directory, kept for those who may.
	if got := coMember.subject("nobody@idp.example"); got != "" {
		t.Fatalf("unprofiled email-shaped subject shown to a co-member: %q", got)
	}
	if got := labels.subject("nobody@idp.example"); got != "nobody@idp.example" {
		t.Fatalf("unprofiled email-shaped subject hidden from an administrator: %q", got)
	}

	for value, want := range map[string]bool{"a@b": true, "@b": false, "a@": false, "plain": false, "": false} {
		if looksLikeEmail(value) != want {
			t.Errorf("looksLikeEmail(%q) = %v", value, !want)
		}
	}

	// Runs recorded by the old submit path are not rewritten by a read.
	if run, err := f.repo.Run(f.byOwner[legacyUser1]); err != nil || run.OwnerSubject != legacyUser1 {
		t.Fatalf("legacy row rewritten: %+v %v", run, err)
	}
}

func TestRunOwnerSubjectFallsBackWithoutAPrincipal(t *testing.T) {
	request := newTestRequest(http.MethodPost, "/", nil)
	if got := runOwnerSubject(request); got != "anonymous" {
		t.Fatalf("no principal: %q", got)
	}
	request.Header.Set("X-Kionga-Actor", " ci ")
	if got := runOwnerSubject(request); got != "ci" {
		t.Fatalf("actor header: %q", got)
	}
	request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "s-1", Email: "s@example.com"}))
	if got := runOwnerSubject(request); got != "s-1" {
		t.Fatalf("principal: %q", got)
	}
}
