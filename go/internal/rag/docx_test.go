package rag

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"hash/crc32"
	"runtime"
	"strings"
	"testing"
	"time"
)

const docxTypes = `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/word/document.xml" ContentType="` + docxMain + `"/></Types>`

func docxBytes(t *testing.T, parts ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for i := 0; i < len(parts); i += 2 {
		file, err := archive.Create(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err = file.Write([]byte(parts[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func docxWith(t *testing.T, body string) []byte {
	return docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", docxDocument(body))
}

func docxDocument(body string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><w:body>` + body + `</w:body></w:document>`
}

func docxParagraph(text string) string { return "<w:p><w:r><w:t>" + text + "</w:t></w:r></w:p>" }

func TestDocxText(t *testing.T) {
	cell := func(body string) string { return "<w:tc>" + body + "</w:tc>" }
	raw := docxBytes(t, "[Content_Types].xml", docxTypes, "word/header1.xml", "hidden header", "word/media/image1.png", "\x89PNG",
		"word/document.xml", docxDocument(docxParagraph("Refund policy")+
			`<w:p><w:r><w:t xml:space="preserve">Customers have </w:t></w:r><w:del><w:r><w:t>14</w:t><w:delText>14</w:delText></w:r></w:del><w:ins><w:r><w:t>21</w:t></w:r></w:ins><w:r><w:t xml:space="preserve"> days &amp; free returns.</w:t><w:br/><w:t>Keep</w:t><w:tab/><w:t>receipts.</w:t><w:instrText>HYPERLINK</w:instrText></w:r></w:p>`+
			"<w:tbl><w:tr>"+cell(docxParagraph("Plan"))+cell(docxParagraph("Price"))+"</w:tr><w:tr>"+cell(docxParagraph("Basic")+docxParagraph("yearly"))+cell(docxParagraph("10"))+"</w:tr></w:tbl>"+
			`<mc:AlternateContent><mc:Choice>`+docxParagraph("Box")+`</mc:Choice><mc:Fallback>`+docxParagraph("Box")+`</mc:Fallback></mc:AlternateContent><a:p><a:t>chart label</a:t></a:p>`))
	got, err := DocxText(raw)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(got, "\n")
	for i := range lines {
		lines[i] = strings.Join(strings.Fields(lines[i]), " ")
	}
	want := "Refund policy\nCustomers have 21 days & free returns.\nKeep receipts.\nPlan | Price\nBasic yearly | 10\nBox"
	if strings.Join(lines, "\n") != want {
		t.Fatalf("got %q", lines)
	}
	chunks := indexed(t, "Refunds.docx", got, Defaults())
	if answer := ExtractForQuestion("What is the refund policy?", []Citation{chunks[0].Citation}); answer != "Refund policy\nCustomers have 21 days & free returns. [1]" {
		t.Fatal(answer)
	}
}

func TestDocxLimits(t *testing.T) {
	many := []string{"[Content_Types].xml", docxTypes, "word/document.xml", docxDocument(docxParagraph("x"))}
	for i := range maxDocxEntries {
		many = append(many, fmt.Sprintf("word/media/%d", i), "")
	}
	// Varied words, so that the text limit applies before the expansion limit.
	var long strings.Builder
	for i := range maxSourceBytes / 6 {
		long.WriteString(docxParagraph(fmt.Sprintf("%x", uint32(i)*2654435761)))
	}
	// Varied, so that the token limit applies before the expansion limit.
	var signs strings.Builder
	for i := uint32(0); signs.Len() < maxDocxToken; i++ {
		fmt.Fprintf(&signs, "<%08x>", i*2654435761)
	}
	entries := docxBytes(t, many...)
	// The end record can claim fewer entries than the directory holds.
	lying := bytes.Clone(entries)
	copy(lying[len(lying)-14:], []byte{1, 0, 1, 0})
	plain := []string{"[Content_Types].xml", docxTypes, "word/document.xml", docxDocument(docxParagraph("x"))}
	macro := strings.Replace(docxTypes, docxMain, "application/vnd.ms-word.document.macroEnabled.main+xml", 1)
	for name, tc := range map[string]struct {
		raw  []byte
		want error
	}{
		"file size":                         {make([]byte, MaxDocxBytes+1), errDocxLimit},
		"entries":                           {entries, errDocxLimit},
		"hidden entries":                    {lying, errDocxLimit},
		"expansion":                         {docxWith(t, docxParagraph("x")+strings.Repeat("<a:p/>", 700000)), errDocxLimit},
		"depth":                             {docxWith(t, strings.Repeat("<w:p>", maxDocxDepth)+strings.Repeat("</w:p>", maxDocxDepth)), errDocxLimit},
		"text":                              {docxWith(t, long.String()), errDocxLimit},
		"not a zip":                         {[]byte("%PDF-1.7"), errDocx},
		"empty":                             {nil, errDocx},
		"no parts":                          {docxBytes(t, "a.txt", "x"), errDocx},
		"macros":                            {docxBytes(t, "[Content_Types].xml", macro, "word/document.xml", docxDocument(docxParagraph("x"))), errDocx},
		"macro part":                        {docxBytes(t, append(plain, "word/VBAProject.bin", "x")...), errDocxMacros},
		"renamed macro part":                {docxBytes(t, "[Content_Types].xml", strings.Replace(docxTypes, "</Types>", `<Default Extension="dat" ContentType="application/vnd.ms-office.vbaProject"/></Types>`, 1), "word/document.xml", docxDocument(docxParagraph("x"))), errDocxMacros},
		"macro data part":                   {docxBytes(t, "[Content_Types].xml", strings.Replace(docxTypes, "</Types>", `<Default Extension="dat" ContentType="application/vnd.ms-word.vbaData+xml"/></Types>`, 1), "word/document.xml", docxDocument(docxParagraph("x"))), errDocxMacros},
		"prefixed type before the real one": {docxBytes(t, "[Content_Types].xml", strings.Replace(docxTypes, "</Types>", `<Override PartName="/a.dat" xmlns:x="urn:x" x:ContentType="image/png" ContentType="application/vnd.ms-office.vbaProject"/></Types>`, 1), "word/document.xml", docxDocument(docxParagraph("x"))), errDocx},
		"prefixed part name":                {docxBytes(t, "[Content_Types].xml", strings.Replace(docxTypes, "</Types>", `<Override xmlns:x="urn:x" x:PartName="/a.dat" PartName="/b.dat" ContentType="image/png"/></Types>`, 1), "word/document.xml", docxDocument(docxParagraph("x"))), errDocx},
		"repeated type":                     {docxBytes(t, "[Content_Types].xml", strings.Replace(docxTypes, "</Types>", `<Override PartName="/a.dat" ContentType="image/png" ContentType="application/vnd.ms-office.vbaProject"/></Types>`, 1), "word/document.xml", docxDocument(docxParagraph("x"))), errDocx},
		"declaration of another namespace":  {docxBytes(t, "[Content_Types].xml", strings.Replace(docxTypes, "</Types>", `<x:Override xmlns:x="urn:x" PartName="/a.dat" ContentType="image/png"/></Types>`, 1), "word/document.xml", docxDocument(docxParagraph("x"))), errDocx},
		"missing part":                      {docxBytes(t, "[Content_Types].xml", docxTypes), errDocx},
		"no body":                           {docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", strings.NewReplacer("<w:body>", "", "</w:body>", "").Replace(docxDocument(docxParagraph("x")))), errDocx},
		"other root":                        {docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", strings.ReplaceAll(docxDocument(docxParagraph("x")), "w:document", "w:other")), errDocx},
		"long comment":                      {docxWith(t, "<!--"+signs.String()+"-->"+docxParagraph("x")), errDocxLimit},
		"long CDATA":                        {docxWith(t, "<w:p><![CDATA["+signs.String()+"]]></w:p>"+docxParagraph("x")), errDocxLimit},
		"long instruction":                  {docxWith(t, "<?x "+signs.String()+"?>"+docxParagraph("x")), errDocxLimit},
		"attributes":                        {docxWith(t, "<w:p"+strings.Repeat(` a=""`, maxDocxAttributes+1)+"/>"+docxParagraph("x")), errDocxLimit},
		"declared size":                     {docxDeclaring(t, 1<<32-2), errDocxLimit},
		"overflowing size":                  {docxDeclaring(t, 1<<62+1<<40), errDocxLimit},
		"two bodies":                        {docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", docxDocument(""), "word/document.xml", docxDocument("")), errDocx},
		"broken XML":                        {docxWith(t, "<w:p>"), errDocx},
		"plain document type":               {docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", "<!DOCTYPE document>"+strings.TrimPrefix(docxDocument(docxParagraph("x")), `<?xml version="1.0" encoding="UTF-8"?>`)), errDocx},
		"external entity":                   {docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", `<!DOCTYPE d [<!ENTITY x SYSTEM "file:///etc/passwd">]><d>&x;</d>`), errDocx},
	} {
		if text, err := DocxText(tc.raw); !errors.Is(err, tc.want) || text != "" {
			t.Errorf("%s: %q %v", name, text, err)
		}
	}
	if text, err := DocxText(docxWith(t, "<w:p/>")); err == nil || text != "" {
		t.Error("accepted a document without text")
	}
}

// docxDeclaring returns a small file whose main part expands about 1,000 times
// and claims the given packed size.
func docxDeclaring(t *testing.T, size uint64) []byte {
	t.Helper()
	text := []byte(docxDocument(docxParagraph("x") + strings.Repeat("<a:p/>", 700000)))
	var packed bytes.Buffer
	flat, err := flate.NewWriter(&packed, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = flat.Write(text)
	_ = flat.Close()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	types, err := archive.Create("[Content_Types].xml")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = types.Write([]byte(docxTypes))
	part, err := archive.CreateRaw(&zip.FileHeader{Name: "word/document.xml", Method: zip.Deflate, CRC32: crc32.ChecksumIEEE(text), CompressedSize64: size, UncompressedSize64: uint64(len(text))})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(packed.Bytes())
	if err = archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// Text outside the body, and text after comments, CDATA and quoted signs.
func TestDocxReadsOnlyTheBody(t *testing.T) {
	document := strings.NewReplacer("<w:body>", docxParagraph("before")+"<w:body>", "</w:body>", "</w:body>"+docxParagraph("after")).
		Replace(docxDocument(`<!-- a > b --><w:p w:x="1 > 0"><w:r><w:t><![CDATA[a < b]]></w:t></w:r></w:p><?x y?>` + docxParagraph("end")))
	got, err := DocxText(docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", document))
	if err != nil || got != "a < b\nend" {
		t.Fatalf("%q %v", got, err)
	}
}

// Alternate content holds several versions of one thing. Only one may count.
func TestDocxAlternateContent(t *testing.T) {
	block := func(parts ...string) string {
		return "<mc:AlternateContent>" + strings.Join(parts, "") + "</mc:AlternateContent>"
	}
	choice := func(body string) string { return `<mc:Choice Requires="x">` + body + "</mc:Choice>" }
	fallback := func(body string) string { return "<mc:Fallback>" + body + "</mc:Fallback>" }
	drawing := "<w:p><w:r><a:graphic/></w:r></w:p>"
	// 300 KiB of blank text that does not compress so well that it looks like a
	// zip bomb, which is another limit.
	spaces := ""
	for i, blank := uint32(1), []byte(nil); spaces == ""; i = i*1664525 + 1013904223 {
		if blank = append(blank, " \t\n "[i>>30]); len(blank) == 60<<10 {
			spaces = strings.Repeat(docxParagraph(string(blank)), 5)
		}
	}
	for name, tc := range map[string][2]string{
		"same text":            {block(choice(docxParagraph("Box")), fallback(docxParagraph("Box"))), "Box"},
		"drawing, then text":   {block(choice(drawing), fallback(docxParagraph("Refunds take 5 days"))), "Refunds take 5 days"},
		"several choices":      {block(choice(docxParagraph("one")), choice(docxParagraph("two")), fallback(docxParagraph("three"))), "one"},
		"inside another":       {block(choice(block(choice(drawing), fallback(docxParagraph("inner")))), fallback(docxParagraph("outer"))), "inner"},
		"after a closed block": {block(choice(docxParagraph("one"))) + block(choice(drawing), fallback(docxParagraph("two"))), "one two"},
		"empty table first":    {block(choice("<w:tbl><w:tr><w:tc><w:p/></w:tc><w:tc><w:p/></w:tc></w:tr></w:tbl>"), fallback(docxParagraph("words"))), "words"},
		"blank in a cell":      {"<w:tbl><w:tr><w:tc>" + docxParagraph("a") + "</w:tc><w:tc>" + block(choice("<w:tbl><w:tr><w:tc><w:p/></w:tc></w:tr></w:tbl>"), fallback(docxParagraph("b"))) + "</w:tc></w:tr></w:tbl>", "a | b"},
		"only a blank table":   {block(choice("<w:tbl><w:tr><w:tc><w:p/></w:tc><w:tc><w:p/></w:tc></w:tr></w:tbl>")), ""},
		"blank between words":  {"<w:p><w:r><w:t>left</w:t></w:r>" + block(choice("<w:r><w:br/></w:r>")) + "<w:r><w:t>right</w:t></w:r></w:p>", "left right"},
		"blank, then nothing":  {"<w:p><w:r><w:t>left</w:t></w:r>" + block(choice("<w:r><w:br/></w:r>"), fallback("")) + "<w:r><w:t>right</w:t></w:r></w:p>", "left right"},
		"large blank inside":   {block(choice(docxParagraph("Introduction") + block(choice(spaces), fallback(docxParagraph("Returns"))))), "Introduction Returns"},
		"large blank first":    {block(choice(spaces), fallback(docxParagraph("words"))), "words"},
		"other namespace":      {"<a:Fallback>" + docxParagraph("kept") + "</a:Fallback>", "kept"},
	} {
		got, err := DocxText(docxWith(t, docxParagraph("start")+tc[0]+docxParagraph("end")))
		if text := strings.Join(strings.Fields(got), " "); err != nil || text != strings.Join(strings.Fields("start "+tc[1]+" end"), " ") {
			t.Errorf("%s: %q %v", name, text, err)
		}
	}
	// Blank text counts once it belongs to a version that is kept.
	for name, body := range map[string]string{
		"blank, then words": block(choice(spaces + docxParagraph("words"))),
		"no alternatives":   spaces,
	} {
		if _, err := DocxText(docxWith(t, body)); !errors.Is(err, errDocxLimit) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDocxAllowsAnyPrefixName(t *testing.T) {
	types := strings.Replace(docxTypes, "<Types ", `<Types xmlns:PartName="urn:a" xmlns:ContentType="urn:b" `, 1)
	if types == docxTypes {
		t.Fatal("the fixture did not change")
	}
	if got, err := DocxText(docxBytes(t, "[Content_Types].xml", types, "word/document.xml", docxDocument(docxParagraph("x")))); got != "x" || err != nil {
		t.Fatalf("%q %v", got, err)
	}
}

// A file within every limit, with as many attributes as allowed, read twice at
// the same time. The heap may grow, but not with the size of the document.
func TestDocxPeakMemory(t *testing.T) {
	var body strings.Builder
	for i := uint32(0); body.Len() < 7<<20; i++ {
		fmt.Fprintf(&body, `<w:p b%08x="%08x"%s/>`, i*2654435761, i*40503, strings.Repeat(` a=""`, maxDocxAttributes-1))
	}
	raw := docxWith(t, docxParagraph("x")+body.String())
	runtime.GC()
	var start, now runtime.MemStats
	runtime.ReadMemStats(&start)
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := DocxText(raw)
			done <- err
		}()
	}
	peak := start.HeapAlloc
	for finished := 0; finished < 2; {
		select {
		case err := <-done:
			if finished++; err != nil {
				t.Fatal(err)
			}
		default:
			runtime.ReadMemStats(&now)
			peak = max(peak, now.HeapAlloc)
			time.Sleep(time.Millisecond)
		}
	}
	t.Logf("%d KiB of file, %d MiB of XML, heap grew by at most %d MiB", len(raw)>>10, body.Len()>>20, (peak-start.HeapAlloc)>>20)
	if peak-start.HeapAlloc > 64<<20 {
		t.Errorf("the heap grew by %d MiB", (peak-start.HeapAlloc)>>20)
	}
}

// All memory that a parse allocates is an upper bound for its peak.
func TestDocxMemory(t *testing.T) {
	var tag strings.Builder
	for i := uint32(0); tag.Len() < 7<<20; i++ {
		fmt.Fprintf(&tag, ` a%08x=""%s`, i*2654435761, strings.Repeat(` a=""`, 20))
	}
	many := []string{"[Content_Types].xml", docxTypes, "word/document.xml", docxDocument(docxParagraph("x"))}
	for i := range 15000 {
		many = append(many, fmt.Sprintf("%05d", i), "")
	}
	for name, raw := range map[string][]byte{
		"one tag with 1.3 million attributes": docxWith(t, "<w:p"+tag.String()+"/>"),
		"one long document type":              docxBytes(t, "[Content_Types].xml", docxTypes, "word/document.xml", "<!DOCTYPE d ["+strings.Repeat("<a"+tag.String()[:4000]+">", 1500)+"]>"),
		"15,000 entries":                      docxBytes(t, many...),
	} {
		if len(raw) > MaxDocxBytes {
			t.Fatalf("%s: the test file has %d bytes", name, len(raw))
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := DocxText(raw)
		runtime.ReadMemStats(&after)
		used := after.TotalAlloc - before.TotalAlloc
		t.Logf("%s: %d KiB allocated for a file of %d KiB", name, used>>10, len(raw)>>10)
		if err == nil || used > 4<<20 {
			t.Errorf("%s: %d KiB, %v", name, used>>10, err)
		}
	}
}

// Blank text before many alternate versions must not be read again for each one.
func TestDocxAlternateContentTime(t *testing.T) {
	blank := strings.Repeat("<w:p><w:r><w:t>"+strings.Repeat(" ", 48<<10)+"</w:t></w:r></w:p>", 5)
	var choices strings.Builder
	for i := uint32(0); i < 150000; i++ {
		fmt.Fprintf(&choices, `<mc:Choice Requires="%08x"/>`, i*2654435761)
	}
	versions := choices.String()
	read := func(before string) time.Duration {
		t.Helper()
		raw := docxWith(t, docxParagraph("x")+"<mc:AlternateContent>"+before+versions+"<mc:Fallback>"+docxParagraph("words")+"</mc:Fallback></mc:AlternateContent>")
		started := time.Now()
		text, err := DocxText(raw)
		if err != nil || !strings.HasSuffix(text, "words") {
			t.Fatalf("%d characters, %v", len(text), err)
		}
		return time.Since(started)
	}
	// A busy machine slows both files. Only reading again slows just one.
	if took := read(blank); took > 5*time.Second {
		if plain := read(""); took > 10*plain {
			t.Errorf("took %v, and %v without the blank text", took, plain)
		}
	}
}
