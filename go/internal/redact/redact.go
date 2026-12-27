// Package redact removes secrets from text before it is stored or exported.
//
// Two layers: well-known credential patterns (cloud keys, bearer tokens,
// provider API keys, private key blocks, HTTP credentials, key=value pairs
// whose key names a secret), and exact values of secrets the process itself
// knows (environment variables whose names mark them as secrets). Values
// shorter than 8 characters are not matched exactly, to avoid redacting
// common words.
package redact

import (
	"encoding/base64"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const Mask = "[REDACTED]"

var patterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bhf_[A-Za-z0-9]{20,}\b`),
	regexp.MustCompile(`\bsk-(ant-)?[A-Za-z0-9_-]{20,}\b`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}\b`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`),
	regexp.MustCompile(`(?i)\b(bearer|token)\s+[A-Za-z0-9._~+/=-]{16,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`),
	regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s:/@]+:[^\s@/]+@`),
}

const secretNames = `password|passwd|passphrase|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential`

// secretKey matches the names of fields that hold a secret. A name that ends
// in "authorization" or "cookie" is an HTTP header.
var secretKey = regexp.MustCompile(`(?i)` + secretNames + `|(?:authorization|cookies?)$`)

// Key reports whether a field of this name holds a secret, for callers that
// have the field's whole value and need no pattern to find its end.
func Key(name string) bool { return secretKey.MatchString(name) }

// Plain reports that the value of a field with a secret name is no secret: a
// count with a known name such as max_tokens=77, or a switch such as
// use_token=true. The values of recovery_tokens=123456 and password=false can
// be credentials.
func Plain(name, value string) bool {
	if value == "true" || value == "false" {
		return switchName.MatchString(name)
	}
	return countName.MatchString(name) && count.MatchString(value)
}

// These masks are for somebody who decides about a command. They say that more
// than a secret may be hidden: other text in the same place, or everything up to
// the end of the argument.
const (
	hiddenMore = Mask + " [more is hidden here]"
	hiddenRest = Mask + " and the rest of this argument"
)

// Shown is String for somebody who decides about a command: the mask says so
// where more than a secret may be hidden.
func Shown(text string) string { return masked(text, known(), shownMask) }

// Arguments masks the strings in a list that may be the arguments of a command,
// and passes everything else to other. The end of an argument is known, so a
// secret in it goes with every comma and space, to the end of the argument.
//
// That can hide program text, as in node -e "TOKEN='a'; deploy()". Which
// argument is a program depends on the command, and a wrong guess would show a
// secret, so there is no guess: the mask says that more than one word is hidden.
// Only a list that starts with a shell and -c is read as a command.
func Arguments(list []any, other func(any) any) {
	command := shellCommand(list)
	before := ""
	for i, item := range list {
		text, ok := item.(string)
		switch {
		case !ok:
			list[i] = other(item)
		case i == command:
			list[i] = Shown(text)
		case strings.HasPrefix(before, "-") && !strings.ContainsAny(before, "=: ") && optionValue(before, text):
			list[i] = hide(text)
		default:
			list[i] = argument(Shown(text), header.MatchString(before))
		}
		before = text
	}
}

// shellCommand returns the index of the command in sh -c command, or -1.
func shellCommand(list []any) int {
	if len(list) < 3 {
		return -1
	}
	program, _ := list[0].(string)
	option, _ := list[1].(string)
	if !shell.MatchString(program) || !shellOption.MatchString(option) {
		return -1
	}
	return 2
}

// operators separate or start commands in a shell.
const operators = "\n;|&<>()`"

// hide returns the mask for a value that goes to the end of its argument.
func hide(value string) string {
	if strings.ContainsAny(value, operators+" \t\r") {
		return hiddenRest
	}
	return Mask
}

