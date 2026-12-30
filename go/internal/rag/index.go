package rag

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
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
	// Quote is set only in an answer, on each passage that the answer quotes.
	Quote *Span `json:"quote,omitempty"`
}

// Span is a part of a passage, in Unicode characters rather than bytes.
type Span struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// Mark returns the span of text[start:end], given in bytes.
func Mark(text string, start, end int) *Span {
	first := utf8.RuneCountInString(text[:start])
	return &Span{Start: first, End: first + utf8.RuneCountInString(text[start:end])}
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

const (
	maxSourceBytes  = 256 << 10
	maxPassageBytes = 16 << 10
	maxChunks       = 512
)

// Index accepts plain text and Markdown as text, without executing markup,
// following links or accessing files. Preserve the original substring at each
// word boundary so the passage can be found verbatim in the submitted source.
// A source named .csv with a header row is the exception: its passages hold
// whole rows with their column names. Any other CSV is indexed as text.
func Index(source Source, settings Settings) ([]Chunk, error) {
	chunks, _, err := IndexWithNote(source, settings)
	return chunks, err
}

// IndexWithNote also says how a CSV source was indexed, and why.
func IndexWithNote(source Source, settings Settings) ([]Chunk, string, error) {
	if err := settings.Validate(); err != nil {
		return nil, "", err
	}
	if !validText(source.Name, 120) || strings.ContainsAny(source.Name, "/\\\r\n\t") {
		return nil, "", errors.New("use a source label of 1–120 characters without paths or URLs")
	}
	raw := strings.TrimPrefix(source.Text, "\uFEFF")
	if len(source.Text) > maxSourceBytes || !validText(raw, maxSourceBytes) {
		return nil, "", errors.New("supply nonempty UTF-8 text up to 256 KiB without binary data")
	}
	note := ""
	if isCSV(source.Name) {
		var rows []Chunk
		if rows, note = indexCSV(source, raw, settings.ChunkSize); searchable(rows) {
			return rows, note, nil
		}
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
	indexedBytes := 0
	for first := 0; first < len(words); first += settings.ChunkSize - settings.Overlap {
		if len(chunks) >= maxChunks {
			return nil, "", errors.New("more than 512 chunks, reduce overlap, increase chunk size or split the source")
		}
		last := min(first+settings.ChunkSize, len(words))
		// Advance by byte offsets, retaining line breaks and original spacing.
		start := offsets[first]
		end := offsets[last-1] + len(words[last-1])
		if end-start > maxPassageBytes {
			return nil, "", errors.New("a passage exceeds 16 KiB, split long words or reduce chunk size")
		}
		// Bound storage amplification even when the overlap approaches the chunk size.
		indexedBytes += end - start
		if indexedBytes > 1<<20 {
			return nil, "", errors.New("overlapping passages exceed 1 MiB, reduce overlap or split the source")
		}
		text := raw[start:end]
		chunks = append(chunks, source.chunk(len(chunks)+1, text, embedding(text)))
		if last == len(words) {
			break
		}
	}
	if !searchable(chunks) {
		return nil, "", errNoTerms
	}
	return chunks, note, nil
}

var errNoTerms = errors.New("no searchable terms, provide meaningful text")

func (source Source) chunk(number int, text string, vector map[string]float64) Chunk {
	return Chunk{Citation: Citation{SourceID: source.ID, SourceName: source.Name, KnowledgeBaseID: source.KnowledgeBaseID, Revision: source.Revision, Chunk: number, Text: text}, Vector: vector}
}

func searchable(chunks []Chunk) bool {
	return slices.ContainsFunc(chunks, func(c Chunk) bool { return len(c.Vector) > 0 })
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

// segment is one sentence or line of a passage, by byte offsets. A wrapped
// line without closing punctuation is a segment of its own. In a table every
// line is one row, which must not lose the columns before a full stop.
type segment struct {
	start, end int
	text       string
	line       bool
}

func segments(text string, table bool) []segment {
	parts := []segment{}
	start := 0
	add := func(end int, newline bool) {
		if part := strings.TrimSpace(text[start:end]); part != "" {
			begins := strings.LastIndexByte(text[:start], '\n') == start-1
			parts = append(parts, segment{start: start, end: end, text: part, line: begins && newline})
		}
		start = end
	}
	for i, r := range text {
		if r == '\n' || !table && ((r == '.' || r == '!' || r == '?') && i+1 < len(text) && strings.ContainsAny(text[i+1:i+2], " \t\r\n")) {
			add(i+1, r == '\n' || text[i+1] == '\r' || text[i+1] == '\n')
		}
	}
	add(len(text), true)
	return parts
}

// heading reports text that names a topic instead of stating a fact: Markdown
// headings, a lead-in that ends with a colon, and one or two words without a
// number. "Refunds: never." and "Refund: 30 days." carry a value and are facts.
func (s segment) heading() bool {
	marks := strings.TrimLeft(s.text, "#")
	if depth := len(s.text) - len(marks); depth > 0 && depth <= 6 && (marks == "" || marks[0] == ' ' || marks[0] == '\t') {
		return true
	}
	if strings.HasSuffix(s.text, ":") {
		return true
	}
	return !s.value() && len(strings.Fields(s.text)) <= 2
}

// value reports a number or a "label: value" pair.
func (s segment) value() bool {
	return strings.Contains(s.text, ": ") || strings.IndexFunc(s.text, unicode.IsNumber) >= 0
}

// open reports a segment that can depend on the text after it: a heading, or a
// whole line that stops without punctuation. List items and table rows stand
// alone.
func (s segment) open() bool {
	return s.heading() || (s.line && !s.value() && !strings.ContainsAny(s.text[:1], "-*+|>") && !s.ends())
}

// ends reports closing punctuation.
func (s segment) ends() bool {
	return strings.ContainsAny(s.text[len(s.text)-1:], ".!?")
}

// introduces returns the last segment that belongs to an open one: the next
// sentence or fact, past any headings below it. A short line with a full stop
// is a sentence, unless the heading above it has one too. If nothing but
// headings seems to follow, the first line with words is the best guess.
func introduces(parts []segment, chosen int) int {
	last := chosen
	for j := chosen + 1; j < len(parts); j++ {
		if !parts[j].heading() || parts[j].ends() && !parts[chosen].ends() {
			return j
		}
		if last == chosen && len(tokens(parts[j].text)) > 0 {
			last = j
		}
	}
	return last
}

// ExtractForQuestion returns the quotes for a question as one cited answer.
func ExtractForQuestion(question string, citations []Citation) string {
	answer, _ := QuoteForQuestion(question, citations)
	return answer
}

// QuoteForQuestion quotes the strongest matching line or sentence per source
// passage and marks it on a copy of each citation, which keeps its complete
// text for context and provenance. Every quote is one unbroken part of its
// passage. A passage without a shared word is quoted whole.
func QuoteForQuestion(question string, citations []Citation) (string, []Citation) {
	terms := embedding(question)
	quotes := slices.Clone(citations)
	marked := slices.Clone(citations)
	for i, c := range citations {
		parts := segments(c.Text, isCSV(c.SourceName))
		best, chosen := 0, -1
		for j, part := range parts {
			score := 0
			for word := range embedding(part.text) {
				if terms[word] > 0 {
					score++
				}
			}
			// Equal scores keep the first match, except that a fact beats a heading.
			if score > best || (score == best && score > 0 && parts[chosen].heading() && !part.heading()) {
				best, chosen = score, j
			}
		}
		if chosen < 0 {
			marked[i].Quote = Mark(c.Text, 0, len(c.Text))
			continue
		}
		last := chosen
		// Without a grammar, "Refund policy." and "Office closed." look the same.
		// Quote such a match together with the text it introduces, so neither the
		// short fact nor the sentence below a heading is lost.
		if parts[chosen].open() {
			last = introduces(parts, chosen)
		}
		quote := strings.TrimSpace(c.Text[parts[chosen].start:parts[last].end])
		start := parts[chosen].start + strings.Index(c.Text[parts[chosen].start:], quote)
		quotes[i].Text, marked[i].Quote = quote, Mark(c.Text, start, start+len(quote))
	}
	return Extract(quotes), marked
}
