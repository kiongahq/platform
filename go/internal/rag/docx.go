package rag

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"path"
	"strings"
)

// Limits for Word files. Only two parts of the archive are ever expanded: the
// content list and the main text. Images, embedded files and links are not
// opened. A small part may always expand to minDocxPart.
const (
	MaxDocxBytes     = 2 << 20
	maxDocxEntries   = 1000
	minDocxPart      = 64 << 10
	maxDocxPart      = 8 << 20
	maxDocxExpansion = 100
	maxDocxDepth     = 100
	// One tag with the text after it, or one comment. The XML decoder holds
	// this much at once, and many times more for a tag full of attributes.
	maxDocxToken      = 64 << 10
	maxDocxAttributes = 100
)

var errDocx = errors.New("this is not a readable Word document (.docx), save it again in Word or paste its text")
var errDocxMacros = errors.New("the Word document contains macros, save it as a .docx without macros or paste its text")
var errDocxLimit = errors.New("the Word document is too large or too complex, use a file of up to 2 MiB with up to 256 KiB of text, split it or paste its text")

const contentTypes = "http://schemas.openxmlformats.org/package/2006/content-types"
const docxMain = "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"

// DocxText returns the body text of a Word document, one paragraph or table row
// per line. It leaves out headers, footers, notes, comments and deleted text.
func DocxText(raw []byte) (string, error) {
	if len(raw) > MaxDocxBytes {
		return "", errDocxLimit
	}
	// The archive reader builds its whole directory before it reports a size,
	// and the count in the end record can lie. Every directory entry starts
	// with this signature, so count those instead.
	if bytes.Count(raw, []byte("PK\x01\x02")) > maxDocxEntries {
		return "", errDocxLimit
	}
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", errDocx
	}
	for _, file := range archive.File {
		if strings.EqualFold(path.Base(file.Name), "vbaProject.bin") {
			return "", errDocxMacros
		}
	}
	main := ""
	err = readDocxPart(archive, len(raw), "[Content_Types].xml", func(token xml.Token) error {
		start, ok := token.(xml.StartElement)
		if !ok {
			return nil
		}
		kind, name, err := declaration(start)
		if err != nil {
			return err
		}
		// Such as vnd.ms-office.vbaProject and vnd.ms-word.vbaData+xml.
		if strings.Contains(strings.ToLower(kind), ".vba") {
			return errDocxMacros
		}
		if start.Name.Local == "Override" && kind == docxMain {
			if main != "" {
				return errDocx
			}
			main = strings.TrimPrefix(name, "/")
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if main == "" {
		return "", errDocx
	}
	var body docxBody
	if err = readDocxPart(archive, len(raw), main, body.token); err != nil {
		return "", err
	}
	if !body.found {
		return "", errDocx
	}
	text := strings.TrimSpace(body.text.String())
	if text == "" {
		return "", errors.New("the Word document has no text, a scanned page needs its text pasted in")
	}
	return text, nil
}

// declaration reads one element of the content list. It refuses an element of
// another namespace, and an attribute that is repeated or has a prefix, because
// another reader could take a different value from it.
func declaration(start xml.StartElement) (kind, name string, err error) {
	if start.Name.Space != contentTypes {
		return "", "", errDocx
	}
	seen := map[string]bool{}
	for _, item := range start.Attr {
		if item.Name.Space == "xmlns" || item.Name.Local != "ContentType" && item.Name.Local != "PartName" {
			continue // a prefix may have any name
		}
		if item.Name.Space != "" || seen[item.Name.Local] {
			return "", "", errDocx
		}
		seen[item.Name.Local] = true
		if item.Name.Local == "PartName" {
			name = item.Value
		} else {
			kind = item.Value
		}
	}
	return kind, name, nil
}

// tokenLimit stops a read before the XML decoder can collect an oversized token.
// It counts from each "<", which cannot appear inside an attribute value. A
// comment, CDATA section or instruction counts as one token up to its real end.
// It refuses a document type, which could hold any number of "<".
type tokenLimit struct {
	source io.Reader
	size   int
	tail   uint32
	end    uint32
	width  uint32
}

func (l *tokenLimit) Read(p []byte) (int, error) {
	n, err := l.source.Read(p)
	for _, b := range p[:n] {
		l.size++
		l.tail = l.tail<<8 | uint32(b)
		switch {
		case l.end != 0:
			if l.tail&l.width == l.end {
				l.end = 0
			}
		case b == '<':
			l.size = 1
		case l.tail == 0x3c212d2d: // <!--
			l.tail, l.end, l.width = 0, 0x2d2d3e, 0xffffff // -->
		case l.tail&0xffffff == 0x3c215b: // <![
			l.tail, l.end, l.width = 0, 0x5d5d3e, 0xffffff // ]]>
		case l.tail&0xffff00 == 0x3c2100 && b != '-': // <!DOCTYPE
			return 0, errDocx
		case l.tail&0xffff == 0x3c3f: // <?
			l.tail, l.end, l.width = 0, 0x3f3e, 0xffff // ?>
		}
		if l.size > maxDocxToken {
			return 0, errDocxLimit
		}
	}
	return n, err
}

// readDocxPart streams one XML part. The declared packed size counts only as far
// as the archive has that many bytes. The decoder never fetches anything, and a
// document type, the only place to define entities, is refused.
func readDocxPart(archive *zip.Reader, size int, name string, visit func(xml.Token) error) error {
	var part *zip.File
	for _, file := range archive.File {
		if file.Name == name {
			if part != nil {
				return errDocx
			}
			part = file
		}
	}
	if part == nil {
		return errDocx
	}
	content, err := part.Open()
	if err != nil {
		return errDocx
	}
	defer content.Close()
	offset, err := part.DataOffset()
	if err != nil || offset > int64(size) {
		return errDocx
	}
	packed := min(part.CompressedSize64, uint64(int64(size)-offset))            // #nosec G115 -- offset is within size
	limit := min(maxDocxPart, max(int64(packed)*maxDocxExpansion, minDocxPart)) // #nosec G115 -- at most MaxDocxBytes
	limited := &io.LimitedReader{R: content, N: limit + 1}
	decoder := xml.NewDecoder(&tokenLimit{source: limited})
	depth := 0
	for {
		token, err := decoder.Token()
		if limited.N <= 0 || errors.Is(err, errDocxLimit) {
			return errDocxLimit
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errDocx
		}
		switch item := token.(type) {
		case xml.Directive:
			return errDocx
		case xml.StartElement:
			if depth++; depth > maxDocxDepth || len(item.Attr) > maxDocxAttributes {
				return errDocxLimit
			}
		case xml.EndElement:
			depth--
		}
		if err = visit(token); err != nil {
			return err
		}
	}
}

// docxChoice is the state in which an alternate-content block started.
type docxChoice struct {
	start   int
	filled  bool
	dropped bool // something blank was
}

// docxBody collects text from document/body only.
type docxBody struct {
	text    bytes.Buffer
	depth   int
	found   bool
	inside  bool
	skip    int
	cells   int
	filled  bool
	reading bool
	// The open alternate-content blocks.
	choices []docxChoice
	// Where the last text that is not blank ends.
	visible int
}

func (b *docxBody) token(token xml.Token) error {
	switch item := token.(type) {
	case xml.StartElement:
		b.depth++
		if b.depth == 1 && (!word(item.Name) || item.Name.Local != "document") {
			return errDocx
		}
		if b.depth == 2 && word(item.Name) && item.Name.Local == "body" {
			b.found, b.inside = true, true
		}
		if !b.inside {
			return nil
		}
		if b.skip > 0 {
			b.skip++
			return nil
		}
		name := item.Name.Local
		// Alternate content holds several versions of the same thing. Take the
		// first one that has text, and nothing of the ones before it.
		if alternate(item.Name) {
			if last := len(b.choices) - 1; name == "AlternateContent" {
				b.choices = append(b.choices, docxChoice{start: b.text.Len(), filled: b.filled})
			} else if last >= 0 && b.visible > b.choices[last].start {
				b.skip = 1
			} else if last >= 0 {
				b.dropBlank(&b.choices[last])
			}
			return nil
		}
		if word(item.Name) && (name == "del" || name == "moveFrom") {
			b.skip = 1
			return nil
		}
		if !word(item.Name) {
			return nil
		}
		switch name {
		case "t":
			b.reading = true
		case "tab":
			b.text.WriteByte(' ')
		case "br", "cr":
			b.breakLine()
		case "tr":
			if b.cells == 0 {
				b.filled = false
			}
		case "tc":
			if b.cells == 0 && b.filled {
				b.text.WriteString("| ")
			}
			b.filled = true
			b.cells++
		}
	case xml.EndElement:
		b.depth--
		if !b.inside {
			return nil
		}
		if b.depth == 1 {
			b.inside = false
		}
		if b.skip > 0 {
			b.skip--
			return nil
		}
		if last := len(b.choices) - 1; last >= 0 && alternate(item.Name) && item.Name.Local == "AlternateContent" {
			// Every version was blank: leave a space, so words stay apart.
			if open := &b.choices[last]; b.visible <= open.start {
				if b.dropBlank(open); open.dropped {
					b.text.WriteByte(' ')
				}
			}
			b.choices = b.choices[:last]
		}
		if !word(item.Name) {
			return nil
		}
		switch item.Name.Local {
		case "t":
			b.reading = false
		case "p":
			b.breakLine()
		case "tc":
			b.cells--
		case "tr":
			b.breakLine()
		}
	case xml.CharData:
		if b.reading && b.skip == 0 {
			b.text.Write(item)
			if len(bytes.TrimSpace(item)) > 0 {
				b.visible = b.text.Len()
			}
		}
	}
	// A blank version may still be dropped, so it does not count yet. The size
	// of the part limits what it can hold.
	size := b.text.Len()
	for _, open := range b.choices {
		if b.visible <= open.start {
			size = open.start
			break
		}
	}
	if size > maxSourceBytes {
		return errDocxLimit
	}
	return nil
}

// dropBlank forgets what was collected since an alternate-content block started.
func (b *docxBody) dropBlank(from *docxChoice) {
	from.dropped = from.dropped || b.text.Len() > from.start
	b.text.Truncate(from.start)
	b.filled = from.filled
}

// breakLine keeps a table row on one line, whatever its cells contain.
func (b *docxBody) breakLine() {
	if b.cells > 0 {
		b.text.WriteByte(' ')
	} else {
		b.text.WriteByte('\n')
	}
}

func alternate(name xml.Name) bool {
	return name.Space == "http://schemas.openxmlformats.org/markup-compatibility/2006"
}

func word(name xml.Name) bool {
	return name.Space == "http://schemas.openxmlformats.org/wordprocessingml/2006/main" || name.Space == "http://purl.oclc.org/ooxml/wordprocessingml/main"
}
