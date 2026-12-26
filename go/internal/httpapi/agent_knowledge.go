package httpapi

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
)

// Vector bases have a 16-byte ID. Local indexes belong to a (RAG, base)
// pair. Keep both IDs in the grant so a shared base never widens a search.
var localGrant = regexp.MustCompile("^kb-([a-f0-9]{32})([a-f0-9]{32})$")

func (s *Server) localGrants(a *authorizer, d ragDocument) []knowledgeSummary {
	p := a.principal
	if !projectAllowed(s.store, p, d.ProjectID) || !auth.Allowed(p, http.MethodPost, "/api/v1/rags/"+d.ID+"/query") {
		return nil
	}
	if _, err := s.store.Project(d.ProjectID); err != nil {
		return nil
	}
	resource := policy.RAGResource(d.ProjectID, d.ID)
	for _, action := range []string{policy.RAGRead, policy.RAGQuery, policy.RAGGenerate} {
		if !a.allowed(action, resource) {
			return nil
		}
	}
	bases, err := s.ragBases(a, d.ragConfig)
	if err != nil {
		return nil
	}
	var items []knowledgeSummary
	ready := map[string]bool{}
	for _, x := range d.Data {
		if x.Excluded {
			continue
		}
		if x.Failure != "" || max(x.Count, len(x.Chunks)) == 0 {
			return nil
		}
		ready[x.Source.KnowledgeBaseID] = true
	}
	for _, base := range bases {
		if base.Backend != "local" || !ready[base.ID] {
			continue
		}
		ref := "kb-" + strings.TrimPrefix(d.ID, "rag-") + strings.TrimPrefix(base.ID, "local-")
		if localGrant.MatchString(ref) {
			items = append(items, knowledgeSummary{ID: ref, ProjectID: d.ProjectID, Name: base.Name + " · " + d.Name, Backend: "local"})
		}
	}
	return items
}

func (s *Server) localKnowledge(p auth.Principal, project, ref string) (ragDocument, string, bool) {
	return s.knowledgeFor(newAuthorizer(s.store, p, policy.Context{Time: time.Now().UTC(), Background: true}), project, ref)
}

func (s *Server) knowledgeFor(a *authorizer, project, ref string) (ragDocument, string, bool) {
	ids := localGrant.FindStringSubmatch(ref)
	if ids == nil {
		return ragDocument{}, "", false
	}
	id := "rag-" + ids[1]
	d, err := store.GetDoc[ragDocument](s.store, store.RAGSummaryKind, id)
	if err == nil && d.ID == id && d.ProjectID == project {
		for _, g := range s.localGrants(a, d) {
			if g.ID == ref {
				return d, "local-" + ids[2], true
			}
		}
	}
	return ragDocument{}, "", false
}

func (s *Server) teamResourceAllowed(p auth.Principal, project, kind, ref string) bool {
	if kind == "knowledge" && localGrant.MatchString(ref) {
		_, _, ok := s.localKnowledge(p, project, ref)
		return ok
	}
	return s.resourceCheckerFor(p, project)(grantResourceKind(kind), ref)
}

func (s *Server) searchLocal(ctx context.Context, p auth.Principal, project, ref, query string, limit int) toolOutcome {
	denied := toolFailure(agentteam.ErrAccessDenied, "Knowledge unavailable. Check project access, the selected sources and guardrails.")
	meta, base, ok := s.localKnowledge(p, project, ref)
	if !ok {
		return denied
	}
	d, err := store.GetDoc[ragDocument](s.store, ragKind, meta.ID)
	if err != nil || d.ID != meta.ID || d.ProjectID != project || d.Revision != meta.Revision {
		return denied
	}
	cfg := d.Settings
	if _, _, err := cfg.Render(query, nil); err != nil || limit < 1 {
		return denied
	}
	cfg.TopK = min(cfg.TopK, limit)
	selected := make([]ragIndex, 0, len(d.Data))
	for _, x := range d.Data {
		if x.Source.KnowledgeBaseID == base && !x.Excluded {
			selected = append(selected, x)
		}
	}
	if len(selected) == 0 {
		return denied
	}
	d.Data = selected
	hits, err := d.evidence(ctx, nil, query, cfg)
	if err != nil {
		return denied
	}
	if _, _, err = cfg.Render(query, hits); err != nil {
		return denied
	}
	live, ok := s.teamCallPrincipal(p, http.MethodPost, "/api/v1/rags/"+meta.ID+"/query")
	if !ok {
		return denied
	}
	latest, _, ok := s.localKnowledge(live, project, ref)
	if !ok || latest.Revision != meta.Revision {
		return denied
	}
	return toolJSON(map[string]any{"rag_id": meta.ID, "revision": meta.Revision, "items": hits})
}

// A transcript, hand-back or even the final report can quote a passage.
// Apply the same scope to the entire run, including listings and streams.
func (s *Server) canReadRun(r *http.Request, run agentteam.Run) bool {
	p := principal(r)
	if !projectAllowed(s.store, p, run.ProjectID) {
		return false
	}
	var a *authorizer
	for _, member := range run.Snapshot.Members {
		for _, tool := range member.Tools {
			if tool.Kind != "knowledge" || !localGrant.MatchString(tool.Ref) {
				continue
			}
			if a == nil {
				live, ok := s.teamCallPrincipal(p, http.MethodGet, "/api/v1/team-runs")
				if !ok {
					return false
				}
				a = newAuthorizer(s.store, live, requestContext(r))
			}
			// At admission also ensure a background worker can use this grant.
			if run.ID == "" {
				if _, _, ok := s.localKnowledge(a.principal, run.ProjectID, tool.Ref); !ok {
					return false
				}
			}
			if _, _, ok := s.knowledgeFor(a, run.ProjectID, tool.Ref); !ok {
				return false
			}
		}
	}
	return true
}
