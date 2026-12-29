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
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const Mask = "[REDACTED]"

// pattern is what a credential looks like, with the texts of which one is in
// every match. Looking for those first is many times faster than the pattern.
type pattern struct {
	*regexp.Regexp
	texts []string
}

// spaces are the characters that \s stands for in a pattern.
const spaces = " \t\n\f\r"

var patterns = []pattern{
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`), []string{"PRIVATE KEY-----"}},
	{regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`), []string{"AKIA", "ASIA"}},
	{regexp.MustCompile(`\bhf_[A-Za-z0-9]{20,}\b`), []string{"hf_"}},
	{regexp.MustCompile(`\bsk-(ant-)?[A-Za-z0-9_-]{20,}\b`), []string{"sk-"}},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}\b`), []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"}},
	{regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`), []string{"xox"}},
	{regexp.MustCompile(`(?i)\b(bearer|token)\s+[A-Za-z0-9._~+/=-]{16,}`), strings.Split(spaces, "")},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`), []string{"eyJ"}},
	{regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s:/@]+:[^\s@/]+@`), []string{"://"}},
}

// possible reports whether text may have a match.
func (p pattern) possible(text string) bool {
	return slices.ContainsFunc(p.texts, func(part string) bool { return strings.Contains(text, part) })
}

// nameParts has a part of every name that marks a secret, in small letters.
var nameParts = []string{"passw", "passphrase", "secret", "token", "api", "access", "private", "credential", "authorization", "cookie"}

// mayName reports whether text may have the name of a secret in it, and behind
// it what separates a name from a value.
func mayName(text string) bool {
	return strings.ContainsAny(text, "=:"+spaces) && hasNamePart(text)
}

// hasNamePart reports whether text may have the name of a secret in it. A
// pattern that ignores case also takes \u017f for s, which has no other small
// letter; it is rare enough to read the text in full.
func hasNamePart(text string) bool {
	if strings.Contains(text, "\u017f") {
		return true
	}
	small := strings.ToLower(text)
	return slices.ContainsFunc(nameParts, func(part string) bool { return strings.Contains(small, part) })
}

// namesEnd returns a position that no match of assignment goes past: the end of
// the last part of a name, with what can separate it from a value. The pattern is
// slow, and a long text often has its only name at the start.
func namesEnd(text string) int {
	if strings.ContainsFunc(text, func(r rune) bool { return r >= utf8.RuneSelf }) {
		return len(text) // small letters can have another length
	}
	small, last := strings.ToLower(text), -1
	for _, part := range nameParts {
		last = max(last, strings.LastIndex(small, part))
	}
	if last < 0 {
		return 0
	}
	rest := strings.TrimLeft(text[last:], letters+"_.-")
	rest = strings.TrimLeft(rest, `\"'`)
	rest = strings.TrimPrefix(strings.TrimLeft(rest, spaces), "+")
	if rest != "" && (rest[0] == '=' || rest[0] == ':') {
		rest = strings.TrimLeft(rest[1:], spaces)
	}
	return max(len(text)-len(rest), subscriptEnd(text))
}

// subscriptEnd returns the end of the last "]=" in a text, with what can stand
// between the two and behind them, or 0.
func subscriptEnd(text string) int {
	for at := strings.LastIndexAny(text, "]\x03"); at >= 0; at = strings.LastIndexAny(text[:at], "]\x03") {
		if rest := strings.TrimLeft(text[at+1:], spaces+`\"'+`); strings.HasPrefix(rest, "=") {
			return len(text) - len(strings.TrimLeft(rest[1:], spaces))
		}
	}
	return 0
}

const secretNames = `password|passwd|passphrase|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential`

// secretKey matches the names of fields that hold a secret. A name that ends
// in "authorization" or "cookie" is an HTTP header.
var secretKey = regexp.MustCompile(`(?i)` + secretNames + `|(?:authorization|cookies?)$`)

// Key reports whether a field of this name holds a secret, for callers that
// have the field's whole value and need no pattern to find its end.
func Key(name string) bool { return hasNamePart(name) && secretKey.MatchString(name) }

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

// argument masks what follows a secret name at the start of text, also behind
// other names and options that are written together with it, as in
// --header=X-Api-Key: a or --env=TOKEN=a.
func argument(text string, isHeader bool) string {
	for at := 0; ; {
		if !isHeader && mayAttachHeader(text[at:]) {
			if option := attachedHeader.FindString(text[at:]); option != "" {
				at, isHeader = at+len(option), true
			}
		}
		name, separator := inlineName(text[at:])
		if name == "" {
			return text
		}
		key, assigned := Key(name), strings.HasSuffix(separator, "=")
		at += len(name) + len(separator)
		switch {
		case !key && assigned:
		case key && (isHeader || assigned) && text[at:] != "" && !Plain(name, text[at:]):
			return text[:at] + hide(text[at:])
		default:
			return text
		}
	}
}

