package store

import (
	"encoding/json"
	"errors"
	"strings"
)

// The compact projection is created and removed in the same transaction
// as the private index. Listing a library never reads source text or vectors.
const (
	RAGKind        = "rag"
	RAGBaseKind    = "rag_local_base"
	RAGSummaryKind = "rag_summary"
	MaxProjectRAGs = 16
)

var ErrBaseInUse = errors.New("local knowledge base in use")
var ErrRAGLimit = errors.New("RAG quota exceeded")

type ragMetadata struct {
	Project string   `json:"project_id"`
	IDs     []string `json:"knowledge_base_ids"`
	summary json.RawMessage
}

func (m ragMetadata) localBases() []string {
	var ids []string
	for _, id := range m.IDs {
		if strings.HasPrefix(id, "local-") {
			ids = append(ids, id)
		}
	}
	return ids
}
func ragMetadataFor(value any, payload []byte) (ragMetadata, error) {
	var meta ragMetadata
	if len(payload) > 4<<20 {
		return meta, ErrRAGLimit
	}
	doc, ok := value.(interface{ RAGManifest() any })
	if !ok {
		return meta, errors.New("missing RAG manifest")
	}
	summary, err := json.Marshal(doc.RAGManifest())
	if err != nil {
		return meta, err
	}
	if err = json.Unmarshal(summary, &meta); err != nil {
		return meta, err
	}
	if meta.Project == "" || len(meta.IDs) == 0 {
		return meta, errors.New("incomplete RAG manifest")
	}
	meta.summary = summary
	return meta, nil
}
