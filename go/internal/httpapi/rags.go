package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/rag"
	"github.com/kiongahq/platform/internal/store"
)

const (
	ragKind     = store.RAGKind
	ragBaseKind = store.RAGBaseKind
)

// The complete local index lives in one versioned document. A reader never
// observes half an upload. Only summaries, never stored chunks, go on the wire.
type ragConfig struct {
	Name      string       `json:"name"`
	ProjectID string       `json:"project_id"`
	Bases     []string     `json:"knowledge_base_ids"`
	Settings  rag.Settings `json:"settings"`
	Revision  int          `json:"revision"`
}
type ragDocument struct {
	ragConfig
	ID   string     `json:"id"`
	Data []ragIndex `json:"indexes"`
}
type ragIndex struct {
	Count    int         `json:"count,omitempty"`
	Excluded bool        `json:"excluded"`
	Source   rag.Source  `json:"source"`
	Chunks   []rag.Chunk `json:"chunks"`
	Failure  string      `json:"failure"`
	Note     string      `json:"note,omitempty"`
}
type ragSummary struct {
	ragConfig
	ID      string           `json:"id"`
	Status  string           `json:"status"`
	Message string           `json:"message"`
	Chunks  int              `json:"chunks"`
	Sources []map[string]any `json:"sources"`
}

func init() {
	const root = "/api/v1/rags"
	routes := []struct {
		method, path, summary string
		serve                 func(*Server, http.ResponseWriter, *http.Request)
	}{
		{"GET", "", "List RAGs, prompt defaults and permitted knowledge bases", (*Server).listRAGs},
		{"POST", "", "Create a project RAG with selected knowledge bases", (*Server).createRAG},
		{"POST", "/bases", "Create a local RAG knowledge base", (*Server).createRAGBase},
		{"DELETE", "/bases/{base}", "Delete an unused local knowledge base", (*Server).deleteRAGBase},
		{"GET", "/{id}", "Inspect settings, sources and index status", (*Server).ragRequest},
		{"PUT", "/{id}", "Replace RAG configuration at the supplied revision and reindex", (*Server).ragRequest},
		{"DELETE", "/{id}", "Delete this RAG and its local sources and vectors", (*Server).ragRequest},
		{"POST", "/{id}/sources", "Add and index a text, Markdown, CSV or Word source", (*Server).ragRequest},
		{"PUT", "/{id}/sources/{source}", "Replace a source at the supplied revision", (*Server).ragRequest},
		{"PUT", "/{id}/sources/{source}/selection", "Include or exclude a source from retrieval", (*Server).ragRequest},
		{"DELETE", "/{id}/sources/{source}", "Remove a source and its indexed passages", (*Server).ragRequest},
		{"POST", "/{id}/reindex", "Rebuild included local sources", (*Server).ragRequest},
		{"POST", "/{id}/preview", "Render prompts with retrieved evidence without generation", (*Server).ragRequest},
		{"POST", "/{id}/query", "Answer with citations or report no evidence", (*Server).ragRequest},
	}
	for _, route := range routes {
		path := root + route.path
		ops, ok := openapiPaths[path].(map[string]any)
		if !ok {
			ops = map[string]any{}
			openapiPaths[path] = ops
		}
		ops[strings.ToLower(route.method)] = map[string]any{"summary": route.summary}
	}
	registerRoutes(func(s *Server, m *http.ServeMux) {
		for _, route := range routes {
			m.HandleFunc(route.method+" "+root+route.path, func(w http.ResponseWriter, r *http.Request) { route.serve(s, w, r) })
		}
	})
}

func ragDecode(w http.ResponseWriter, r *http.Request, dst any) bool {
	return ragDecodeUpTo(w, r, dst, 600)
}

func ragDecodeUpTo(w http.ResponseWriter, r *http.Request, dst any, kib int64) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, kib<<10))
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err != nil || requireJSON(r) != nil || !utf8.Valid(raw) || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) || d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		writeError(w, 400, "invalid_request", fmt.Sprintf("Use one UTF-8 JSON object with supported fields, up to %d KiB.", kib))
		return false
	}
	return true
}