// mayAttachHeader reports whether attachedHeader may match, for an argument with
// very many options.
func mayAttachHeader(text string) bool {
	name, _, _ := strings.Cut(text, "=")
	return strings.HasPrefix(text, "-H") || strings.HasPrefix(name, "--") && strings.HasSuffix(name, "header")
}

// offset matches the part of a variable that is read: ${TOKEN:0:4}.
var offset = regexp.MustCompile(`^:(?:[0-9]+| +-?[0-9]+)(?::[ -]*[0-9]+)?\}`)

// substring reports whether a match of assignment is a variable of which a shell
// reads a part.
func substring(text string, at []int) bool {
	before := strings.TrimRight(text[:at[0]], "!#")
	return strings.HasSuffix(before, "${") && offset.MatchString(text[at[8]:])
}

// inlineName returns the name that text starts with, when =, += or a colon with
// any space follows it, and what follows: also NAME[0]=, with up to 64 characters
// in the brackets. An argument can have very many names, so this is no pattern.
func inlineName(text string) (name, separator string) {
	rest := strings.TrimLeft(text, letters+"_.-")
	name = text[:len(text)-len(rest)]
	switch {
	case name == "" || rest == "":
		return "", ""
	case rest[0] == ':':
		return name, rest[:len(rest)-len(strings.TrimLeft(rest[1:], spaces))]
	}
	sign := rest
	if sign[0] == '[' {
		end := strings.IndexByte(sign[:min(len(sign), 66)], ']')
		if end < 0 {
			return "", ""
		}
		sign = sign[end+1:]
	}
	if sign = strings.TrimPrefix(sign, "+"); !strings.HasPrefix(sign, "=") {
		return "", ""
	}
	return name, rest[:len(rest)-len(sign)+1]
}

// optionValue reports whether next, the argument after a command-line option,
// is a secret. A switch such as --use-token takes no value, so what follows
// stays readable: it can be the target of the command. The patterns above still
// apply to it, and "token" with 16 or more characters after it is one of them.
// An argument that can only be another option is not a value, but other text may
// start with a hyphen: --region and --region=eu are options, --region=a b is not.
func optionValue(option, next string) bool {
	return Key(option) && !switchName.MatchString(option) && !otherOption.MatchString(next) && !Plain(option, next)
}

var (
	header         = regexp.MustCompile(`^(?:-H|--(?:[a-z]+-)*header)$`)
	attachedHeader = regexp.MustCompile(`^(?:-H=?|--(?:[a-z]+-)*header=) *`)
	countName      = regexp.MustCompile(`(?i)^-*(?:(?:llm|model|usage|limits|config|params)[_.])*(?:(?:max[_-]?new|max|min|total|input|output|prompt|completion|context|reasoning|thinking|cached?|used|num|chunk|budget)[_-]?)+tokens$`)
	count          = regexp.MustCompile(`^[0-9]+$`)
	switchName     = regexp.MustCompile(`(?i)^-*(?:use|no|has|is|with|without|enable|disable|allow|require|show|hide|print|skip)[_-]`)
	shell          = regexp.MustCompile(`^(?:/[A-Za-z0-9._/-]*/)?(?:sh|bash|dash|zsh|ksh|ash|fish)$`)
	shellOption    = regexp.MustCompile(`^-[A-Za-z]*c[A-Za-z]*$`) // also -lc and -ce
	otherOption    = regexp.MustCompile("^(?:-[A-Za-z]|--[a-z]+(?:-[a-z]+)*(?:=[^\\s\\\\`(]*)?)$")
)

// subscripts matches what can stand between a name and =, as in TOKEN[0]=,
// TOKEN[a[0]+1]= and env["TOKEN"]["a b"]=. It ends before what can hold a name
// and a value of its own, such as TOKEN[$(x --api-key a)]=. Shown reads the text
// [REDACTED] as \x03, and TOKEN[REDACTED]= is a subscript too.
const subscripts = `(?:\[\s*(?:[^\[\]\s=:]|\[[^\[\]\s=:]*\])*\s*\]|\[(?:[^\[\]\x60(=:-]|\[[^\[\]\x60(=:-]*\])*\]|\]|\x03)*`

// assignment finds a secret name and what separates it from its value:
// key=value, key: value, "key": "value", the same with escaped quotes, and
// --key value, also with the name in quotes. A shell also has KEY+=value and
// KEY[0]=value, and other languages env["KEY"] = value.
var (
	assignment = regexp.MustCompile(`(?i)(--?)?\b([a-z0-9_.-]*(?:` + secretNames + `)[a-z0-9_.-]*|[a-z0-9_.-]*(authorization|cookies?))(\\*["']?(?:\s*:|` + subscripts + `\s*\+?=)\s*|\\*["']?\s+)`)
	literal    = regexp.MustCompile(`^\\*["']\s*:`)
	opening    = regexp.MustCompile(`^\\*["']`)
	// A header's value is a scheme and a credential, or one of these lists.
	list = regexp.MustCompile(`(?i)^(?:digest|hawk|oauth|aws4-[a-z0-9-]+)\s`)
)

