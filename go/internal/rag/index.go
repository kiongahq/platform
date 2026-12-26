package rag

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
)

type Source struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Text            string `json:"text"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Revision        int    `json:"revision"`
}

type Citation struct {
	SourceID        string  `json:"source_id"`
	SourceName      string  `json:"source_name"`
	KnowledgeBaseID string  `json:"knowledge_base_id"`
	Text            string  `json:"text"`
	Revision        int     `json:"revision"`
	Chunk           int     `json:"chunk"`
	Score           float64 `json:"score"`
}

// Chunk holds a sparse lexical embedding. Full tokens as dimensions avoid
// collisions and make the serialized index independent of a model service.
type Chunk struct {
	Citation
	Vector map[string]float64 `json:"vector"`
}

func tokens(text string) []string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	})
	return slices.DeleteFunc(words, func(word string) bool {
		switch word {
		case "a", "an", "and", "are", "at", "be", "by", "can", "do", "does", "for", "from", "how", "i", "in", "is", "it", "of", "on", "or", "our", "that", "the", "this", "to", "was", "we", "what", "when", "where", "which", "who", "why", "with":
			return true
		}
		return false
	})
}

func embedding(text string) map[string]float64 {
	v := make(map[string]float64)
	sum := 0.0
	for _, term := range tokens(text) {
		// Incremental squared norm for a term-frequency vector.
		sum += 2*v[term] + 1
		v[term]++
	}
	norm := math.Sqrt(sum)
	for term, count := range v {
		v[term] = count / norm
	}
	return v
}

// Index accepts plain text and Markdown as text, without executing markup,
// following links or accessing files. Preserve the original substring at each
// word boundary so the passage can be found verbatim in the submitted source.
func Index(source Source, settings Settings) ([]Chunk, error) {
	if err := settings.Validate(); err != nil {
		return nil, err
	}
	if !validText(source.Name, 120) || strings.ContainsAny(source.Name, "/\\\r\n\t") {
		return nil, errors.New("use a source label of 1–120 characters without paths or URLs")
	}
	raw := strings.TrimPrefix(source.Text, "\uFEFF")
	if len(source.Text) > 256<<10 || !validText(raw, 256<<10) {
		return nil, errors.New("supply nonempty UTF-8 text or Markdown up to 256 KiB without binary data")
	}
	words := strings.Fields(raw)
	offsets := make([]int, len(words))
	pos := 0
	for i, word := range words {
		pos += strings.Index(raw[pos:], word)
		offsets[i] = pos
		pos += len(word)
	}
	chunks := []Chunk{}
	searchable := false
	indexedBytes := 0
	for first := 0; first < len(words); first += settings.ChunkSize - settings.Overlap {
		if len(chunks) >= 512 {
			return nil, errors.New("more than 512 chunks, reduce overlap, increase chunk size or split the source")
		}
		last := min(first+settings.ChunkSize, len(words))
		// Advance by byte offsets, retaining line breaks and original spacing.
		start := offsets[first]
		end := offsets[last-1] + len(words[last-1])
		if end-start > 16<<10 {
			return nil, errors.New("a passage exceeds 16 KiB, split long words or reduce chunk size")
		}
		// Bound storage amplification even when the overlap approaches the chunk size.
		indexedBytes += end - start
		if indexedBytes > 1<<20 {
			return nil, errors.New("overlapping passages exceed 1 MiB, reduce overlap or split the source")
		}
		text := raw[start:end]
		v := embedding(text)
		searchable = searchable || len(v) > 0
		chunks = append(chunks, Chunk{
			Citation: Citation{SourceID: source.ID, SourceName: source.Name, KnowledgeBaseID: source.KnowledgeBaseID, Revision: source.Revision, Chunk: len(chunks) + 1, Text: text}, Vector: v,
		})
		if last == len(words) {
			break
		}
	}
	if !searchable {
		return nil, errors.New("no searchable terms, provide meaningful text")
	}
	return chunks, nil
}

// Retrieve uses cosine similarity, keeping only strictly positive scores even
// when the minimum is zero. The caller supplies only authorized current chunks.
func Retrieve(question string, chunks []Chunk, settings Settings) []Citation {
	hits := []Citation{}
	if settings.Validate() != nil || !validText(question, 4000) || settings.Check(question) != nil {
		return hits
	}
	query := embedding(question)
	if len(query) == 0 {
		return hits
	}
	terms := make([]string, 0, len(query))
	for term := range query {
		terms = append(terms, term)
	}
	slices.Sort(terms)
	for _, chunk := range chunks {
		score := 0.0
		for _, term := range terms {
			score += query[term] * chunk.Vector[term]
		}
		if score <= 0 || math.IsNaN(score) || math.IsInf(score, 0) {
			continue
		}
		// Clamp rounding error for identical vectors.
		if math.Abs(score-1) < 1e-12 {
			score = 1
		}
		if score > 1 || score < settings.MinScore {
			continue
		}
		hit := chunk.Citation
		hit.Score = score
		hits = append(hits, hit)
	}
	slices.SortStableFunc(hits, func(a, b Citation) int { return cmp.Compare(b.Score, a.Score) })
	return hits[:min(len(hits), settings.TopK)]
}

func Extract(citations []Citation) string {
	var result strings.Builder
	for i, c := range citations {
		if i > 0 {
			result.WriteString("\n\n")
		}
		fmt.Fprintf(&result, "%s [%d]", c.Text, i+1)
	}
	return result.String()
}

// ExtractForQuestion quotes the strongest matching line or sentence per
// source passage. Keep the complete citation for context and provenance.
func ExtractForQuestion(question string, citations []Citation) string {
	terms := embedding(question)
	quotes := slices.Clone(citations)
	for i, c := range citations {
		best := 0
		bestHeading := false
		start := 0
		consider := func(end int) {
			sentence := strings.TrimSpace(c.Text[start:end])
			start = end
			if sentence == "" {
				return
			}
			score := 0
			for word := range embedding(sentence) {
				if terms[word] > 0 {
					score++
				}
			}
			// Break equal scores against short, non-numeric headings.
			// Never demote compact numeric facts such as "Refund: 30 days."
			heading := len(strings.Fields(sentence)) <= 2 && strings.IndexFunc(sentence, unicode.IsNumber) < 0
			if score > best || (score == best && score > 0 && bestHeading && !heading) {
				bestHeading = heading
				best, quotes[i].Text = score, sentence
			}
		}
		for j, r := range c.Text {
			if r == '\n' || ((r == '.' || r == '!' || r == '?') && j+1 < len(c.Text) && strings.ContainsAny(c.Text[j+1:j+2], " \t\r\n")) {
				consider(j + 1)
			}
		}
		consider(len(c.Text))
	}
	return Extract(quotes)
}