// shownMask returns the mask for a part of a text. A header has a scheme and a
// credential. A value in quotes is one value, unless it has a quote inside or
// runs a command.
func shownMask(hidden string, header bool) string {
	open := opening.FindString(hidden)
	inner := strings.TrimSuffix(strings.TrimPrefix(hidden, open), open)
	switch {
	case open != "" && len(inner) == len(hidden)-2*len(open):
		if strings.HasSuffix(inner, `\`) || strings.ContainsAny(inner, "`"+open[len(open)-1:]) || strings.Contains(inner, "$(") {
			return hiddenMore
		}
	case strings.ContainsAny(hidden, operators), strings.ContainsAny(hidden, " \t\r") && !(header && schemeValue.MatchString(hidden)):
		return hiddenMore
	}
	return Mask
}

var schemeValue = regexp.MustCompile(`(?i)^(?:basic|bearer|token|apikey|negotiate|ntlm)[ \t]+[^\s"']+$`)

// argument masks what follows a secret name at the start of text, also behind
// other names and options that are written together with it, as in
// --header=X-Api-Key: a or --env=TOKEN=a.
func argument(text string, isHeader bool) string {
	for at := 0; ; {
		if option := attachedHeader.FindString(text[at:]); option != "" && !isHeader {
			at, isHeader = at+len(option), true
		}
		found := inline.FindStringSubmatchIndex(text[at:])
		if found == nil {
			return text
		}
		name, assigned := text[at+found[2]:at+found[3]], text[at+found[4]] == '='
		at += found[1]
		switch {
		case !Key(name) && assigned:
		case Key(name) && (isHeader || assigned) && text[at:] != "" && !Plain(name, text[at:]):
			return text[:at] + hide(text[at:])
		default:
			return text
		}
	}
}

// optionValue reports whether next, the argument after a command-line option,
// is a secret. A switch such as --use-token takes no value, so what follows
// stays readable: it can be the target of the command. The patterns above still
// apply to it, and "token" with 16 or more characters after it is one of them.
// An argument that can only be another option is not a value, but other text may
// start with a hyphen.
func optionValue(option, next string) bool {
	return Key(option) && !switchName.MatchString(option) && !otherOption.MatchString(next) && !Plain(option, next)
}

var (
	header         = regexp.MustCompile(`^(?:-H|--(?:[a-z]+-)*header)$`)
	attachedHeader = regexp.MustCompile(`^(?:-H=?|--(?:[a-z]+-)*header=) *`)
	countName      = regexp.MustCompile(`(?i)^-*(?:(?:llm|model|usage|limits|config|params)[_.])*(?:(?:max[_-]?new|max|min|total|input|output|prompt|completion|context|reasoning|thinking|cached?|used|num|chunk|budget)[_-]?)+tokens$`)
	inline         = regexp.MustCompile(`^(-{0,2}[A-Za-z0-9_.-]+)(=|:\s*)`)
	count          = regexp.MustCompile(`^[0-9]+$`)
	switchName     = regexp.MustCompile(`(?i)^-*(?:use|no|has|is|with|without|enable|disable|allow|require|show|hide|print|skip)[_-]`)
	shell          = regexp.MustCompile(`^(?:/[A-Za-z0-9._/-]*/)?(?:sh|bash|dash|zsh|ksh|ash|fish)$`)
	shellOption    = regexp.MustCompile(`^-[A-Za-z]*c[A-Za-z]*$`) // also -lc and -ce
	otherOption    = regexp.MustCompile(`^(?:-[A-Za-z]|--[a-z]+(?:-[a-z]+)*(?:=.*)?)$`)
)

// assignment finds a secret name and what separates it from its value:
// key=value, key: value, "key": "value", the same with escaped quotes, and
// --key value.
var (
	assignment = regexp.MustCompile(`(?i)(--?)?\b([a-z0-9_.-]*(?:` + secretNames + `)[a-z0-9_.-]*|[a-z0-9_.-]*(authorization|cookies?))(\\*["']?\s*[=:]\s*|\s+)`)
	literal    = regexp.MustCompile(`^\\*["']\s*:`)
	opening    = regexp.MustCompile(`^\\*["']`)
	// A header's value is a scheme and a credential, or one of these lists.
	list = regexp.MustCompile(`(?i)^(?:digest|hawk|oauth|aws4-[a-z0-9-]+)\s`)
)

// maskAssignments masks the values in key=value and key: value pairs whose key
// names a secret, and keeps the key so that logs stay readable. Values are
// found one by one, because a quoted value has no single end: \' ends a string
// in a shell and continues it in JSON or Python. The longer reading is masked,
// and names inside it are followed too, so neither reading shows a secret.
func maskAssignments(text string, mask func(hidden string, header bool) string) string {
	var out strings.Builder
	from, to, isHeader := 0, 0, false // the masked part that is not written yet
	fresh := border{at: 1}
	ends := valueEnds{word: fresh, gap: fresh, second: fresh, line: fresh, pairs: fresh, joins: map[int]int{}, quotes: map[string]bool{}, closes: map[string]*border{}}
	flush := func() {
		if to > from {
			out.WriteString(mask(text[from:to], isHeader))
		}
	}
	for _, at := range assignment.FindAllStringSubmatchIndex(text, -1) {
		name, separator, start := text[at[4]:at[5]], text[at[8]:at[9]], at[1]
		flag := strings.TrimSpace(separator) == ""
		if flag && (at[2] < 0 || !optionValue(name, text[start:ends.word.next(text, start, wordEnd)])) {
			continue // ordinary words, or an option without a value
		}
		assigned := strings.TrimSpace(separator) == "="
		ends.countQuotes(text, at[0])
		end := ends.value(text, start, name, at[6] >= 0, quoteBefore(text, at[0]), literal.MatchString(separator), assigned)
		if end <= to || end == start {
			continue
		}
		if start > to {
			flush()
			out.WriteString(text[to:start])
			from, isHeader = start, at[6] >= 0 && !assigned
		}
		to = end
	}
	flush()
	out.WriteString(text[to:])
	return out.String()
}

// quoteBefore returns the quote directly before a key, or 0.
func quoteBefore(text string, at int) byte {
	if at > 0 && (text[at-1] == '"' || text[at-1] == '\'') {
		return text[at-1]
	}
	return 0
}

// wordEnd finds the end of a value without quotes. A comma can be part of a
// password, so it ends one only when something new starts after it. A backslash
// before a space or an operator makes it part of the word, as in a shell.
func wordEnd(text string) int {
	for from := 0; ; from++ {
		i := strings.IndexAny(text[from:], " \t\n\f\r,;&\"'")
		if i < 0 {
			return -1
		}
		from += i
		switch {
		case text[from] == '"' || text[from] == '\'':
			return from
		case from > 0 && text[from-1] == '\\':
		case text[from] != ',' || afterComma.MatchString(text[from+1:]):
			return from
		}
	}
}

var afterComma = regexp.MustCompile(`^(?:\s|$|[\\"'{\[]|-{0,2}[A-Za-z0-9_.-]+[=:])`)

// maxDepth is how many backslashes a quote may have: quoted text inside quoted
// text has 1, 3, 7 and 15.
const maxDepth = 15

func lineEnd(text string) int { return strings.IndexByte(text, '\n') }

// pairsEnd finds the end of cookies without quotes: a=b; c=d. Browsers and
// servers accept almost any character in a cookie's name.
func pairsEnd(text string) int { return pairs.FindStringIndex(text)[1] }

var pairs = regexp.MustCompile(`^[^\s;]*(?:;\s*[^\s;=]+=[^\s;]*)*`)

func gapEnd(text string) int {
	return strings.IndexFunc(text, func(r rune) bool { return r != ' ' && r != '\t' })
}

// border remembers where a search ended. Values are looked at from left to
// right and may overlap, so without it crafted text is read again and again.
type border struct{ at, end int }

// next returns the first position from start that find finds.
func (b *border) next(text string, start int, find func(string) int) int {
	if start < b.at || start > b.end {
		b.at, b.end = start, len(text)
		if i := find(text[start:]); i >= 0 {
			b.end = start + i
		}
	}
	return b.end
}

type valueEnds struct {
	word, gap, second, line, pairs border

	closes  map[string]*border // where the next closing quote of each kind is
	joins   map[int]int        // where the word that goes on at a position ends
	words   []int32            // the same as a shell reads it, for text outside quotes
	quotes  map[string]bool    // which quotes are open, by their text: ", ', \" and so on
	counted int                // how much of the text quotes knows
}

// countQuotes notes which quotes are open at a position of the text.
func (e *valueEnds) countQuotes(text string, to int) {
	run := 0
	for ; e.counted < to; e.counted++ {
		switch c := text[e.counted]; c {
		case '\\':
			run++
			continue
		case '\n':
			clear(e.quotes)
		case '"', '\'':
			if run <= maxDepth {
				open := text[e.counted-run : e.counted+1]
				e.quotes[open] = !e.quotes[open]
			}
		}
		run = 0
	}
}

// shellWord returns the end of the word at start as a shell reads it, or start
// when a quote in it has no end. It is exact, but only outside quotes.
func (e *valueEnds) shellWord(text string, start int) int {
	if e.words == nil {
		e.words = make([]int32, len(text)+1)
	}
	var seen []int
	at, end := start, 0
	for end == 0 {
		if at < len(text) && e.words[at] != 0 {
			end = int(e.words[at])
			break
		}
		seen = append(seen, at)
		if at >= len(text) || strings.IndexByte(" \t\r\n;&|<>()", text[at]) >= 0 {
			end = min(at, len(text))
			break
		}
		switch text[at] {
		case '\\':
			at += 2
		case '\'':
			if i := strings.IndexByte(text[at+1:], '\''); i >= 0 {
				at += i + 2
			} else {
				end = -1
			}
		case '"':
			i := at + 1
			for i < len(text) && text[i] != '"' {
				if text[i] == '\\' {
					i++
				}
				i++
			}
			if at = i + 1; i >= len(text) {
				end = -1
			}
		default:
			at++
		}
	}
	for _, position := range seen {
		if position < len(text) {
			e.words[position] = int32(end)
		}
	}
	return max(end, start)
}

// quoted reports whether the position that countQuotes reached is in quotes.
func (e *valueEnds) quoted() bool {
	for _, open := range e.quotes {
		if open {
			return true
		}
	}
	return false
}

// wordFrom returns the end of a value whose first part ends at end. A shell puts
// parts together that have nothing between them: 'first'second"third". Text that
// is no command can be read in another way, so the longer reading counts.
func (e *valueEnds) wordFrom(text string, start, end int) int {
	end = e.joined(text, end)
	if !e.quoted() {
		end = max(end, e.shellWord(text, start))
	}
	return end
}

// joined returns the end of a word that has a part ending at end, whatever
// quotes the word itself is in.
func (e *valueEnds) joined(text string, end int) int {
	var parts []int
	for {
		if last, seen := e.joins[end]; seen {
			end = last
			break
		}
		parts = append(parts, end)
		next := e.partEnd(text, end)
		if next == end {
			break
		}
		end = next
	}
	for _, part := range parts {
		e.joins[part] = end
	}
	return end
}

// partEnd returns the end of the part of a word that starts at a position, or
// the position itself when the word ends there.
func (e *valueEnds) partEnd(text string, at int) int {
	rest := text[at:]
	if open := opening.FindString(rest); open != "" {
		// This quote opens a part, or it closes one that was opened before the
		// name, as in 'TOKEN=a'. Something that can follow a closing quote does.
		if e.quotes[open] && afterQuote.MatchString(rest[len(open):]) {
			return at
		}
		return e.quotedEnd(text, at+len(open), open)
	}
	if closing.MatchString(rest) {
		return at
	}
	if end := wordEnd(rest); end >= 0 {
		return at + end
	}
	return len(text)
}

// maskedBefore is a mask and what the first pass left behind it.
var maskedBefore = regexp.MustCompile(`^` + regexp.QuoteMeta(Mask) + `(?:$|[|<>()}\]])`)

var (
	afterQuote = regexp.MustCompile(`^(?:$|[\s,;:&|<>)}\]"'\\])`)
	closing    = regexp.MustCompile(`^(?:$|[|<>)]|[}\]]+(?:$|[\s,;&|"'\\]))`)
)

// value returns the end of the value at start, or start when there is nothing
// to mask. outer is the quote before the name. json says that the name is quoted
// itself, so a bracket after a number or true is not part of the value. assigned
// says that = follows the name, as in the command COOKIE=a deploy.
func (e *valueEnds) value(text string, start int, name string, header bool, outer byte, json, assigned bool) int {
	if open := opening.FindString(text[start:]); open != "" {
		end := e.quotedEnd(text, start+len(open), open)
		if !json {
			end = e.wordFrom(text, start, end)
		}
		if strings.Trim(text[start:end], `\"'`) == Mask {
			return start
		}
		return end
	}
	end := e.word.next(text, start, wordEnd)
	if end > start && end < len(text) && strings.IndexByte(`"'`, text[end]) >= 0 && !json {
		end = e.wordFrom(text, start, end)
	}
	value := text[start:end]
	plain := value
	if json && len(value) < 40 {
		plain = strings.TrimRight(value, "}]")
	}
	switch {
	case value == "" || maskedBefore.MatchString(value) || json && strings.HasPrefix(value, Mask) || Plain(name, plain):
		return start
	case !header:
		return end
	case value[0] == '{' || value[0] == '[':
		return start // a definition, such as a JSON schema, not a header
	}
	cookie := strings.HasSuffix(strings.TrimSuffix(strings.ToLower(name), "s"), "cookie")
	line := e.line.next(text, start, lineEnd)
	if cookie && assigned {
		line = max(end, e.pairs.next(text, start, pairsEnd))
	}
	if outer != 0 {
		// 'Authorization: ...'. The first word can have other quotes in it.
		if i := strings.IndexByte(text[min(end, line):line], outer); i >= 0 {
			return end + i
		}
	}
	if cookie || list.MatchString(text[start:line]) {
		return line
	}
	// A scheme and a credential.
	second := e.gap.next(text, end, gapEnd)
	if second == end {
		return end
	}
	if last := e.second.next(text, second, wordEnd); last > second {
		return last
	}
	return end
}

// quotedEnd returns the end of a quoted value that starts at start, with its
// closing quote. open may have backslashes, as in {\"password\":\"x\"} inside a
// string. The value goes to the first quote that is not escaped; without one, to
// the first quote at all; without that, to the end of the line.
func (e *valueEnds) quotedEnd(text string, start int, open string) int {
	quote, depth := open[len(open)-1], len(open)-1
	if depth > maxDepth {
		return len(text) // made to confuse: show nothing more
	}
	// The end is remembered for each kind of quote. A value starts after a
	// quote, so a search from there sees the same backslashes.
	find := func(kind string, matches func(run int) bool) int {
		found := e.closes[kind]
		if found == nil {
			found = &border{at: 1}
			e.closes[kind] = found
		}
		end := found.next(text, start, func(body string) int {
			run := 0
			for i := range len(body) {
				switch {
				case body[i] == '\\':
					run++
					continue
				case body[i] == quote && matches(run):
					return i
				}
				run = 0
			}
			return -1
		})
		if end == len(text) {
			return 0
		}
		return end + 1
	}
	if end := find(open, func(run int) bool { return run%(2*(depth+1)) == depth }); end > 0 {
		return end
	}
	if end := find("any"+open[depth:], func(int) bool { return true }); end > 0 {
		return end
	}
	return e.line.next(text, start, lineEnd)
}

// basic finds HTTP Basic credentials without a header name. Ordinary words
// follow "basic" too, so the value has to decode to name:password.
var basic = regexp.MustCompile(`(?i)\bbasic\s+[a-z0-9+/_-]{4,}={0,2}`)

func maskBasic(match string) string {
	value := match[strings.LastIndexAny(match, " \t\r\n")+1:]
	plain, err := base64.RawStdEncoding.DecodeString(strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimRight(value, "=")))
	if err != nil || !utf8.Valid(plain) || !strings.Contains(string(plain), ":") || strings.ContainsFunc(string(plain), unicode.IsControl) {
		return match
	}
	return strings.TrimSuffix(match, value) + Mask
}

