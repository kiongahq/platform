package rag

import (
	"encoding/csv"
	"strconv"
	"strings"
)

func isCSV(name string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(name)), ".csv")
}

// csvRows writes each record on one line with its column names, such as
// "Plan: Basic; Price: 10", so that a passage makes sense without the header.
// It reports false when the text is not a regular table with a header row, or
// when repeated names make it larger than a source may be. Cells are data:
// formulas are never evaluated.
func csvRows(text string) ([]string, bool) {
	first, _, _ := strings.Cut(strings.TrimLeft(text, "\r\n"), "\n")
	reader := csv.NewReader(strings.NewReader(text))
	for _, mark := range []rune{';', '\t'} {
		if strings.Count(first, string(mark)) > strings.Count(first, string(reader.Comma)) {
			reader.Comma = mark
		}
	}
	// Every record must have as many fields as the header.
	records, err := reader.ReadAll()
	if err != nil || len(records) < 2 {
		return nil, false
	}
	seen := map[string]bool{}
	for i, name := range records[0] {
		name = strings.Join(strings.Fields(name), " ")
		if _, err := strconv.ParseFloat(name, 64); err == nil || name == "" || seen[name] {
			return nil, false
		}
		seen[name], records[0][i] = true, name
	}
	rows := make([]string, 0, len(records)-1)
	size := 0
	for _, record := range records[1:] {
		var row strings.Builder
		for i, cell := range record {
			if cell = strings.Join(strings.Fields(cell), " "); cell == "" {
				continue
			}
			if row.Len() > 0 {
				row.WriteString("; ")
			}
			row.WriteString(records[0][i] + ": " + cell)
		}
		if row.Len() == 0 {
			continue
		}
		if size += row.Len() + 1; size > maxSourceBytes {
			return nil, false
		}
		rows = append(rows, row.String())
	}
	return rows, len(rows) > 0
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
