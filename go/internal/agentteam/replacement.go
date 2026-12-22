package agentteam

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var ErrIneligibleReplacement = errors.New("ineligible replacement selection")
var ErrNoReplacement = errors.New("no eligible replacement")

// Replacement contains locked gateway state. ReserveIDs must be pinned at
// admission, never supplied by a coordinator or inferred from the catalog.
type Replacement struct {
	Run               Run
	ReserveIDs        []string
	Workers           []Worker
	Lease, Step       string
	Revision, Attempt int
	Now               time.Time
	Allowed           func(project, subject, definitionID string) bool
}

// Capability contains only the authorized agent ID, no prompt, tool resource identifiers or connection details.
// Frame as data before presenting to a model.
type Capability struct {
	AgentID     string           `json:"agent_id"`
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Workspace   string           `json:"workspace"`
	Tools       []string         `json:"tools"`
	Limits      DefinitionLimits `json:"limits"`
	Reserve     bool             `json:"reserve"`
}

func (p Plan) candidates(a Replacement) (Worker, []Capability, error) {
	r := a.Run
	s := p.steps[a.Step]
	if s.state != "repairing" || s.worker != "" || len(s.workers) == 0 || a.Revision != p.revision || a.Attempt != s.attempt ||
		r.Status != RunRunning || r.ProjectID == "" || r.Subject == "" || r.ID == "" || r.CoordinatorID == "" || a.Lease == "" ||
		r.Snapshot.Team.Orchestration == OrchestrationSwarm || a.Now.Before(r.CreatedAt) ||
		len(a.Workers) != len(r.WorkerIDs) {
		return Worker{}, nil, errTransition
	}
	digest, err := ContentSHA256(r.Snapshot)
	if err != nil || digest != r.ContentSHA256 {
		return Worker{}, nil, errTransition
	}
	workers := map[string]Worker{}
	for i, w := range a.Workers {
		if w.ID == "" || workers[w.ID].ID != "" || w.ID != r.WorkerIDs[i] || w.RunID != r.ID || w.ProjectID != r.ProjectID {
			return Worker{}, nil, errTransition
		}
		workers[w.ID] = w
	}
	lead := workers[r.CoordinatorID]
	old := workers[s.workers[len(s.workers)-1]]
	if lead.Role != RoleCoordinator || lead.Status != WorkerRunning || lead.LeaseToken != a.Lease || lead.LeaseExpiresAt == nil || !a.Now.Before(*lead.LeaseExpiresAt) ||
		old.Role != RoleWorker || (old.Status != WorkerFailed || old.LastErrorResumable || (old.LastError != "check_failed" && !contextFailure(old))) || old.NotifyPending || old.CompletionGeneration != s.lastGeneration || strings.TrimSpace(old.Task) == "" || old.SandboxID != "" {
		return Worker{}, nil, errTransition
	}
	if externalHistory(old) {
		return Worker{}, nil, errTransition
	}
	snap := r.Snapshot
	if len(a.ReserveIDs) > 16 || len(snap.Team.Members) == 0 || len(snap.Team.Members) > 16 || len(snap.Members) != len(snap.Team.Members)+len(a.ReserveIDs) {
		return Worker{}, nil, errTransition
	}
	allowed := map[string]bool{}
	for _, id := range slices.Concat(snap.Team.Members, a.ReserveIDs) {
		if allowed[id] || !definitionID.MatchString(id) {
			return Worker{}, nil, errTransition
		}
		allowed[id] = true
	}
	names := map[string]bool{}
	for _, m := range snap.Members {
		if !allowed[m.ID] || names[m.Name] || m.Revision < 1 || len(ValidateDefinition(m.DefinitionContent)) != 0 {
			return Worker{}, nil, errTransition
		}
		delete(allowed, m.ID)
		names[m.Name] = true
	}
	prior, ok := snap.Member(old.Agent)
	if !ok || a.Allowed == nil || !a.Allowed(r.ProjectID, r.Subject, prior.ID) {
		return Worker{}, nil, ErrRecoveryAccess
	}
	if TeamBudget(r.Snapshot, r.Usage, r.CreatedAt, a.Now) != "" {
		return Worker{}, nil, ErrRecoveryBudget
	}
	if len(a.Workers)-1 >= snap.Team.Limits.MaxWorkersTotal {
		return Worker{}, nil, ErrNoReplacement
	}
	var cards []Capability
	for _, m := range snap.Members {
		if m.Workspace != prior.Workspace || !a.Allowed(r.ProjectID, r.Subject, m.ID) {
			continue
		}
		kinds := []string{}
		subset := true
		for _, g := range m.Tools {
			if !slices.Contains(prior.Tools, g) {
				subset = false
				break
			}
			if !slices.Contains(kinds, g.Kind) {
				kinds = append(kinds, g.Kind)
			}
		}
		if !subset {
			continue
		}
		slices.Sort(kinds)
		cards = append(cards, Capability{AgentID: m.ID, Name: m.Name, Description: Neutralize(m.Description), Workspace: m.Workspace, Tools: kinds, Limits: m.Limits, Reserve: slices.Contains(a.ReserveIDs, m.ID)})
	}
	return old, cards, nil
}

