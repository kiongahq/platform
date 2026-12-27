// Package tabular reads the start of a CSV file for a preview. It never keeps
// or changes the file, and its errors name lines and columns, never values.
package tabular

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxColumns bounds a preview. A wider file is almost always a wrong separator
// or not a table.
const MaxColumns = 500

// Column is one header and the type that every previewed value fits.
type Column struct {
	Name  string `json:"name"`
	Type  string `json:"type"` // integer, number, boolean, date, text or empty
	Empty int    `json:"empty"`
}

// Table is the start of a CSV file. RowsRead is the number of rows the types
// were inferred from; Partial means the file continues past them.
type Table struct {
	Columns  []Column   `json:"columns"`
	Rows     [][]string `json:"rows"`
	RowsRead int        `json:"rows_read"`
	Partial  bool       `json:"partial"`
}

// ParseCSV reads content and keeps up to maxRows rows. cut means content stops
// at a byte limit, so its last record may be incomplete and is dropped.
func ParseCSV(content []byte, cut bool, maxRows int) (Table, error) {
	content = bytes.TrimPrefix(content, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(content)) == 0 {
		return Table{}, errors.New("the file is empty")
	}
	if bytes.IndexByte(content, 0) >= 0 {
		return Table{}, errors.New("the file is not UTF-8 text")
	}
	reader := csv.NewReader(bytes.NewReader(content))
	var records [][]string
	columns := 0
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		// Only a record that reaches the end of the content can be cut.
		if cut && reader.InputOffset() >= int64(len(content)) && incomplete(content, err, columns) {
			break
		}
		if err != nil {
			return Table{}, readable(err)
		}
		records = append(records, record)
		columns = len(records[0])
	}
	if len(records) == 0 {
		return Table{}, errors.New("the header row is longer than the preview limit")
	}
	for i, record := range records {
		if !isText(record) {
			return Table{}, fmt.Errorf("row %d is not UTF-8 text", i+1)
		}
	}
	header, rows := records[0], records[1:]
	if err := checkHeader(header); err != nil {
		return Table{}, err
	}
	table := Table{Columns: make([]Column, len(header)), Rows: [][]string{}, RowsRead: len(rows), Partial: cut || len(rows) > maxRows}
	for i, name := range header {
		table.Columns[i] = Column{Name: strings.TrimSpace(name)}
		table.Columns[i].Type, table.Columns[i].Empty = inferType(rows, i)
	}
	table.Rows = append(table.Rows, rows[:min(len(rows), maxRows)]...)
	return table, nil
}

// CheckCSV reads a whole file by the rules ParseCSV applies to its start, and
// returns the number of rows below the header. It keeps one record at a time.
func CheckCSV(content []byte) (int, error) {
	content = bytes.TrimPrefix(content, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(content)) == 0 {
		return 0, errors.New("the file is empty")
	}
	if bytes.IndexByte(content, 0) >= 0 {
		return 0, errors.New("the file is not UTF-8 text")
	}
	if row := tooWide(content); row > 0 {
		return 0, wide(row)
	}
	reader := csv.NewReader(bytes.NewReader(content))
	reader.ReuseRecord = true
	for records := 0; ; records++ {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			if records < 2 {
				return 0, errors.New("the file has a header but no rows")
			}
			return records - 1, nil
		}
		if err != nil {
			return 0, readable(err)
		}
		if !isText(record) {
			return 0, fmt.Errorf("row %d is not UTF-8 text", records+1)
		}
		if records == 0 {
			if err := checkHeader(record); err != nil {
				return 0, err
			}
		}
	}
}

// tooWide returns the first row with more than MaxColumns columns, or 0. The
// parser builds a whole row before anything can count it, so a small file of
// commas would take many times its size in memory. Up to the first misplaced
// quote, where the parser stops, both split rows the same way.
func tooWide(content []byte) int {
	quoted, row, columns := false, 1, 1
	for _, char := range content {
		switch {
		case char == '"':
			quoted = !quoted
		case quoted:
		case char == '\n':
			row, columns = row+1, 1
		case char == ',':
			if columns++; columns > MaxColumns {
				return row
			}
		}
	}
	return 0
}