var secretEnv = regexp.MustCompile(`(?i)(SECRET|PASSWORD|TOKEN|API_KEY|ACCESS_KEY|PRIVATE_KEY|CREDENTIAL)`)

var (
	knownOnce  sync.Once
	knownValue []string
)

func known() []string {
	knownOnce.Do(func() {
		seen := map[string]bool{}
		for _, item := range os.Environ() {
			name, value, ok := strings.Cut(item, "=")
			if !ok || len(value) < 8 || !secretEnv.MatchString(name) || seen[value] {
				continue
			}
			seen[value] = true
			knownValue = append(knownValue, value)
		}
		// Longest first so overlapping values redact completely.
		sort.Slice(knownValue, func(i, j int) bool { return len(knownValue[i]) > len(knownValue[j]) })
	})
	return knownValue
}

// String returns text with secrets replaced by Mask.
func String(text string) string {
	return With(text, known())
}

// With redacts patterns plus the given exact secret values.
func With(text string, secrets []string) string {
	return masked(text, secrets, func(string, bool) string { return Mask })
}

// masked redacts text. mask returns what stands for a part that is hidden.
func masked(text string, secrets []string, mask func(hidden string, header bool) string) string {
	for _, value := range secrets {
		if len(value) >= 8 {
			text = strings.ReplaceAll(text, value, Mask)
		}
	}
	for _, pattern := range patterns {
		text = pattern.ReplaceAllStringFunc(text, func(match string) string {
			if strings.Contains(match, "://") {
				scheme, hidden, _ := strings.Cut(match, "://")
				return scheme + "://" + mask(hidden, false) + "@"
			}
			if lower := strings.ToLower(match); strings.HasPrefix(lower, "bearer ") || strings.HasPrefix(lower, "token ") {
				prefix, _, _ := strings.Cut(match, " ")
				return prefix + " " + Mask
			}
			if strings.HasPrefix(match, "-----BEGIN ") && !strings.ContainsAny(match, "$;|&<>()`") {
				return Mask // its lines and spaces are no other text
			}
			return mask(match, false)
		})
	}
	return maskAssignments(basic.ReplaceAllStringFunc(text, maskBasic), mask)
}
