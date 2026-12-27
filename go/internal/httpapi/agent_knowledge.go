package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiongahq/platform/internal/agentgraph"
	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/rag"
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
	return s.resourceCheckerFor(p, project)(grantResourceKind(kind), ref)
}

const localSearchDenied = "Knowledge unavailable. Check project access, the selected sources and guardrails."

func (s *Server) searchLocal(ctx context.Context, p auth.Principal, project, ref, query string, limit int) toolOutcome {
	meta, hits, ok := s.localHits(ctx, p, project, ref, query, limit)
	if !ok {
		return toolFailure(agentteam.ErrAccessDenied, localSearchDenied)
	}
	return toolJSON(map[string]any{"rag_id": meta.ID, "revision": meta.Revision, "items": hits})
}

// localHits searches one local grant for a team worker or a design run. It
// checks access and the RAG revision before the search and again after it.
func (s *Server) localHits(ctx context.Context, p auth.Principal, project, ref, query string, limit int) (ragDocument, []rag.Citation, bool) {
	denied := func() (ragDocument, []rag.Citation, bool) { return ragDocument{}, nil, false }
	meta, base, ok := s.localKnowledge(p, project, ref)
	if !ok {
		return denied()
	}
	d, err := store.GetDoc[ragDocument](s.store, ragKind, meta.ID)
	if err != nil || d.ID != meta.ID || d.ProjectID != project || d.Revision != meta.Revision {
		return denied()
	}
	cfg := d.Settings
	if _, _, err := cfg.Render(query, nil); err != nil || limit < 1 {
		return denied()
	}
	cfg.TopK = min(cfg.TopK, limit)
	selected := make([]ragIndex, 0, len(d.Data))
	for _, x := range d.Data {
		if x.Source.KnowledgeBaseID == base && !x.Excluded {
			selected = append(selected, x)
		}
	}
	if len(selected) == 0 {
		return denied()
	}
	d.Data = selected
	hits, err := d.evidence(ctx, nil, query, cfg)
	if err != nil {
		return denied()
	}
	if _, _, err = cfg.Render(query, hits); err != nil {
		return denied()
	}
	live, ok := s.teamCallPrincipal(p, http.MethodPost, "/api/v1/rags/"+meta.ID+"/query")
	if !ok {
		return denied()
	}
	latest, _, ok := s.localKnowledge(live, project, ref)
	if !ok || latest.Revision != meta.Revision {
		return denied()
	}
	return meta, hits, true
}

// searchLocalKnowledge answers the knowledge search route for a local grant.
// The index matches words, so it takes a text query, not an embedding.
func (s *Server) searchLocalKnowledge(w http.ResponseWriter, r *http.Request, ref string) {
	w.Header().Set("Cache-Control", "no-store")
	p := principal(r)
	project := ""
	if ids := localGrant.FindStringSubmatch(ref); ids != nil {
		if d, err := store.GetDoc[ragDocument](s.store, store.RAGSummaryKind, "rag-"+ids[1]); err == nil {
			project = d.ProjectID
		}
	}
	if _, _, ok := s.localKnowledge(p, project, ref); !ok {
		writeError(w, http.StatusNotFound, "not_found", "Knowledge base not found")
		return
	}
	if p.Credential == designRunCredential {
		// What a run may quote is hidden by the indexes recorded when it
		// started, so it can search only those.
		run, err := store.GetDoc[designRun](s.store, designRunKind, verifiedRunID(r))
		if err != nil || !slices.Contains(run.LocalKnowledge, ref) {
			writeError(w, http.StatusForbidden, "access_denied", "This run's design does not use this knowledge base.")
			return
		}
	}
	var in knowledgeQuery
	if err := decode(r, &in); err != nil {
		writeDecodeError(w, err)
		return
	}
	if in.Vector != nil || in.Query == nil {
		writeError(w, 422, "invalid_request", "This knowledge base searches by text. Send query and limit, not a vector.")
		return
	}
	query := strings.TrimSpace(*in.Query)
	if query == "" || utf8.RuneCountInString(query) > 4000 || in.Limit < 1 || in.Limit > 20 {
		writeError(w, 422, "invalid_request", "Use a query of 1-4000 characters and a limit of 1-20")
		return
	}
	meta, hits, ok := s.localHits(r.Context(), p, project, ref, query, in.Limit)
	if !ok {
		writeError(w, http.StatusForbidden, "access_denied", localSearchDenied)
		return
	}
	items := make([]knowledgeMatch, 0, len(hits))
	for _, hit := range hits {
		items = append(items, knowledgeMatch{ID: fmt.Sprintf("%s:%d", hit.SourceID, hit.Chunk), Text: hit.Text, Score: hit.Score,
			Metadata: map[string]any{"rag_id": meta.ID, "source_id": hit.SourceID, "source": hit.SourceName, "revision": hit.Revision, "chunk": hit.Chunk}})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// localRefs lists the local grants a graph and its nested flows can search.
func localRefs(graph agentgraph.Graph, flows map[string]agentgraph.Graph) []string {
	refs := []string{}
	add := func(g agentgraph.Graph) {
		for _, node := range g.Nodes {
			// Validation refuses padded IDs. Trim as the runner does anyway, so
			// a graph saved with one is never taken for one without an index.
			if ref := strings.TrimSpace(node.Config["knowledge_base"]); node.Kind == "knowledge" && localGrant.MatchString(ref) {
				refs = append(refs, ref)
			}
		}
	}
	add(graph)
	for _, flow := range flows {
		add(flow)
	}
	return mergeRefs(refs)
}

// mergeRefs joins lists of local grants into one sorted list without repeats.
func mergeRefs(lists ...[]string) []string {
	refs := slices.Concat(lists...)
	slices.Sort(refs)
	return slices.Compact(refs)
}

// knowledgeReader reports whether the caller may now search every given local
// grant. Design runs, evaluations and approvals can quote passages, so only
// such callers may read them. Access is resolved again for each reader.
func (s *Server) knowledgeReader(r *http.Request) func(project string, refs []string) bool {
	var a *authorizer
	seen := map[string]bool{}
	return func(project string, refs []string) bool {
		if len(refs) == 0 {
			return true
		}
		if a == nil {
			// The caller's own credential must open RAG queries too: an API
			// token can be narrower than the profile it belongs to.
			live, ok := s.teamCallPrincipal(principal(r), http.MethodGet, "/api/v1/knowledge-bases")
			if !ok || !auth.Allowed(principal(r), http.MethodPost, "/api/v1/rags") {
				return false
			}
			a = newAuthorizer(s.store, live, requestContext(r))
		}
		for _, ref := range refs {
			allowed, known := seen[project+"/"+ref]
			if !known {
				_, _, allowed = s.knowledgeFor(a, project, ref)
				seen[project+"/"+ref] = allowed
			}
			if !allowed {
				return false
			}
		}
		return true
	}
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