func validRAGName(name string) bool {
	return strings.TrimSpace(name) != "" && utf8.RuneCountInString(name) <= 80 && strings.IndexFunc(name, unicode.IsControl) < 0
}
func ragStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, 404, "not_found", "RAG or knowledge base not found.")
	case errors.Is(err, store.ErrRAGLimit):
		writeError(w, 422, "limit", "Limit each project to 16 RAGs and each stored index including text and settings to 4 MiB. Reduce source size or overlap. The previous revision is unchanged.")
	case errors.Is(err, store.ErrBaseInUse):
		writeError(w, 409, "in_use", "Remove this knowledge base from all RAGs first.")
	case errors.Is(err, store.ErrConflict):
		writeError(w, 409, "conflict", "The resource changed. Refresh and retry.")
	default:
		writeError(w, 503, "unavailable", "Cannot access RAG storage. Check the gateway store and retry.")
	}
}
func (s *Server) ragProject(r *http.Request, id string) bool {
	if id == "" || !projectAllowed(s.store, principal(r), id) {
		return false
	}
	_, err := s.store.Project(id)
	return err == nil
}
func (s *Server) ragBases(a *authorizer, c ragConfig) ([]knowledgeBase, error) {
	return s.resolveRAGBases(a, c, false)
}

// A removed external base must not strand local sources. Even cleanup
// requires knowledge permission for every configured ID.
func (s *Server) resolveRAGBases(a *authorizer, c ragConfig, cleanup bool) ([]knowledgeBase, error) {
	out := make([]knowledgeBase, 0, len(c.Bases))
	for _, id := range c.Bases {
		if !a.allowed(policy.RAGUseKnowledge, policy.KnowledgeResource(c.ProjectID, id)) {
			return nil, store.ErrNotFound
		}
		kind := knowledgeKind
		if strings.HasPrefix(id, "local-") {
			kind = ragBaseKind
		}
		base, err := store.GetDoc[knowledgeBase](s.store, kind, id)
		if cleanup && errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if base.ID != id || base.ProjectID != c.ProjectID {
			return nil, store.ErrNotFound
		}
		out = append(out, base)
	}
	return out, nil
}
func (d ragDocument) RAGManifest() any {
	d.Data = slices.Clone(d.Data)
	for i := range d.Data {
		x := &d.Data[i]
		x.Count = len(x.Chunks)
		x.Chunks = nil
		x.Source.Text = ""
	}
	return d
}

func (d ragDocument) summary(bases []knowledgeBase) ragSummary {
	v := ragSummary{ragConfig: d.ragConfig, ID: d.ID, Status: "empty", Message: "Add a text, Markdown, CSV or Word source to start.", Sources: []map[string]any{}}
	for _, b := range bases {
		if b.Backend != "local" {
			v.Status = "configured"
			v.Message = "External indexes are checked at query time."
			if !ragEmbeddingAvailable() {
				v.Status = "unavailable"
				v.Message = "Configure the designer runner for external knowledge bases."
			}
		}
	}
	for _, x := range d.Data {
		state := "ready"
		if x.Excluded {
			state = "excluded"
			if v.Status == "empty" {
				v.Message = "Include a source to start retrieving passages."
			}
		} else if x.Failure != "" {
			state = "failed"
			v.Status = "failed"
			v.Message = "Replace, exclude or remove failed sources before querying."
		}
		if v.Status == "empty" && !x.Excluded {
			v.Status = "ready"
			v.Message = "Local index ready."
		}
		v.Chunks += max(x.Count, len(x.Chunks))
		v.Sources = append(v.Sources, map[string]any{"enabled": !x.Excluded, "id": x.Source.ID, "knowledge_base_id": x.Source.KnowledgeBaseID, "name": x.Source.Name, "revision": x.Source.Revision, "status": state, "message": x.Failure, "note": x.Note, "chunks": max(x.Count, len(x.Chunks))})
	}
	if (v.Status == "ready" || v.Status == "configured") && d.Settings.Mode == "model" {
		if ragModelAvailable() {
			v.Status = "configured"
			v.Message = "Model and any external indexes are checked at query time."
		} else {
			v.Status = "unavailable"
			v.Message = "Enable a gateway model or choose extractive answers."
		}
	}
	return v
}