// FindReplacements ranks authorized matches by distinct word overlap,
// preserving snapshot order for ties. A lookup never reserves a worker.
func (p Plan) FindReplacements(a Replacement, need string) ([]Capability, error) {
	if !utf8.ValidString(need) || len(need) > 4096 {
		return nil, errTransition
	}
	words := func(text string) []string {
		return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	}
	query := words(need)
	if len(query) == 0 {
		return nil, errTransition
	}
	_, cards, err := p.candidates(a)
	if err != nil {
		return nil, err
	}
	scores := map[string]int{}
	var hits []Capability
	for _, c := range cards {
		seen := map[string]bool{}
		for _, word := range words(c.Name + " " + c.Description + " " + strings.Join(c.Tools, " ")) {
			if !seen[word] && slices.Contains(query, word) {
				scores[c.Name]++
				seen[word] = true
			}
		}
		if scores[c.Name] > 0 {
			hits = append(hits, c)
		}
	}
	slices.SortStableFunc(hits, func(l, r Capability) int { return scores[r.Name] - scores[l.Name] })
	return hits, nil
}

// ReplaceWorker proposes one atomic admission. No transcript, workspace or
// output is copied. The caller must commit all results or none of them.
func (p Plan) ReplaceWorker(a Replacement, name, id string) (Plan, Run, Worker, error) {
	old, cards, err := p.candidates(a)
	if err != nil {
		return p, Run{}, Worker{}, err
	}
	if id == "" || slices.Contains(a.Run.WorkerIDs, id) {
		return p, Run{}, Worker{}, errTransition
	}
	if !slices.ContainsFunc(cards, func(c Capability) bool { return c.Name == name }) {
		if m, ok := a.Run.Snapshot.Member(name); ok && !a.Allowed(a.Run.ProjectID, a.Run.Subject, m.ID) {
			return p, Run{}, Worker{}, ErrRecoveryAccess
		}
		return p, Run{}, Worker{}, ErrIneligibleReplacement
	}
	next, err := p.Start(a.Step, id)
	if err != nil {
		return p, Run{}, Worker{}, err
	}
	r := a.Run
	w := Worker{ID: id, RunID: r.ID, ProjectID: r.ProjectID, Agent: name, Role: RoleWorker, Status: WorkerQueued, Task: old.Task, CreatedAt: a.Now, UpdatedAt: a.Now}
	check := p.steps[a.Step].Report
	if check == nil {
		return p, Run{}, Worker{}, errTransition
	}
	feedback := check.feedback()
	if contextFailure(old) {
		feedback = "The previous worker exhausted its context. Start with a concise approach. " + feedback
	}
	for _, msg := range []InboxMessage{
		{ID: id + ":task", Source: "coordinator", Kind: "task", Body: old.Task},
		{ID: id + ":feedback", Source: "platform", Kind: "message", Body: feedback},
	} {
		if err := AddInbox(&w, msg); err != nil {
			return p, Run{}, Worker{}, err
		}
	}
	r.WorkerIDs = append(slices.Clone(r.WorkerIDs), id)
	r.UpdatedAt = a.Now
	return next, r, w, nil
}
