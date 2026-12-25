package agentteam

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ReportCheck supports only closed flat objects with scalar properties.
// Never resolve references or include data from the report in errors.
type ReportCheck struct {
	fields   map[string]string
	required []string
}

var errReportSchema = errors.New("invalid report schema")

func reportDecoder(raw []byte) *json.Decoder {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d
}

// Consume a bounded object without losing duplicate or case-sensitive keys.
func reportObject(d *json.Decoder, visit func(string) bool) bool {
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] || len(seen) >= 32 || !visit(name) {
			return false
		}
		seen[name] = true
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}')
}

func reportEOF(d *json.Decoder) bool {
	_, err := d.Token()
	return err == io.EOF
}

func NewReportCheck(raw []byte) (ReportCheck, error) {
	if len(raw) > 16384 || !utf8.Valid(raw) {
		return ReportCheck{}, errReportSchema
	}
	c := ReportCheck{fields: map[string]string{}}
	d := reportDecoder(raw)
	count := 0
	valid := reportObject(d, func(key string) bool {
		count++
		switch key {
		case "type":
			value, err := d.Token()
			return err == nil && value == "object"
		case "additionalProperties":
			value, err := d.Token()
			return err == nil && value == false
		case "properties":
			return reportObject(d, func(name string) bool {
				if !stepID.MatchString(name) {
					return false
				}
				return reportObject(d, func(k string) bool {
					kind, err := d.Token()
					if err != nil || k != "type" {
						return false
					}
					switch kind {
					case "integer", "number", "string", "boolean":
						c.fields[name] = kind.(string)
						return true
					}
					return false
				}) && c.fields[name] != ""
			})
		case "required":
			start, err := d.Token()
			if err != nil || start != json.Delim('[') {
				return false
			}
			seen := map[string]bool{}
			for d.More() {
				token, err := d.Token()
				name, ok := token.(string)
				if err != nil || !ok || seen[name] || len(seen) >= 32 {
					return false
				}
				seen[name] = true
				c.required = append(c.required, name)
			}
			end, err := d.Token()
			return err == nil && end == json.Delim(']') && len(seen) > 0
		}
		return false
	})
	if !valid || count != 4 || !reportEOF(d) {
		return ReportCheck{}, errReportSchema
	}
	for _, name := range c.required {
		if c.fields[name] == "" {
			return ReportCheck{}, errReportSchema
		}
	}
	return c, nil
}

// Pass checks one complete report with a 64 KiB admission limit.
func (c ReportCheck) Pass(raw []byte) bool {
	if len(c.required) == 0 || len(raw) > 65536 || !utf8.Valid(raw) {
		return false
	}
	d := reportDecoder(raw)
	present := map[string]bool{}
	valid := reportObject(d, func(name string) bool {
		value, err := d.Token()
		if err != nil {
			return false
		}
		present[name] = true
		kind := c.fields[name]
		switch v := value.(type) {
		case string:
			return kind == "string"
		case bool:
			return kind == "boolean"
		case json.Number:
			return kind == "number" || kind == "integer" && reportInteger(v.String())
		}
		return false
	})
	if !valid || !reportEOF(d) {
		return false
	}
	for _, name := range c.required {
		if !present[name] {
			return false
		}
	}
	return true
}

// Check the decimal representation exactly, without rounding large numbers
// or allocating a power of ten proportional to an untrusted exponent.
func reportInteger(number string) bool {
	mantissa, exponent, _ := strings.Cut(strings.ToLower(number), "e")
	whole, fraction, _ := strings.Cut(strings.TrimPrefix(mantissa, "-"), ".")
	digits := whole + fraction
	significant := strings.TrimRight(digits, "0")
	if significant == "" {
		return true
	}
	// JSON syntax has already been checked. Range overflow saturates beyond
	// the maximum possible decimal shift of a bounded report.
	shift, _ := strconv.ParseInt(exponent, 10, 32)
	return shift >= int64(len(significant)-len(whole))
}

// FinishReport bounds the decoded string independently of the JSON
// envelope. Escapes can make a valid report larger on the wire.
func FinishReport(raw []byte) (string, bool) {
	if len(raw) > 6*65536+128 || !utf8.Valid(raw) {
		return "", false
	}
	d := reportDecoder(raw)
	var report string
	ok := reportObject(d, func(k string) bool {
		if k != "report" {
			return false
		}
		v, err := d.Token()
		s, ok := v.(string)
		report = s
		return err == nil && ok
	})
	return report, ok && reportEOF(d) && len(report) > 0 && len(report) <= 65536
}