// expansion finds the text that a shell uses in place of a variable, as in
// ${TOKEN-a b}, ${TOKEN[0]:=a} and ${TOKEN/x/a}.
var expansion = regexp.MustCompile(`(\$\{[!#]?(?i:\w*(?:` + secretNames + `|authorization|cookies?)\w*)(?:\[[^\]\n]*\])*(?::?[-=+?]|/+[^/}\n]*/))(?:\$\{[^}\n]*\}|[^}\n])+`)

// maskAssignments masks the values in key=value and key: value pairs whose key
// names a secret, and keeps the key so that logs stay readable. Values are
// found one by one, because a quoted value has no single end: \' ends a string
// in a shell and continues it in JSON or Python. The longer reading is masked,
// and names inside it are followed too, so neither reading shows a secret.
func maskAssignments(text string) string {
	if !mayName(text) {
		return text
	}
	var out strings.Builder
	from, to := 0, 0 // the masked part that is not written yet
	fresh := border{at: 1}
	ends := valueEnds{shell: &reading{text: text}, word: fresh, gap: fresh, second: fresh, line: fresh, pairs: fresh, joins: map[int]int{}, quotes: map[string]bool{}, closes: map[string]*border{}}
	flush := func() {
		if to > from {
			out.WriteString(Mask)
		}
	}
	for _, at := range assignment.FindAllStringSubmatchIndex(text[:namesEnd(text)], -1) {
		name, separator, start := text[at[4]:at[5]], text[at[8]:at[9]], at[1]
		flag := strings.Trim(separator, " \t\r\n\f\v\\\"'") == "" // also "--key" value
		if flag {
			next, _ := nextWord(text[start:], false)
			if at[2] < 0 || !optionValue(name, next) {
				continue // ordinary words, or an option without a value
			}
		}
		if substring(text, at) {
			continue
		}
		assigned := strings.TrimPrefix(strings.TrimSpace(separator[strings.LastIndexByte(separator, ']')+1:]), "+") == "="
		ends.countQuotes(text, at[0])
		end := ends.value(text, start, name, at[6] >= 0, quoteBefore(text, at[0]), literal.MatchString(separator), assigned)
		if end <= to || end == start {
			continue
		}
		if sign, alone := ownSign(at[2] >= 0, separator); !alone {
			start -= sign
		}
		if start > to {
			flush()
			out.WriteString(text[to:start])
			from = start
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
		case text[from] != ',' || startsNew(text[from+1:]):
			return from
		}
	}
}

// startsNew reports whether text, which follows a comma, is something new: a
// name and its value, or what cannot go on with a word. A value can have very
// many commas, so this is no pattern.
func startsNew(text string) bool {
	if text == "" || strings.IndexByte(spaces+"\\\"'{[", text[0]) >= 0 {
		return true
	}
	name, _ := inlineName(text)
	return name != ""
}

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

	shell *reading // which quotes are open, when a shell has one answer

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

// quoted reports whether the value at a position is in quotes. countQuotes has
// reached the name before it.
func (e *valueEnds) quoted(start int) bool {
	if e.shell.read(start) {
		return e.shell.inside != nil
	}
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
	if !e.quoted(start) {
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
	case json && (value[0] == '{' || value[0] == '['):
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
	for _, value := range secrets {
		if len(value) >= 8 {
			text = strings.ReplaceAll(text, value, Mask)
		}
	}
	return maskAssignments(expansion.ReplaceAllString(maskPatterns(text, false), "${1}"+Mask))
}

// maskPatterns masks what looks like a credential. In "token deploy-to-production"
// that is a guess, which a command that is shown says.
func maskPatterns(text string, shown bool) string {
	for _, pattern := range patterns {
		if !pattern.possible(text) {
			continue
		}
		text = pattern.ReplaceAllStringFunc(text, func(match string) string {
			if strings.Contains(match, "://") {
				scheme, _, _ := strings.Cut(match, "://")
				return scheme + "://" + Mask + "@"
			}
			name := match[:len(match)-len(strings.TrimLeft(match, letters))]
			token := strings.EqualFold(name, "token")
			if !token && !strings.EqualFold(name, "bearer") {
				return Mask
			}
			value := strings.TrimLeft(match[len(name):], spaces)
			switch before := match[:len(match)-len(value)]; {
			case otherOption.MatchString(value): // --with-token --git-protocol=https
				return match
			case shown && (token || value[0] == '-'):
				return before + hiddenMore
			default:
				return before + Mask
			}
		})
	}
	return basic.ReplaceAllStringFunc(text, maskBasic)
}
