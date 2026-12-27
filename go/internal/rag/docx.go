package rag

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strings"
)

// Limits for Word files. Only two parts of the archive are ever expanded: the
// content list and the main text. Images, macros, embedded files and links are
// not opened.
const (
	MaxDocxBytes     = 2 << 20
	maxDocxEntries   = 1000
	maxDocxPart      = 8 << 20
	maxDocxExpansion = 100
	maxDocxDepth     = 100
)

var errDocx = errors.New("this is not a readable Word document (.docx), save it again in Word or paste its text")
var errDocxLimit = errors.New("the Word document is too large or too complex, use a file of up to 2 MiB with up to 256 KiB of text, split it or paste its text")

const docxMain = "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"

// DocxText returns the body text of a Word document, one paragraph or table row
// per line. It leaves out headers, footers, notes, comments and deleted text.
func DocxText(raw []byte) (string, error) {
	if len(raw) > MaxDocxBytes {
		return "", errDocxLimit
	}
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", errDocx
	}
	if len(archive.File) > maxDocxEntries {
		return "", errDocxLimit
	}
	main := ""
	err = readDocxPart(archive, "[Content_Types].xml", func(token xml.Token) error {
		if start, ok := token.(xml.StartElement); ok && start.Name.Local == "Override" && attribute(start, "ContentType") == docxMain {
			if main != "" {
				return errDocx
			}
			main = strings.TrimPrefix(attribute(start, "PartName"), "/")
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
	if err = readDocxPart(archive, main, body.token); err != nil {
		return "", err
	}
	text := strings.TrimSpace(body.text.String())
	if text == "" {
		return "", errors.New("the Word document has no text, a scanned page needs its text pasted in")
	}
	return text, nil
}

func attribute(start xml.StartElement, name string) string {
	for _, item := range start.Attr {
		if item.Name.Local == name {
			return item.Value
		}
	}
	return ""
}

// readDocxPart streams one XML part. It trusts the bytes it reads, not the sizes
// that the archive declares. The decoder never fetches anything, and a document
// type, the only place to define entities, is refused.
func readDocxPart(archive *zip.Reader, name string, visit func(xml.Token) error) error {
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
	limit := min(int64(maxDocxPart), max(int64(part.CompressedSize64)*maxDocxExpansion, 64<<10))
	limited := &io.LimitedReader{R: content, N: limit + 1}
	decoder := xml.NewDecoder(limited)
	depth := 0
	for {
		token, err := decoder.Token()
		if limited.N <= 0 {
			return errDocxLimit
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errDocx
		}
		switch token.(type) {
		case xml.Directive:
			return errDocx
		case xml.StartElement:
			if depth++; depth > maxDocxDepth {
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

type docxBody struct {
	text    strings.Builder
	skip    int
	cells   int
	filled  bool
	reading bool
}

func (b *docxBody) token(token xml.Token) error {
	switch item := token.(type) {
	case xml.StartElement:
		if b.skip > 0 {
			b.skip++
			return nil
		}
		name := item.Name.Local
		// A fallback repeats the text of the choice before it.
		if name == "Fallback" || word(item.Name) && (name == "del" || name == "moveFrom") {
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
		if b.skip > 0 {
			b.skip--
			return nil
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
		}
	}
	if b.text.Len() > maxSourceBytes {
		return errDocxLimit
	}
	return nil
}

// breakLine keeps a table row on one line, whatever its cells contain.
func (b *docxBody) breakLine() {
	if b.cells > 0 {
		b.text.WriteByte(' ')
	} else {
		b.text.WriteByte('\n')
	}
}

func word(name xml.Name) bool {
	return name.Space == "http://schemas.openxmlformats.org/wordprocessingml/2006/main" || name.Space == "http://purl.oclc.org/ooxml/wordprocessingml/main"
}