func (s *Server) listRAGs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	a := s.authorizerFor(r)
	items := []ragSummary{}
	for _, d := range store.ListDocs[ragDocument](s.store, store.RAGSummaryKind) {
		if !s.ragProject(r, d.ProjectID) || !a.allowed(policy.RAGRead, policy.RAGResource(d.ProjectID, d.ID)) {
			continue
		}
		if bases, err := s.resolveRAGBases(a, d.ragConfig, true); err == nil {
			summary := d.summary(bases)
			if len(bases) != len(d.Bases) {
				summary.Status = "unavailable"
				summary.Message = "A missing knowledge base prevents retrieval. Ask an operator to recover the original record and ID from backup, or delete this RAG."
			}
			items = append(items, summary)
		}
	}
	available := []knowledgeSummary{}
	for _, kind := range []string{ragBaseKind, knowledgeKind} {
		for _, b := range store.ListDocs[knowledgeBase](s.store, kind) {
			if s.ragProject(r, b.ProjectID) && a.allowed(policy.RAGUseKnowledge, policy.KnowledgeResource(b.ProjectID, b.ID)) {
				available = append(available, b.summary())
			}
		}
	}
	writeJSON(w, 200, map[string]any{"items": items, "total": len(items), "bases": available, "defaults": rag.Defaults(), "model_available": ragModelAvailable(), "embedding_available": ragEmbeddingAvailable()})
}
func (s *Server) createRAGBase(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name    string `json:"name"`
		Project string `json:"project_id"`
	}
	if !ragDecode(w, r, &in) {
		return
	}
	if !s.ragProject(r, in.Project) {
		ragStoreError(w, store.ErrNotFound)
		return
	}
	if !s.requireResource(w, r, policy.RAGWrite, policy.RAGResource(in.Project, "*")) || !s.requireResource(w, r, policy.RAGUseKnowledge, policy.KnowledgeResource(in.Project, "*")) {
		return
	}
	if !validRAGName(in.Name) {
		writeError(w, 422, "invalid_name", "Use a knowledge base name of 1–80 characters.")
		return
	}
	b := knowledgeBase{ID: "local-" + knowledgeID(), Name: strings.TrimSpace(in.Name), ProjectID: in.Project, Backend: "local"}
	_, err := store.UpdateDoc(s.store, ragBaseKind, b.ID, func(_ knowledgeBase, exists bool) (knowledgeBase, error) {
		if exists {
			return knowledgeBase{}, store.ErrConflict
		}
		return b, nil
	}, "rag.base_created", actor(r))
	if err != nil {
		ragStoreError(w, err)
		return
	}
	writeJSON(w, 201, b.summary())
}
func (s *Server) deleteRAGBase(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("base")
	b, err := store.GetDoc[knowledgeBase](s.store, ragBaseKind, id)
	if err != nil || !s.ragProject(r, b.ProjectID) {
		ragStoreError(w, store.ErrNotFound)
		return
	}
	if !s.requireResource(w, r, policy.RAGWrite, policy.RAGResource(b.ProjectID, "*")) || !s.requireResource(w, r, policy.RAGUseKnowledge, policy.KnowledgeResource(b.ProjectID, id)) {
		return
	}
	if err := s.store.DeleteDocument(ragBaseKind, id, "rag.base_deleted", actor(r)); err != nil {
		ragStoreError(w, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) configureRAG(w http.ResponseWriter, r *http.Request, d *ragDocument) ([]knowledgeBase, bool) {
	c := ragConfig{Settings: rag.Defaults()}
	if !ragDecode(w, r, &c) {
		return nil, false
	}
	if d.Revision != c.Revision {
		ragStoreError(w, store.ErrConflict)
		return nil, false
	}
	if d.ProjectID != "" && d.ProjectID != c.ProjectID || !s.ragProject(r, c.ProjectID) {
		ragStoreError(w, store.ErrNotFound)
		return nil, false
	}
	if d.Revision == 0 && (!s.requireResource(w, r, policy.RAGWrite, policy.RAGResource(c.ProjectID, "*")) || !s.requireResource(w, r, policy.RAGRead, policy.RAGResource(c.ProjectID, "*"))) {
		return nil, false
	}
	if !validRAGName(c.Name) || len(c.Bases) < 1 || len(c.Bases) > 8 {
		writeError(w, 422, "invalid_request", "Provide a name of 1–80 characters and select 1–8 knowledge bases.")
		return nil, false
	}
	c.Name = strings.TrimSpace(c.Name)
	for i, id := range c.Bases {
		if id == "" || slices.Contains(c.Bases[:i], id) {
			writeError(w, 422, "invalid_request", "Choose distinct knowledge bases.")
			return nil, false
		}
	}
	if err := c.Settings.Validate(); err != nil {
		writeError(w, 422, "invalid_settings", err.Error())
		return nil, false
	}
	bases, err := s.ragBases(s.authorizerFor(r), c)
	if err != nil {
		ragStoreError(w, err)
		return nil, false
	}
	for _, x := range d.Data {
		if !slices.Contains(c.Bases, x.Source.KnowledgeBaseID) {
			writeError(w, 409, "in_use", "Remove indexed sources before deselecting their base.")
			return nil, false
		}
	}
	d.ragConfig = c
	return bases, true
}
func (s *Server) createRAG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d := ragDocument{ID: "rag-" + knowledgeID()}
	bases, ok := s.configureRAG(w, r, &d)
	if ok {
		s.saveRAG(w, r, d, bases, "rag.created", 201)
	}
}
