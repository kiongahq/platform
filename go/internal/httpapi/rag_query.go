package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/rag"
	"github.com/kiongahq/platform/internal/store"
)

func ragEmbeddingAvailable() bool {
	return runnerURL() != "" && os.Getenv("KIONGA_AGENT_DESIGNER_RUNNER_TOKEN") != ""
}

func externalEvidence(ctx context.Context, b knowledgeBase, question string, cfg rag.Settings) ([]rag.Citation, error) {
	if !ragEmbeddingAvailable() {
		return nil, errors.New("Configure the designer runner URL and token to search external knowledge bases.")
	}
	vector, err := (httpTeamRunner{}).Embed(ctx, question, b.Dimensions)
	if err != nil || !validKnowledgeVector(vector, b.Dimensions) {
		return nil, errors.New("Query embedding failed. Check designer runner access and dimensions.")
	}
	if !slices.ContainsFunc(vector, func(v float64) bool { return v != 0 }) {
		return nil, nil
	}
	matches, err := b.matches(ctx, knowledgeQuery{Vector: vector, Limit: cfg.TopK}, true)
	if err != nil {
		return nil, errors.New("Knowledge index unavailable. Check the selected backend, collection and credentials.")
	}
	var items []rag.Citation
	for _, m := range matches {
		if math.IsNaN(m.Score) || math.IsInf(m.Score, 0) || m.Score > 1.00001 || m.ID == "" || len(m.ID) > 128 || strings.TrimSpace(m.Text) == "" || len(m.Text) > 32000 {
			return nil, errors.New("Invalid index results. Check source text and embedding dimensions.")
		}
		if m.Score > 0 && m.Score >= cfg.MinScore {
			items = append(items, rag.Citation{SourceID: m.ID, SourceName: b.Name, KnowledgeBaseID: b.ID, Text: m.Text, Score: min(1, m.Score)})
		}
	}
	return items, nil
}

func (d ragDocument) evidence(ctx context.Context, bases []knowledgeBase, q string, cfg rag.Settings) ([]rag.Citation, error) {
	var chunks []rag.Chunk
	for _, x := range d.Data {
		if x.Excluded {
			continue
		}
		if x.Failure != "" || len(x.Chunks) == 0 || !slices.Contains(d.Bases, x.Source.KnowledgeBaseID) {
			return nil, errors.New("Index incomplete. Replace or remove failed sources and reindex.")
		}
		for _, c := range x.Chunks {
			if c.KnowledgeBaseID != x.Source.KnowledgeBaseID || c.SourceID != x.Source.ID || c.Revision != x.Source.Revision || c.Vector == nil {
				return nil, errors.New("Local index is stale. Reindex before querying.")
			}
		}
		chunks = append(chunks, x.Chunks...)
	}
	items := rag.Retrieve(q, chunks, cfg)
	for _, b := range bases {
		if b.Backend == "local" {
			continue
		}
		external, err := externalEvidence(ctx, b, q, cfg)
		if err != nil {
			return nil, err
		}
		items = append(items, external...)
	}
	slices.SortStableFunc(items, func(a, b rag.Citation) int { return cmp.Compare(b.Score, a.Score) })
	return items[:min(len(items), cfg.TopK)], nil
}

func (s *Server) answerRAG(w http.ResponseWriter, r *http.Request, d ragDocument, bases []knowledgeBase, preview bool) {
	in := struct {
		Question string        `json:"question"`
		Settings *rag.Settings `json:"settings"`
	}{}
	if !ragDecode(w, r, &in) {
		return
	}
	cfg := d.Settings
	if in.Settings != nil {
		if !preview {
			writeError(w, 422, "invalid_request", "Save settings before querying.")
			return
		}
		cfg = *in.Settings
	}
	if err := cfg.Validate(); err != nil {
		writeError(w, 422, "invalid_settings", err.Error())
		return
	}
	// Never let a preview weaken a saved guardrail, even before embedding.
	if cfg.Check(in.Question) != nil || d.Settings.Check(in.Question) != nil {
		writeError(w, 403, "guardrail", "The question matches a blocked term.")
		return
	}
	if _, _, err := cfg.Render(in.Question, nil); err != nil {
		writeError(w, 422, "invalid_question", err.Error())
		return
	}
	// Leave time to send a structured failure even when retrieval uses
	// the entire budget. The standard gateway write timeout is shorter.
	const budget = 60 * time.Second
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(budget + 10*time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), budget)
	defer cancel()
	citations, err := d.evidence(ctx, bases, in.Question, cfg)
	if err != nil {
		writeError(w, 503, "index_unavailable", err.Error())
		return
	}
	if _, _, err := d.Settings.Render(in.Question, citations); err != nil {
		writeError(w, 403, "guardrail", "Retrieved evidence violates saved guardrails.")
		return
	}
	system, user, err := cfg.Render(in.Question, citations)
	if err != nil {
		writeError(w, 403, "guardrail", "Retrieved evidence violates the preview guardrails.")
		return
	}
	result := map[string]any{"citations": citations, "revision": d.Revision, "answer": "", "status": "no_evidence"}
	switch {
	case preview:
		if cfg.Mode == "model" {
			system = ragModelSystem(system)
		}
		result["system"], result["user"], result["status"] = system, user, "preview"
	case len(citations) > 0:
		answer := ""
		if cfg.Mode == "model" {
			if !ragModelAvailable() {
				writeError(w, 503, "model_unavailable", "Configure an enabled gateway model or select extractive answers.")
				return
			}
			passages := make([]string, len(citations))
			for i, c := range citations {
				passages[i] = c.Text
			}
			if !s.currentRAG(w, r, d, true) {
				return
			}
			quote, n, err := ragGenerate(ctx, system, user, cfg.Temperature, cfg.MaxTokens, passages)
			if err != nil {
				writeError(w, 503, "model_unavailable", "Model failed or returned an unsupported quote. Check the endpoint, model and output limit.")
				return
			}
			if n > 0 {
				answer = fmt.Sprintf("%s [%d]", quote, n)
				start := strings.Index(citations[n-1].Text, quote)
				citations[n-1].Quote = rag.Mark(citations[n-1].Text, start, start+len(quote))
			}
		} else {
			answer, citations = rag.QuoteForQuestion(in.Question, citations)
			result["citations"] = citations
		}
		if cfg.Check(answer) != nil {
			writeError(w, 403, "guardrail", "The response matches a blocked term.")
			return
		}
		if answer != "" {
			result["answer"], result["status"] = answer, "answered"
		}
	}
	if s.currentRAG(w, r, d, !preview && cfg.Mode == "model") {
		writeJSON(w, 200, result)
	}
}

// Recheck scope and revision after retrieval and before returning any
// provider output. Never forward an already superseded index to the model.
func (s *Server) currentRAG(w http.ResponseWriter, r *http.Request, d ragDocument, generate bool) bool {
	latest, err := store.GetDoc[ragConfig](s.store, store.RAGSummaryKind, d.ID)
	if err != nil || latest.Revision != d.Revision {
		ragStoreError(w, store.ErrConflict)
		return false
	}
	a := s.authorizerFor(r)
	resource := policy.RAGResource(d.ProjectID, d.ID)
	if !s.ragProject(r, d.ProjectID) || !a.gate(r, policy.RAGRead, resource).Allowed {
		ragStoreError(w, store.ErrNotFound)
		return false
	}
	if _, err = s.ragBases(a, latest); err != nil {
		ragStoreError(w, err)
		return false
	}
	return s.requireResource(w, r, policy.RAGQuery, resource) && (!generate || s.requireResource(w, r, policy.RAGGenerate, resource))
}
