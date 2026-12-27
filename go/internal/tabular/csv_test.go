package tabular

import (
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestParseCSVInfersTypes(t *testing.T) {
	table, err := ParseCSV([]byte("\xef\xbb\xbfid,zip,price,paid,day,note,blank\n"+
		"1,00501,1.5,true,2026-01-02,\"a, \"\"b\"\"\nc\",\n"+
		"2,10001,2e3,FALSE,2026-01-03,,\n"), false, 1)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, column := range table.Columns {
		got = append(got, column.Name+":"+column.Type)
	}
	if want := "id:integer zip:text price:number paid:boolean day:date note:text blank:empty"; strings.Join(got, " ") != want {
		t.Fatalf("got %s\nwant %s", strings.Join(got, " "), want)
	}
	if table.Columns[5].Empty != 1 || table.Rows[0][5] != "a, \"b\"\nc" {
		t.Fatalf("%+v", table)
	}
	if len(table.Rows) != 1 || table.RowsRead != 2 || !table.Partial {
		t.Fatalf("row limit: %+v", table)
	}
}

func TestParseCSVNumbersAreOrdinaryNumbers(t *testing.T) {
	for value, want := range map[string]string{"NaN": "text", "Inf": "text", "0x10": "text", "1_000": "text", "-0.5": "number", "0": "integer", "-12": "integer", "99999999999999999999": "number", "e": "text"} {
		table, err := ParseCSV([]byte("v\n"+value+"\n"), false, 5)
		if err != nil || table.Columns[0].Type != want {
			t.Errorf("%s: %+v %v, want %s", value, table.Columns, err, want)
		}
	}
}

func TestParseCSVRefusesBadFilesWithoutQuotingThem(t *testing.T) {
	const secret = "hunter2"
	for name, test := range map[string]struct{ content, want string }{
		"empty":            {"", "empty"},
		"blank":            {" \n\n", "empty"},
		"duplicate header": {secret + ",b, " + secret + "\n1,2,3\n", "columns 1 and 3"},
		"unnamed column":   {"a,,c\n1,2,3\n", "column 2 has no name"},
		"uneven row":       {"a,b\n1,2\n" + secret + "\n", "line 3"},
		"broken quote":     {"a,b\n1," + secret + "\"x\n", "line 2"},
		"binary":           {"a,b\n\x00" + secret, "not UTF-8"},
		"latin-1":          {"a\ncaf\xe9 " + secret + "\n", "row 2"},
		"replaced bytes":   {"a\ncaf\uFFFD " + secret + "\n", "row 2"},
		"too wide":         {strings.Repeat("x,", MaxColumns) + "y\n", "more than 500"},
	} {
		_, err := ParseCSV([]byte(test.content), false, 5)
		if _, whole := CheckCSV([]byte(test.content)); whole == nil || err == nil || whole.Error() != err.Error() {
			t.Errorf("%s: the import check says %v and the preview says %v", name, whole, err)
		}
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error quotes the file: %v", name, err)
		}
	}
}

// Wherever a byte limit cuts the file, the preview shows every whole row and
// no part of the next one.
func TestParseCSVDropsOnlyTheCutRecord(t *testing.T) {
	records := []string{"id,note\n", "1,\"one, two\"\n", "2,\"line\nbreak\"\n", "3,\"say \"\"hi\"\"\n\"\n", "4,caf\u00e9\n"}
	content := strings.Join(records, "")
	full, err := ParseCSV([]byte(content), false, 10)
	if err != nil || len(full.Rows) != len(records)-1 || full.Partial {
		t.Fatalf("%+v %v", full, err)
	}
	for cut := 1; cut <= len(content); cut++ {
		whole, end := 0, 0
		for _, record := range records {
			if end += len(record); end <= cut {
				whole++
			}
		}
		table, err := ParseCSV([]byte(content[:cut]), true, 10)
		if whole == 0 {
			if err == nil {
				t.Errorf("cut at %d: a partial header was accepted", cut)
			}
			continue
		}
		if err != nil || !table.Partial || len(table.Rows) != whole-1 {
			t.Errorf("cut at %d: %d rows, want %d: %v", cut, len(table.Rows), whole-1, err)
			continue
		}
		for i, row := range table.Rows {
			if strings.Join(row, "|") != strings.Join(full.Rows[i], "|") {
				t.Errorf("cut at %d: row %d is %q", cut, i, row)
			}
		}
	}
	// A cut does not hide a mistake in a whole record, even the last one.
	for _, broken := range []string{"a,b\n1\n2,3\n4,", "a,b\n1,2\n3\n", "a,b\n1,\"x\"y\n", "a,b\n1,x\"y\n",
		// Nor one in the cut record that more bytes cannot repair.
		"a,b\n1,2\n3,bad\"quote", "a,b\n1,2\n3,4,5", "a,b\n1,2\n3,4,\"5", "a,b\n1,\"x\"y"} {
		if _, err := ParseCSV([]byte(broken), true, 10); err == nil {
			t.Errorf("%q was accepted", broken)
		}
	}
}

// The parser builds a whole row before its columns can be counted.
func TestCheckCSVRefusesVeryWideRowsWithoutBuildingThem(t *testing.T) {
	commas := strings.Repeat(",", 5<<20)
	for name, content := range map[string]string{"header": commas + "\n1\n", "later row": "id,name\n1,Ada\n" + commas + "\n"} {
		data := []byte(content)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := CheckCSV(data)
		runtime.ReadMemStats(&after)
		allocated := after.TotalAlloc - before.TotalAlloc
		if err == nil || !strings.Contains(err.Error(), "more than 500 columns") || allocated > 1<<20 {
			t.Errorf("%s: %v, %d bytes", name, err, allocated)
		}
	}
	if _, err := CheckCSV([]byte("id\n" + strings.Repeat("\"\n\",", 1000) + "\n")); err == nil || !strings.Contains(err.Error(), "row 2 has more than 500") {
		t.Errorf("a wide row with quoted line breaks: %v", err)
	}
	text := strings.Repeat(",", 1000) + strings.Repeat("a,\"\"b\n", 1000)
	if rows, err := CheckCSV([]byte("id,note\n1,\"" + text + "\"\n2,x\n")); rows != 2 || err != nil {
		t.Errorf("separators inside quotes: %d %v", rows, err)
	}
	header := strings.TrimSuffix(strings.Repeat("a,", MaxColumns), ",")
	for i := range MaxColumns {
		header = strings.Replace(header, "a", "c"+strconv.Itoa(i), 1)
	}
	if rows, err := CheckCSV([]byte(header + "\n" + strings.Repeat(",", MaxColumns-1) + "\n")); rows != 1 || err != nil {
		t.Errorf("the widest file allowed: %d %v", rows, err)
	}
}
