package rag

import (
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

func isCSV(name string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(name)), ".csv")
}

// parseCSV picks the separator that splits the parsed header into the most
// columns while every record has as many fields as that header.
func parseCSV(text string) ([][]string, error) {
	var best [][]string
	var failure error
	widest := 0
	for _, mark := range []rune{',', ';', '\t'} {
		reader := csv.NewReader(strings.NewReader(text))
		reader.Comma = mark
		header, err := reader.Read()
		if err != nil {
			failure = cmp.Or(failure, err)
			continue
		}
		rest, err := reader.ReadAll()
		if err != nil {
			if len(header) > widest {
				widest, failure = len(header), err
			}
			continue
		}
		if best == nil || len(header) > len(best[0]) {
			best = append([][]string{header}, rest...)
		}
	}
	// One column means nothing if another separator splits the header.
	if best == nil || len(best[0]) == 1 && widest > 1 {
		return nil, failure
	}
	return best, nil
}

// csvRows writes each record on one line with its column names, such as
// "Plan: Basic; Price: 10", so that a passage makes sense without the header.
// An empty cell stays as "(empty)", so its column can still be found. A problem
// says why the text must be indexed as it is. Cells are data: formulas are
// never evaluated.
func csvRows(text string) (rows []string, blank int, problem string) {
	records, err := parseCSV(text)
	switch {
	case errors.Is(err, csv.ErrFieldCount):
		return nil, 0, "the rows do not all have the same number of fields"
	case err != nil:
		return nil, 0, "it is not valid CSV"
	case len(records) < 2:
		return nil, 0, "it has no rows below the first one"
	}
	seen := map[string]bool{}
	for i, name := range records[0] {
		name = strings.Join(strings.Fields(name), " ")
		if _, err := strconv.ParseFloat(name, 64); err == nil || name == "" || seen[name] {
			return nil, 0, "the first row does not hold a different name for each column"
		}
		seen[name], records[0][i] = true, name
	}
	size := 0
	for _, record := range records[1:] {
		// Column names can be long and rows many, so add up the length of a row
		// before writing it.
		filled := false
		for i, cell := range record {
			record[i] = strings.Join(strings.Fields(cell), " ")
			filled = filled || record[i] != ""
		}
		if !filled {
			blank++
			continue
		}
		for i := range record {
			record[i] = cmp.Or(record[i], "(empty)")
			size += len(records[0][i]) + len(": ") + len(record[i]) + len("; ")
		}
		size -= len("; ") - len("\n") // the last cell ends the row
		if size > maxSourceBytes {
			return nil, 0, "repeating the column names on every row makes it larger than 256 KiB"
		}
		for i := range record {
			record[i] = records[0][i] + ": " + record[i]
		}
		rows = append(rows, strings.Join(record, "; "))
	}
	if len(rows) == 0 {
		return nil, 0, "all rows are empty"
	}
	return rows, blank, ""
}

// indexCSV indexes a table by row. The note tells the person how the file was
// indexed. Without chunks, the caller indexes the text as it is.
func indexCSV(source Source, raw string, limit int) (chunks []Chunk, note string) {
	rows, blank, problem := csvRows(raw)
	if problem == "" {
		if passages, ok := rowPassages(rows, limit); ok {
			note = fmt.Sprintf("Indexed by row with column names. Rows: %d.", len(rows))
			if blank > 0 {
				note += fmt.Sprintf(" Empty rows left out: %d.", blank)
			}
			for i, text := range passages {
				chunks = append(chunks, source.chunk(i+1, text, embedding(text)))
			}
			return chunks, note
		}
		problem = "a row is longer than 16 KiB or the rows need more than 512 passages"
	}
	return nil, "Indexed as plain text, without column names, because " + problem + "."
}

// rowPassages packs whole rows into passages of up to limit words. A longer
// row gets its own passage. Rows never overlap or split.
func rowPassages(rows []string, limit int) ([]string, bool) {
	passages := []string{}
	words := 0
	for _, row := range rows {
		count := len(strings.Fields(row))
		if last := len(passages) - 1; last >= 0 && words+count <= limit && len(passages[last])+1+len(row) <= maxPassageBytes {
			passages[last] += "\n" + row
			words += count
			continue
		}
		if len(row) > maxPassageBytes || len(passages) == maxChunks {
			return nil, false
		}
		passages, words = append(passages, row), count
	}
	return passages, true
}
