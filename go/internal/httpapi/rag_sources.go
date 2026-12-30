package httpapi

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/rag"
	"github.com/kiongahq/platform/internal/store"
)

func (s *Server) ragRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	d, err := store.GetDoc[ragDocument](s.store, ragKind, id)
	if err != nil {
		ragStoreError(w, err)
		return
	}
	if !s.ragProject(r, d.ProjectID) || d.ID != id {
		ragStoreError(w, store.ErrNotFound)
		return
	}
	a := s.authorizerFor(r)
	resource := policy.RAGResource(d.ProjectID, id)
	if !a.gate(r, policy.RAGRead, resource).Allowed {
		ragStoreError(w, store.ErrNotFound)
		return
	}
	cleanup := r.Method == http.MethodDelete && r.PathValue("source") == ""
	bases, err := s.resolveRAGBases(a, d.ragConfig, cleanup)
	if err != nil {
		ragStoreError(w, err)
		return
	}
	if r.Method == "GET" {
		writeJSON(w, 200, d.summary(bases))
		return
	}
	preview := strings.HasSuffix(r.Pattern, "/preview")
	if preview || strings.HasSuffix(r.Pattern, "/query") {
		if !s.requireResource(w, r, policy.RAGQuery, resource) {
			return
		}
		if preview || d.Settings.Mode != "model" || s.requireResource(w, r, policy.RAGGenerate, resource) {
			s.answerRAG(w, r, d, bases, preview)
		}
		return
	}
	if !s.requireResource(w, r, policy.RAGWrite, resource) {
		return
	}
	switch {
	case strings.HasSuffix(r.Pattern, "/selection"):
		var in struct {
			Revision int   `json:"revision"`
			Enabled  *bool `json:"enabled"`
		}
		if !ragDecode(w, r, &in) {
			return
		}
		if in.Enabled == nil {
			writeError(w, 422, "invalid_request", "Choose whether to include this source.")
			return
		}
		i := slices.IndexFunc(d.Data, func(x ragIndex) bool { return x.Source.ID == r.PathValue("source") })
		if i < 0 {
			ragStoreError(w, store.ErrNotFound)
			return
		}
		if in.Revision != d.Data[i].Source.Revision {
			ragStoreError(w, store.ErrConflict)
			return
		}
		d.Data[i].Excluded = !*in.Enabled
		d.Data[i].Source.Revision++
		s.saveRAG(w, r, d, bases, "rag.source_selection", 200)
	case strings.Contains(r.Pattern, "/sources"):
		s.changeRAGSource(w, r, d, bases)
	case strings.HasSuffix(r.Pattern, "/reindex"):
		s.saveRAG(w, r, d, bases, "rag.reindexed", 200)
	case r.Method == "DELETE":
		if err := s.store.DeleteDocument(ragKind, id, "rag.deleted", actor(r)); err != nil {
			ragStoreError(w, err)
			return
		}
		w.WriteHeader(204)
	case r.Method == "PUT":
		next, ok := s.configureRAG(w, r, &d)
		if ok {
			s.saveRAG(w, r, d, next, "rag.updated", 200)
		}
	}
}