func wide(row int) error { return fmt.Errorf("row %d has more than %d columns", row, MaxColumns) }

// isText refuses the replacement character too: the storage proxy sends text,
// so bytes that were not UTF-8 arrive as that character.
func isText(record []string) bool {
	for _, value := range record {
		if !utf8.ValidString(value) || strings.ContainsRune(value, utf8.RuneError) {
			return false
		}
	}
	return true
}

func checkHeader(header []string) error {
	if len(header) > MaxColumns {
		return wide(1)
	}
	seen := map[string]int{}
	for i, name := range header {
		name = strings.TrimSpace(name)
		if name == "" {
			return fmt.Errorf("column %d has no name", i+1)
		}
		if first, ok := seen[name]; ok {
			return fmt.Errorf("columns %d and %d have the same name", first, i+1)
		}
		seen[name] = i + 1
	}
	return nil
}

// incomplete reports whether the last record of cut content stops early, so
// that more bytes could still make it valid. A line break ends a record unless
// it is inside an open quote.
func incomplete(content []byte, err error, columns int) bool {
	if err == nil || errors.Is(err, csv.ErrFieldCount) {
		if content[len(content)-1] == '\n' {
			return false // The whole record was read.
		}
	} else if !errors.Is(err, csv.ErrQuote) {
		return false
	}
	// Read the last record again with its quote closed, if one is open.
	if errors.Is(err, csv.ErrQuote) {
		content = append(bytes.Clone(content), '"')
	}
	reader := csv.NewReader(bytes.NewReader(content))
	reader.FieldsPerRecord = -1
	var last []string
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			// Bytes can be added to a record, but not taken away.
			return columns == 0 || len(last) <= columns
		}
		if err != nil {
			return false
		}
		last = record
	}
}

func readable(err error) error {
	var parse *csv.ParseError
	if !errors.As(err, &parse) {
		return errors.New("the file is not valid CSV")
	}
	if errors.Is(parse.Err, csv.ErrFieldCount) {
		return fmt.Errorf("line %d has a different number of columns from the header", parse.Line)
	}
	return fmt.Errorf("line %d has a quote in the wrong place", parse.Line)
}

// inferType returns the narrowest type every non-empty value fits. A number
// with a leading zero is text, because it is usually a code.
func inferType(rows [][]string, column int) (kind string, empty int) {
	fits := []struct {
		name string
		ok   func(string) bool
	}{
		{"boolean", func(v string) bool { l := strings.ToLower(v); return l == "true" || l == "false" }},
		{"integer", func(v string) bool { _, err := strconv.ParseInt(v, 10, 64); return err == nil && !padded(v) }},
		{"number", func(v string) bool { return !padded(v) && decimal(v) }},
		{"date", isDate},
	}
	for _, row := range rows {
		value := strings.TrimSpace(row[column])
		if value == "" {
			empty++
			continue
		}
		kept := fits[:0]
		for _, fit := range fits {
			if fit.ok(value) {
				kept = append(kept, fit)
			}
		}
		fits = kept
	}
	switch {
	case empty == len(rows):
		return "empty", empty
	case len(fits) == 0:
		return "text", empty
	}
	return fits[0].name, empty
}

func padded(value string) bool {
	digits := strings.TrimLeft(value, "+-")
	return len(digits) > 1 && digits[0] == '0' && digits[1] >= '0' && digits[1] <= '9'
}

// decimal accepts ordinary and scientific notation only. ParseFloat also
// accepts names such as NaN and Inf, hexadecimal and underscores.
func decimal(value string) bool {
	if strings.Trim(value, "0123456789+-.eE") != "" {
		return false
	}
	_, err := strconv.ParseFloat(value, 64)
	return err == nil
}

func isDate(value string) bool {
	for _, layout := range []string{time.DateOnly, time.DateTime, time.RFC3339} {
		if _, err := time.Parse(layout, value); err == nil {
			return true
		}
	}
	return false
}