func (s *Server) changeRAGSource(w http.ResponseWriter, r *http.Request, d ragDocument, bases []knowledgeBase) {
	var in struct {
		Name     string `json:"name"`
		Base     string `json:"knowledge_base_id"`
		Text     string `json:"text"`
		Revision int    `json:"revision"`
		// Base64 in JSON. The gateway keeps the text, never the file.
		File []byte `json:"file"`
	}
	// Base64 adds a third to the size of a file.
	if r.Method != "DELETE" && !ragDecodeUpTo(w, r, &in, (rag.MaxDocxBytes/3*4>>10)+16) {
		return
	}
	var x *ragIndex
	switch r.Method {
	case "POST":
		if !strings.HasPrefix(in.Base, "local-") || !slices.Contains(d.Bases, in.Base) {
			ragStoreError(w, store.ErrNotFound)
			return
		}
		if len(d.Data) >= 8 {
			writeError(w, 422, "limit", "Keep up to eight local sources per RAG.")
			return
		}
		d.Data = append(d.Data, ragIndex{Source: rag.Source{ID: "src-" + knowledgeID(), KnowledgeBaseID: in.Base}})
		x = &d.Data[len(d.Data)-1]
	default:
		i := slices.IndexFunc(d.Data, func(item ragIndex) bool { return item.Source.ID == r.PathValue("source") })
		if i < 0 {
			ragStoreError(w, store.ErrNotFound)
			return
		}
		if r.Method == "DELETE" {
			d.Data = slices.Delete(d.Data, i, i+1)
			s.saveRAG(w, r, d, bases, "rag.source_deleted", 204)
			return
		}
		x = &d.Data[i]
		if in.Base != "" && in.Base != x.Source.KnowledgeBaseID {
			writeError(w, 422, "invalid_request", "A source cannot change knowledge bases.")
			return
		}
		if in.Revision != x.Source.Revision {
			ragStoreError(w, store.ErrConflict)
			return
		}
	}
	if len(in.File) > 0 {
		if in.Text != "" || !strings.HasSuffix(strings.ToLower(strings.TrimSpace(in.Name)), ".docx") {
			writeError(w, 422, "invalid_source", "Send either text or one Word file whose name ends in .docx. The previous revision is unchanged.")
			return
		}
		text, err := readWordFile(in.File)
		if errors.Is(err, errWordBusy) {
			w.Header().Set("Retry-After", "2")
			writeError(w, 503, "busy", "The gateway is reading other Word files. Wait a few seconds and try again. The previous revision is unchanged.")
			return
		}
		if err != nil {
			writeError(w, 422, "invalid_source", "Cannot read the file: "+err.Error()+". The previous revision is unchanged.")
			return
		}
		in.Text = text
	}
	if len(in.Text) > 256<<10 || strings.ContainsRune(in.Text, 0) || !validSourceName(in.Name) {
		writeError(w, 422, "invalid_source", "Provide a filename or label of up to 120 characters and at most 256 KiB of UTF-8 text without NULs. The previous revision is unchanged.")
		return
	}
	x.Source.Revision++
	x.Source.Name = strings.TrimSpace(in.Name)
	x.Source.Text = in.Text
	total := 0
	for _, part := range d.Data {
		total += len(part.Source.Text)
	}
	if total > 512<<10 {
		writeError(w, 422, "limit", "Limit total local text to 512 KiB. The previous revision is unchanged.")
		return
	}
	code := 200
	if r.Method == "POST" {
		code = 201
	}
	s.saveRAG(w, r, d, bases, "rag.source_saved", code)
}

// Reading a Word file takes far more memory than its size, so few run at once.
var wordSlots = make(chan struct{}, 2)

var errWordBusy = errors.New("too many Word files at once")

func readWordFile(raw []byte) (string, error) {
	select {
	case wordSlots <- struct{}{}:
		defer func() { <-wordSlots }()
		return rag.DocxText(raw)
	default:
		return "", errWordBusy
	}
}

func validSourceName(name string) bool {
	return len([]rune(name)) <= 120 && strings.TrimSpace(name) != "" && !strings.ContainsAny(name, "/\\\r\n\x00")
}

// Build before taking the store lock. Persist a failed revision without the
// previous vectors so that a failed replacement can never serve stale text.
func (s *Server) saveRAG(w http.ResponseWriter, r *http.Request, d ragDocument, bases []knowledgeBase, action string, status int) {
	for i := range d.Data {
		x := &d.Data[i]
		x.Failure, x.Note = "", ""
		if x.Excluded {
			x.Chunks = nil
			continue
		}
		chunks, note, err := rag.IndexWithNote(x.Source, d.Settings)
		if err != nil {
			x.Failure = err.Error()
			chunks = nil
		}
		x.Chunks, x.Note = chunks, note
	}
	saved, err := store.UpdateDoc(s.store, ragKind, d.ID, func(current ragDocument, exists bool) (ragDocument, error) {
		if exists != (d.Revision > 0) || current.Revision != d.Revision {
			return ragDocument{}, store.ErrConflict
		}
		d.Revision++
		return d, nil
	}, action, actor(r))
	if err != nil {
		ragStoreError(w, err)
		return
	}
	if status == 204 {
		w.WriteHeader(status)
		return
	}
	writeJSON(w, status, saved.summary(bases))
}
