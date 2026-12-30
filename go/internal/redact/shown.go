package redact

import (
	"regexp"
	"slices"
	"strings"
)

// These masks are for somebody who decides about a command. They say that more
// than a secret may be hidden: other text in the same place, or everything up to
// the end of the argument.
const (
	hiddenMore = Mask + " [more is hidden here]"
	hiddenRest = Mask + " and the rest of this argument"
)

// controls writes the characters that a pattern takes for a space and a shell for
// a part of the word as signs that can be seen. A terminal would also use a
// carriage return to write over the line. At the end of a line it changes nothing.
var controls = strings.NewReplacer("\r\n", "\r\n", "\r", "\u240d", "\f", "\u240c", "\v", "\u240b",
	"\x01", "\u2401", "\x02", "\u2402", "\x03", "\u2403",
	hiddenMore, "\x01", hiddenRest, "\x02", Mask, "\x03")

// masked writes the masks back that a text had already. While it is read, each is
// one character that nothing else can be, so a value can go on behind it as behind
// any other: a[REDACTED]b is one word.
var masked = strings.NewReplacer("\x01", hiddenMore, "\x02", hiddenRest, "\x03", Mask)

// Shown is String for somebody who decides about a command. It has two rules: it
// shows no part of a secret, and it says so where it may hide more than one.
//
// A secret is hidden alone only when the text up to its end can be read in one
// way. Everything else goes from the secret to the end of the text: a guess about
// escaped quotes or a command in the middle of a value would break a rule.
//
// It knows a secret by its name: in an option, a header, and each way in which a
// shell sets a variable to a text in the command. It cannot know that a program
// takes a secret without a name, as in "login me private", or what one command
// writes for another, as in "echo private | read TOKEN".
func Shown(text string) string {
	for _, value := range known() {
		text = strings.ReplaceAll(text, value, Mask)
	}
	text, cut := cutPatterns(controls.Replace(text))
	var out strings.Builder
	whole := &reading{text: text}
	// The part that is hidden and not written yet.
	from, to, more, line := 0, 0, false, false
	flush := func() {
		if to == from {
			return
		}
		if out.WriteString(Mask); more || strings.ContainsAny(text[from:to], "\x01\x02") {
			out.WriteString(strings.TrimPrefix(hiddenMore, Mask))
		}
	}
	sum := arithmetic.FindStringIndex(text)
	var at []int
	if mayName(text) {
		at = nextName(text, 0)
	}
	// Behind a value that hides the whole rest no name counts any more.
	for ; at != nil && !(line && to == len(text)); at = nextName(text, at[1]) {
		name, separator, start := text[at[4]:at[5]], text[at[8]:at[9]], at[1]
		separator = separator[strings.LastIndexAny(separator, "]\x03")+1:] // TOKEN[0]= is read as TOKEN=
		rest := text[start:]
		word := rest[:len(rest)-len(strings.TrimLeft(rest, letters))]
		if substring(text, at) {
			continue
		}
		sign, alone := ownSign(at[2] >= 0, separator)
		if sign == 0 && rest == "" || Plain(name, word) && ends.MatchString(rest[len(word):]) {
			continue
		}
		kind, dashed := strings.TrimSpace(separator), false
		if strings.Trim(kind, `\"'`) == "" {
			if kind != "" {
				continue // cutPatterns has seen --api-key" already: the quote closes a longer text
			}
			next := whole.nextWord(start, false)
			if at[2] < 0 || !optionValue(name, next) {
				continue // ordinary words, or an option without a value
			}
			// --http2, -F, and --private123 look alike. Hidden with a note is right for
			// an option and for a password.
			dashed = strings.HasPrefix(next, "-")
		}
		start -= sign
		v := value{
			name: at[0], start: start,
			cookie: at[6] >= 0 && cookieName.MatchString(name),
			field:  literal.MatchString(separator),
			// password: a b and password = a b have the rest of the line.
			line:   kind != "" && kind != separator || strings.HasSuffix(kind, ":"),
			header: strings.HasSuffix(kind, ":"),
			// TOKEN= deploy runs deploy.
			more: dashed || alone || strings.Contains(separator, "\n") || strings.HasSuffix(kind, "=") && separator != kind && strings.IndexByte("=+", separator[0]) >= 0 ||
				at[2] < 0 && strings.HasSuffix(kind, "=") && (strings.HasPrefix(rest, "=") || // a comparison: token[0]==0
					sum != nil && sum[0] < at[0] && !number.MatchString(rest)), // (( token=1,count++ ))
		}
		if alone && rest != "" {
			v.start = at[1]
		}
		// TOKEN=a;COOKIE=b; c=d is hidden up to the first space, and the second
		// name goes on after it.
		inside := to > from && start <= to
		if start < to && (line || !v.cookie && !v.line) {
			continue
		}
		end, hidesMore, ok := whole.end(v)
		if !ok {
			if !inside {
				flush()
				out.WriteString(text[to:start])
				from = start
			}
			text, cut, to = text[:from], true, from
			break
		}
		switch {
		case inside && end > start:
			to, more, line = max(to, end), true, true
		case end > start:
			flush()
			out.WriteString(text[to:start])
			from, to, more, line = start, end, hidesMore, v.cookie || v.line
		}
	}
	flush()
	out.WriteString(text[to:])
	shown := maskPatterns(masked.Replace(out.String()), true)
	if cut {
		shown += hiddenMore
	}
	return shown
}

// nextName finds the next secret name from a position on: 0 or the end of the
// one before. That ends with a space, = or :, so a word can start there. In a
// long text it is cheaper to stop early than to find all names first.
func nextName(text string, from int) []int {
	at := assignment.FindStringSubmatchIndex(text[from:])
	for i := range at {
		if at[i] >= 0 {
			at[i] += from
		}
	}
	return at
}

const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

var (
	ends       = regexp.MustCompile(`^(?:$|[\s"',;&|)}\]\\])`)
	cookieName = regexp.MustCompile(`(?i)cookies?$`)
	schemeOnly = regexp.MustCompile(`(?i)^(?:basic|bearer|token|apikey|negotiate|ntlm)[ \t]+[A-Za-z0-9._~+/=:-]+$`)
	// A program in quotes follows: sh -c "TOKEN=a deploy".
	programNext = regexp.MustCompile(`\s-[A-Za-z]*c\s*$`)
	withLogin   = regexp.MustCompile(`://[^\s:/@]+:[^\s@/]+@`)
	keyBlock    = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)
)

// continued is what a shell takes out of a command to put two lines together. A
// command in quotes has more backslashes, and three of them leave one for the
// next line break: bash -c "x --api\\\ and, behind an empty line, -key a".
const continued = `\\{3,}\r?\n(?:\\*\r?\n)*|\\+\r?\n`

var (
	// brokenName is a secret name that goes on in the next line: --api-key\ and
	// then the value.
	brokenName = regexp.MustCompile(`(?i)[a-z0-9_.-]*(?:` + secretNames + `|authorization|cookies?)[a-z0-9_.-]*(?:` + continued + `)`)
	lineBreak  = regexp.MustCompile(continued)
)

// brokenOption returns where the text behind the first secret name starts that a
// line break is in, or that is in quotes with one. It looks at the text as a
// shell puts it together.
func brokenOption(text string) int {
	breaks := lineBreaks(text)
	if breaks == nil {
		return len(text)
	}
	from := len(text)
	for _, at := range brokenName.FindAllStringIndex(text, -1) {
		if _, found := slices.BinarySearchFunc(breaks, at[1], func(b []int, end int) int { return b[1] - end }); !found {
			continue
		}
		name := text[at[0] : strings.IndexByte(text[at[0]:], '\\')+at[0]]
		behind := text[at[1]:]
		if at[0] > 0 && text[at[0]-1] == '"' {
			behind = strings.TrimPrefix(behind, `"`) // the quote that opens in front of the name
		}
		// A switch takes no value, but --use-token\ and then =a is an assignment.
		if !strings.HasPrefix(name, "-") || !switchName.MatchString(name) || behind != "" && strings.IndexByte(" \t\n;&|<>)", behind[0]) < 0 {
			from = at[1]
			break
		}
	}
	var out strings.Builder
	places := make([]int, len(breaks)) // where each break was in the joined text
	last := 0
	for i, at := range breaks {
		out.WriteString(text[last:at[0]])
		places[i], last = out.Len(), at[1]
	}
	out.WriteString(text[last:])
	joined := out.String()
	origin := func(at int) int {
		if i, _ := slices.BinarySearch(places, at+1); i > 0 {
			return breaks[i-1][1] + at - places[i-1]
		}
		return at
	}
	from = min(from, origin(hiddenOption(joined)), origin(unclearSubscript(joined)), origin(unclearExpansion(joined)), origin(setting(joined)))
	if !mayName(joined) {
		return from
	}
	whole := &reading{text: joined}
	for at := nextName(joined, 0); at != nil && origin(at[1]) < from; at = nextName(joined, at[1]) {
		separator := joined[at[8]:at[9]]
		// The break can also be in front of the sign: TOKEN[0]\ and then =a.
		end := max(at[5], at[8]+strings.LastIndexAny(separator, "=:")+1)
		first, _ := slices.BinarySearch(places, at[0]+1)
		if first == len(places) || places[first] >= end || at[1] == len(joined) {
			continue // no break in this name, or nothing behind it
		}
		kind := strings.Trim(separator, " \t\r\n\\\"'")
		if kind != "" || at[2] >= 0 && optionValue(joined[at[4]:at[5]], whole.nextWord(at[1], false)) {
			return origin(at[1])
		}
	}
	return from
}

// lineBreaks returns the line breaks that can put two lines together. Behind an
// even number of backslashes a line ends, unless something takes a part of them
// out first, as double quotes and backticks do.
func lineBreaks(text string) (breaks [][]int) {
	whole := &reading{text: text}
	// A break is behind the last of an even number of backticks, unless one of
	// them is in quotes. Behind any other backslash nested says yes.
	ticks, quotes, last := 0, false, 0
	for _, at := range lineBreak.FindAllStringIndex(text, -1) {
		before := text[last:at[0]]
		ticks += strings.Count(before, "`")
		quotes = quotes || strings.ContainsAny(before, `"'`)
		last = at[0]
		slashes := at[1] - at[0] - len(strings.TrimLeft(text[at[0]:at[1]], `\`))
		if nested := whole.nested(at[0], at[1]); nested || ticks%2 == 1 || ticks > 0 && quotes || slashes%2 == 1 {
			breaks = append(breaks, at)
		}
	}
	return breaks
}

// nested reports whether a line break can be in a text that loses backslashes
// before a shell reads it. A break that is in none is read, and is clear.
func (r *reading) nested(at, end int) bool {
	if !r.read(at) {
		return true
	}
	if r.inside == nil {
		r.next = end
		return false
	}
	if r.text[r.open] == '"' || r.open > 0 && r.text[r.open-1] == '$' {
		return true
	}
	at, _ = slices.BinarySearch(r.inside.from, at)
	end, _ = slices.BinarySearch(r.inside.from, end)
	return r.inside.nested(at, end)
}

// cutPatterns ends the text before a login or a private key that has something
// in it that a shell would act on, and behind a name that is broken in two.
func cutPatterns(text string) (string, bool) {
	from := len(text)
	var logins, keys [][]int
	if strings.Contains(text, "://") {
		logins = withLogin.FindAllStringIndex(text, -1)
	}
	if strings.Contains(text, "PRIVATE KEY-----") {
		keys = keyBlock.FindAllStringIndex(text, -1)
	}
	for _, at := range logins {
		if strings.ContainsAny(text[at[0]:at[1]], "'\"\\`$;|&<>(){}") {
			from = min(from, at[0]+len("://"))
			break
		}
	}
	for _, at := range keys {
		if strings.ContainsAny(text[at[0]:at[1]], "'\"`$;|&<>(){}") {
			from = min(from, at[0])
			break
		}
	}
	from = min(from, hiddenOption(text), brokenOption(text), unclearSubscript(text), unclearExpansion(text), setting(text))
	return text[:from], from < len(text)
}

var (
	// subscripted matches a secret name with a subscript.
	subscripted = regexp.MustCompile(`(?i)(?:` + secretNames + `|authorization|cookies?)[a-z0-9_.-]*\\*["']?[\]\x03]*\[`)
	// clearSubscripts matches the ones that can be read in one way: [0], [$i], ["a"].
	clearSubscripts = regexp.MustCompile(`^(?:\[\s*(?:` + index + `|"` + index + `"|'` + index + `')\s*\]|\]|\x03)*`)
)

const index = `[\w$@*.,/+{}-]*`

// unclearSubscript returns where the first subscript of a secret name starts that
// a command or a bracket can be in, as in TOKEN[$(x --api-key a)]=b. Without a
// "]=" behind it nothing is assigned.
func unclearSubscript(text string) int {
	end := subscriptEnd(text)
	for from := 0; from < end; {
		at := subscripted.FindStringIndex(text[from:end])
		if at == nil {
			break
		}
		from += at[1] - 1
		from += len(clearSubscripts.FindString(text[from:]))
		if from < end && text[from] == '[' {
			read := readSubscript.FindString(text[from:])
			if read == "" {
				return from
			}
			from += len(read)
		}
	}
	return len(text)
}

var (
	// arithmetic matches the start of what a shell calculates. A value in it can
	// change another variable.
	arithmetic = regexp.MustCompile(`\[\[|\((?:\\\r?\n)*\(|\blet\s|\s-[A-Za-z]*i[A-Za-z]*\s|[\w$]\[|\$\{\w+:`)
	// number matches a value that changes nothing.
	number = regexp.MustCompile(`^(?:|[\w\x03]+["']*|"[\w \x03]*"|'[\w \x03]*')(?:$|[\s)\]};&|])`)
	// expanded matches the start of ${TOKEN}, up to the end of a secret name.
	expanded = regexp.MustCompile(`\$\{[!#]?(?i:\w*(?:` + secretNames + `|authorization|cookies?)\w*)`)
	// readSubscript matches a subscript that is only read: [$((i+1))]}.
	readSubscript = regexp.MustCompile("^\\[(?:[^\\[\\]{}()\"'\\\\`]|\\$?\\(\\([^\\[\\]{}()\"'\\\\`]*\\)\\))*\\]\\}")
	// removal matches what puts nothing in place of the text it finds.
	removal = regexp.MustCompile("^/[^/}\"'\\\\`$(){]*/?\\}|^//[^/}\"'\\\\`$(){]*/?\\}")
	// operated matches the end of a subscript with an operator behind it.
	operated = regexp.MustCompile(`\][-=+?/:]`)
)

// unclearExpansion returns where the text starts that a shell uses in place of
// the first secret variable, as in ${TOKEN-a}, ${TOKEN[0]:=a} and ${TOKEN/x/a}.
// ${TOKENS[@]// /} only takes something out.
func unclearExpansion(text string) int {
	for _, at := range expanded.FindAllStringIndex(text, -1) {
		subscript := clearSubscripts.FindString(text[at[1]:])
		start := at[1] + len(subscript)
		switch rest := text[start:]; {
		case rest == "":
		case removal.MatchString(rest), offset.MatchString(rest):
		case strings.IndexByte("-=+?:/", rest[0]) >= 0,
			rest[0] == '[' && readSubscript.FindString(rest) == "" && operated.MatchString(rest):
			return start
		}
	}
	return len(text)
}

const (
	// commandStart is where a command can start, with words such as "gh secret". In
	// the middle of a quoted text "set TOKEN before" is a sentence.
	commandStart = `(?:^|[;&|(){}\n` + "`" + `]|\s-[a-z]*c\s+\\*["'])\s*((?:(?:[\w./:=@<>!$*?~^%+\[\]-]|"[^"\n]*"|'[^'\n]*')+[ \t]+)*?)["'\\]*`
	// readStart is where read can start. "Please read the token" is a sentence.
	readStart = `(?:^|[;&|(){}\n!` + "`" + `]|\s-[a-z]*c\s+\\*["']|\beval\s+\\*["']?|\b(?:if|elif|while|until|then|do|else|time|command|builtin|env|exec|coproc)\s(?:\s*-\S+\s)*)\s*["'\\]*`
	// inBrackets is what stands in $( ), with two more levels.
	inBrackets = `\((?:[^()]|\((?:[^()]|\([^()]*\))*\))*\)`
	// shellWord is a word of a command, also one with an open quote.
	// \\; can be a part of it, because in bash -c "..." it stands for \;.
	shellWord = `(?:"(?:\\[\s\S]|\$` + inBrackets + `|[^"\\])*"|'[^']*'|\\"(?:\\*\$` + inBrackets + `|\\[^"]|[^"\\])*\\"|\\*\$` + inBrackets + `|\\*\$\{[^}]*\}|\\*` + "`[^`]*`" + `|\\+[^\n\\]|[^\s;&|<>()"'\\]|["'])+`
)

var (
	setters = regexp.MustCompile(`(?i)` + commandStart + quoted("set", "setx", "setenv") + `()[\s<>&]`)
	gits    = regexp.MustCompile(`(?i)\b` + quoted("git") + `()[\s<>&]`)
	// gitArgument matches an option of git with a word behind it.
	gitArgument = regexp.MustCompile(`^(?:-[cC]|--(?:git-dir|work-tree|namespace|super-prefix|config-env|attr-source))$`)
	printers    = regexp.MustCompile(`(?i)\b` + quoted("printf") + `()[\s<>&]`)
	readers     = regexp.MustCompile(`(?i)(?:(` + readStart + `)|\s["'\\]*)` + quoted("read", "mapfile", "readarray") + `()[\s<>&]`)
	// loops matches for TOKEN in, and loopBody what stands behind a b.
	loops    = regexp.MustCompile(`(?i)\b(?:for|select)\s+["'\\]*(\w+)` + subscripts + `["'\\]*\s+(?:#[^\n]*\n\s*)*in\s`)
	loopBody = regexp.MustCompile(`\bdo\b|\{`)
	// commandPart matches a space, the word <(true), a redirection, or else a word.
	commandPart = regexp.MustCompile(`^(?:[ \t\r]+|\\\n|([<>]` + inBrackets + `)|\d*(?:&>>?|<<<|<<-?|<>|>\||[<>]{1,2}&?)[ \t]*(?:` + shellWord + `)?|(` + shellWord + `))`)
	inputs      = regexp.MustCompile(`<\\*<`)
	settingName = regexp.MustCompile(`^[\w./:][\w./:-]*$`)
	quotes      = strings.NewReplacer(`$'`, "", `$"`, "", `"`, "", `'`, "")
)

// noQuotes takes the quotes from a name: API"_"KEY.
func noQuotes(text string) string { return quotes.Replace(strings.ReplaceAll(text, `\`, "")) }

// plainWord has the characters that mean nothing else to a shell.
const plainWord = letters + "_./:=@%+,-"

// commandWords calls each with the words of the command that starts text, until
// it returns false. It returns how much it read.
func commandWords(text string, each func(name string, start, end int) bool) int {
	at := 0
	for {
		// A plain word and a space need no pattern, which is slow.
		rest := strings.TrimLeft(text[at:], " \t")
		at = len(text) - len(rest)
		if end := len(rest) - len(strings.TrimLeft(rest, plainWord)); end > 0 && (end == len(rest) || strings.IndexByte(" \t\n;", rest[end]) >= 0) {
			if !each(rest[:end], at, at+end) {
				return at
			}
			at += end
			continue
		}
		part := commandPart.FindStringSubmatchIndex(text[at:])
		if part == nil {
			return at
		}
		if part[2] >= 0 || part[4] >= 0 {
			name := noQuotes(text[at : at+part[1]])
			if !strings.HasPrefix(name, "-") { // the bracket of -d"[" is its value
				name, _, _ = strings.Cut(name, "[") // TOKEN[0]
			}
			if !each(name, at, at+part[1]) {
				return at
			}
		}
		at += part[1]
	}
}

// quoted returns a pattern for commands that can have quotes in their names: re"ad".
func quoted(names ...string) string {
	for i, name := range names {
		names[i] = strings.Join(strings.Split(name, ""), `["'\\]*`)
	}
	return `(?:` + strings.Join(names, "|") + `)["'\\]*`
}

// readName returns the variable that a word behind read names, and whether the
// next word belongs to an option: -aTOKEN names one, -p "Token" is a prompt.
func readName(word string) (name string, argument bool) {
	if !strings.HasPrefix(word, "-") {
		name, _, _ = strings.Cut(word, "?") // zsh: read "TOKEN?Your token: "
		return name, false
	}
	if at := strings.IndexAny(word, "adipC"); at >= 0 {
		if word[at] == 'a' {
			name, _, _ = strings.Cut(word[at+1:], "[") // -a'TOKEN[0]'
			return name, false
		}
		return "", at == len(word)-1
	}
	return "", false
}

// tooDeep reports whether commandWords stopped in $( ) with more levels than
// inBrackets has. The words behind it are unknown.
func tooDeep(text string, at int) bool {
	return at > 0 && at < len(text) && text[at] == '(' && text[at-1] == '$'
}

// secret reports whether the text behind a name is one: not the 77 of max_tokens.
func secret(name, rest string) bool {
	word := rest[:len(rest)-len(strings.TrimLeft(rest, letters))]
	return Key(name) && !(Plain(name, word) && ends.MatchString(rest[len(word):]))
}

// setting returns where the text starts that a command sets the first secret
// variable to without =: printf -v TOKEN %s a, set -x TOKEN a, git config x.token a,
// for TOKEN in a b; do, and read TOKEN, which gets the text behind <<.
func setting(text string) int {
	bare, from := noQuotes(text), len(text)
	small := strings.ToLower(bare)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(word string) bool { return strings.Contains(small, word) })
	}
	if !mayName(bare) { // the patterns are slow
		return from
	}
	left := len(text) + 1000 // commands do not overlap, unless a text is made for it
	// value looks for a name in the command at start, and for a word behind it. A
	// git command needs the word config first, and printf the option -v.
	value := func(start int, first string) {
		behind, argument, printf, git := -1, false, first == "-v", first == "config"
		read := commandWords(text[start:], func(name string, at, end int) bool {
			switch {
			case behind >= 0:
				from = min(from, start+behind)
				return false
			case argument || first != "" && name == first:
				if !argument {
					first = ""
				}
				argument = false
				return true
			case first == "config":
				argument = gitArgument.MatchString(name)
				return strings.HasPrefix(name, "-")
			case first == "-v":
				option := false
				if name, option = strings.CutPrefix(name, "-v"); !option {
					return false
				}
				name, _, _ = strings.Cut(name, "[") // -v'TOKEN[0]'
				first = ""
			}
			next := start + end
			next += len(text[next:]) - len(strings.TrimLeft(text[next:], spaces))
			names := []string{name}
			if git { // the middle of "service.my [team].password" can be any text
				key := noQuotes(text[start+at : start+end])
				names = append(names, key[strings.LastIndexByte(key, '.')+1:])
			}
			for _, name := range names {
				if settingName.MatchString(name) && secret(name, text[next:]) {
					behind = next - start
				}
			}
			return behind >= 0 || !printf // the other words of printf are its text
		})
		left -= read
		if left < 0 { // too long to read: everything may be a secret
			from = min(from, start)
		} else if tooDeep(text[start:], read) {
			from = min(from, start+read-1)
		}
	}
	if has("config") {
		for _, at := range gits.FindAllStringSubmatchIndex(text, -1) {
			if at[2] < from {
				value(at[2], "config")
			}
		}
	}
	if has("set") {
		for _, at := range setters.FindAllStringSubmatchIndex(text, -1) {
			// echo set TOKEN before a: a sentence without quotes.
			if says := strings.Fields(strings.ToLower(text[at[2]:at[3]])); at[4] < from && !slices.Contains(says, "echo") && !slices.Contains(says, "printf") {
				value(at[4], "")
			}
		}
	}
	if has("printf") {
		for _, at := range printers.FindAllStringSubmatchIndex(text, -1) {
			if at[2] < from {
				value(at[2], "-v")
			}
		}
	}
	if has("for", "select") {
		for _, at := range loops.FindAllStringSubmatchIndex(text, -1) {
			if secret(text[at[2]:at[3]], strings.TrimLeft(text[at[1]:], spaces)) {
				if loopBody.MatchString(text[at[1]:]) {
					from = min(from, at[1])
				}
				break
			}
		}
	}
	if input := inputs.FindStringIndex(text); input != nil && input[1] <= from && has("read", "mapfile") {
		left = len(text) + 1000
		read, mark, line := 0, -1, 0
		for _, at := range readers.FindAllStringSubmatchIndex(text, -1) {
			before := text[read:at[0]]
			mark, line = max(mark, read+strings.LastIndexAny(before, "=<>")), max(line, read+strings.LastIndexByte(before, '\n'))
			read = at[0]
			// Behind IFS= or <<<a read is a command too, and in "please read the token" it is none.
			if behind := strings.TrimRight(before, spaces); at[2] < 0 && mark < line && !strings.HasSuffix(behind, `"`) && !strings.HasSuffix(behind, "'") {
				continue
			}
			found, argument := false, false
			words := commandWords(text[at[4]:], func(name string, _, _ int) bool {
				if argument {
					argument = false
					return true
				}
				name, argument = readName(name)
				found = settingName.MatchString(name) && Key(name)
				return !found
			})
			left -= words
			if found || left < 0 || tooDeep(text[at[4]:], words) {
				return input[1]
			}
		}
	}
	return from
}

// optionWord is a word that can be the name of an option, and what follows it. A
// comma belongs to the name only without a space: in "--api-key" ,a it is a part
// of the value.
var optionWord = regexp.MustCompile("(?i)(?:^|[\\s;&|()<>,=\\[{`])([\"'\\\\$a-z0-9_.-]*-[\"'\\\\$a-z0-9_.-]*)(,\\s*|\\s+|&?[<>])")

// redirection is what a shell takes out of a command, with the word behind it.
var redirection = regexp.MustCompile(`^(?:[0-9]*[<>]|&>|\{[A-Za-z_][A-Za-z0-9_]*\}[<>])`)

// hiddenOption returns where the text behind the first secret option starts whose
// value is not simply the next word: its name has quotes, as in "--api-key" x, or
// a redirection stands between them, as in --api-key 2> /dev/null x.
func hiddenOption(text string) int {
	if !strings.ContainsAny(text, `"'\<>`) { // neither a quote nor a redirection
		return len(text)
	}
	whole := &reading{text: text}
	for from := 0; ; {
		at := optionWord.FindStringSubmatchIndex(text[from:])
		if at == nil {
			return len(text)
		}
		word, between := text[from+at[2]:from+at[3]], text[from+at[4]:from+at[5]]
		start := from + at[1]
		name := strings.NewReplacer(`"`, "", "'", "", `\`, "", "$", "").Replace(word)
		rest := text[start:]
		redirected := strings.ContainsAny(between, "<>") || redirection.MatchString(rest)
		// A quote only in front opens a longer text, and one only behind closes it.
		front, back := strings.TrimLeft(word, `$\"'`), strings.TrimRight(word, `\"'`)
		quoted := strings.ContainsAny(strings.TrimRight(front, `\"'`), `\"'`) ||
			strings.ContainsAny(word[len(back):], `"'`) && (front != word || len(word)-len(back) > 1)
		if strings.HasPrefix(name, "-") && Key(name) && !switchName.MatchString(name) && rest != "" &&
			(redirected || quoted && optionValue(name, whole.nextWord(start, between[0] == ','))) {
			return start
		}
		// What follows this word can be in front of the next one.
		from += max(at[3], 1)
	}
}

// value is a place where a secret starts.
type value struct {
	name, start int
	cookie      bool
	field       bool // its name is in quotes, as in JSON
	line        bool // it can have spaces
	header      bool // Basic abc is one credential; in COOKIE=Basic abc, abc is a command
	more        bool // something else may be hidden with it
}

// reading is a text that is read as a shell reads it, from left to right. What
// is in quotes is a text of its own, with the quotes in it.
type reading struct {
	text    string
	from    []int // where each byte is in the text around it; nil outside quotes
	next    int   // up to where it has been read
	open    int   // where the quote that is open starts, or -1 behind the last one
	inside  *reading
	close   int
	program bool // the text is a command, not an argument
	depth   int
	comment int // where the last comment ends
	unclear bool
}

// maxNesting is how many quotes inside quotes are followed.
const maxNesting = 3

// end returns where a value ends and whether it may have more in it than a
// secret. It is not ok when there is more than one way to read the text.
func (r *reading) end(v value) (end int, more, ok bool) {
	if !r.read(v.start) {
		return 0, false, false
	}
	if r.inside == nil {
		return r.valueEnd(v)
	}
	in, inner := r.inside, v
	inner.name, _ = slices.BinarySearch(in.from, v.name)
	inner.start, _ = slices.BinarySearch(in.from, v.start)
	if inner.name == 0 && v.name > r.open && !in.program {
		// "TOKEN=a b" is one argument.
		end, more = len(in.text), v.more || !plainText(in.text[inner.start:], v.header)
	} else if end, more, ok = in.end(inner); !ok {
		return 0, false, false
	}
	if end == len(in.text) {
		more = more && end > inner.start
	}
	end, ok = r.outside(end)
	return end, more, ok
}

// outside returns where a word that ends in the open quote ends in the text
// around it. It is not ok when the word goes on behind the quote: "TOKEN=a"b.
func (r *reading) outside(end int) (int, bool) {
	if !strings.ContainsAny(r.inside.text[end:], " \t\n;&|<>()") && !r.stops() {
		return 0, false
	}
	if end == len(r.inside.text) {
		return r.close, true
	}
	return r.inside.from[end], true
}

// nextWord is nextWord at a position, with the quotes that the command there
// gets. A word that goes on behind the quote around it comes back as a quote.
func (r *reading) nextWord(at int, list bool) string {
	word, _ := r.wordAt(at, list)
	return word
}

func (r *reading) wordAt(at int, list bool) (word string, end int) {
	if !r.read(at) || r.inside == nil {
		word, length := nextWord(r.text[at:], list)
		return word, at + length
	}
	inner, _ := slices.BinarySearch(r.inside.from, at)
	word, end = r.inside.wordAt(inner, list)
	end, ok := r.outside(end)
	if !ok {
		return `"`, at
	}
	return word, end
}

// read goes on to a position and reports whether the text up to there is clear.
func (r *reading) read(to int) bool {
	for !r.unclear && r.next < to {
		if r.inside != nil {
			if to <= r.close {
				return true
			}
			r.next, r.inside = r.close+1, nil
			continue
		}
		at := r.next
		r.next++
		switch c := r.text[at]; c {
		case '\\':
			r.unclear = true
		case '<':
			r.unclear = strings.HasPrefix(r.text[at+1:], "<")
		case '#':
			if at >= r.comment && (at == 0 || strings.IndexByte(" \t\n;&|(", r.text[at-1]) >= 0) {
				line, _, _ := strings.Cut(r.text[at:], "\n")
				r.comment = at + len(line)
				r.unclear = strings.ContainsAny(line, "'\"") // it can have only one
			}
		case '"', '\'':
			close, _, ok := quotedPart(r.text, at)
			if !ok || r.depth == maxNesting {
				r.unclear = true
			} else if to > close {
				r.next = close + 1
			} else {
				r.open, r.close = at, close
				r.inside = r.quoted(at, close)
			}
		}
	}
	return !r.unclear
}

// quoted returns the text between two quotes as the command there gets it.
func (r *reading) quoted(open, close int) *reading {
	in := &reading{depth: r.depth + 1, program: programNext.MatchString(r.text[max(0, open-20):open])}
	var text strings.Builder
	for at := open + 1; at < close; at++ {
		position := at
		if r.text[open] == '"' && r.text[at] == '\\' && strings.IndexByte("\"\\$`", r.text[at+1]) >= 0 {
			at++
		}
		in.from = append(in.from, position)
		text.WriteByte(r.text[at])
	}
	in.text = text.String()
	return in
}

// quotedPart returns where the quote that opens at a position closes, and
// whether a command runs in it. It is not ok when that is unclear: 'a\' ends in a
// shell and goes on in other languages.
func quotedPart(text string, open int) (close int, runs, ok bool) {
	for at := open + 1; at < len(text); at++ {
		switch {
		case text[at] == text[open]:
			return at, runs, text[open] == '"' || text[at-1] != '\\'
		case text[open] == '\'':
		case text[at] == '\\':
			at++
		case text[at] == '`', strings.HasPrefix(text[at:], "$("):
			return 0, true, false // it can have quotes of its own
		}
	}
	return 0, false, false
}

var (
	// wordStops matches what ends a word behind its closing quote.
	wordStops = regexp.MustCompile(`^(?:[;&|<>)\s]|$)`)
	// joined matches what starts like a redirection and is a part of the word:
	// "a"<(true)b, and "a"<1-9>b in zsh. A line can be continued in it, and in
	// backticks a backslash more stands in front of the line break.
	joined = regexp.MustCompile(`^(?:[<>][\\(]|<[0-9\\\r\n]*-[0-9\\\r\n]*>)`)
	// partStops matches what can also end it in a list: ["TOKEN=a", "deploy"].
	partStops = regexp.MustCompile(`^[,}\]]+(?:$|\s)`)
	// partStarts matches the text in front of a part of a list.
	partStarts = regexp.MustCompile(`[\[({,:]\s*$`)
)

// stops reports whether the word ends with the open quote. Commas and brackets
// behind it belong to the word in a shell: bash -c 'x --api-key a', gives the
// option a comma. They stay readable only in what looks like a list.
func (r *reading) stops() bool {
	behind := r.text[r.close+1:]
	return wordStops.MatchString(behind) && !joined.MatchString(behind) || partStops.MatchString(behind) &&
		partStarts.MatchString(r.text[max(0, r.open-20):r.open]) && strings.ContainsAny(r.text[:r.open], "[{(")
}

// valueEnd returns the end of a value outside quotes.
func (r *reading) valueEnd(v value) (end int, more, ok bool) {
	text, at := r.text, v.start
	if at == len(text) || strings.IndexByte("|<>{[(", text[at]) >= 0 {
		return at, false, at == len(text)
	}
	quote := text[at] == '"' || text[at] == '\''
	if v.cookie && !v.field || v.line && !v.field && !quote {
		line, after, _ := strings.Cut(text[at:], "\n")
		line = strings.TrimSuffix(line, "\r")
		// A value can go on in the next line when that starts with a space.
		// It can also do so in quotes or in a command.
		ok = !strings.ContainsAny(line, "'\"\\`(") && !strings.Contains(line, "${") && !strings.HasPrefix(after, " ") && !strings.HasPrefix(after, "\t")
		return at + len(line), v.more || !plainText(line, v.header), ok
	}
	return word(text, at, v.field, v.more)
}

// nextField finds a comma that can end a value, as in token=a,amount=500.
var nextField = regexp.MustCompile(`,-{0,2}[A-Za-z0-9_.-]*[=:]`)

// plainText reports that a text can only be a secret: one word, or the scheme
// and the credential of a header.
func plainText(text string, header bool) bool {
	return header && schemeOnly.MatchString(text) || !strings.ContainsAny(text, operators+" \t\r'\"{}[]$\\#") && !nextField.MatchString(text)
}

// nextWord returns the word that an option is followed by, as a shell hands it
// over: without its quotes, and with every part of --region" a". A backslash
// stays in it. In a list such as ["--api-key", "a"] a word ends at its quote.
// What cannot be read comes back as a quote, which is no option. The length is
// that of the word in the text.
func nextWord(text string, list bool) (word string, length int) {
	if open := opening.FindString(text); len(open) > 1 { // \"a\" has its quotes in it
		return open, 0
	}
	var out strings.Builder
	for at := 0; at < len(text); at++ {
		switch c := text[at]; c {
		case ' ', '\t', '\n':
			return out.String(), at
		case '\\':
			out.WriteString(text[at:min(at+2, len(text))])
			at++
		case '"', '\'':
			close, _, ok := quotedPart(text, at)
			if !ok {
				return `"`, 0
			}
			out.WriteString(text[at+1 : close])
			if behind := text[close+1:]; behind != "" && !joined.MatchString(behind) && (strings.IndexByte(";&|<>)", behind[0]) >= 0 || list && strings.IndexByte(",]}", behind[0]) >= 0) {
				return out.String(), close + 1
			}
			at = close
		case ';', '&', '|', '<', '>', ')':
			// As word does: what operators at the end of a word follow is the word.
			if behind := strings.TrimLeft(text[at:], ",;&|<>)}]"); behind == "" || strings.IndexByte(" \t\r\n", behind[0]) >= 0 {
				return out.String(), at
			}
			// The bracket of (x --api-key --region) belongs to the subshell.
			if behind := strings.TrimLeft(text[at:], ")"); c == ')' && (behind == "" || strings.IndexByte(" \t\n;&|<>", behind[0]) >= 0) {
				return out.String(), at
			}
			out.WriteByte(c)
		default:
			out.WriteByte(c)
		}
	}
	return out.String(), len(text)
}

// spacedSign is a separator with a space before the sign, as in --api-key =a.
var spacedSign = regexp.MustCompile(`\s(?:\+?=|:)(\s*)$`)

// ownSign returns how much of the separator behind a name can belong to the
// value, and whether that is a word of its own. A shell gives --api-key =a the
// value "=a". The value in --api-key = a is "=" for a shell and "a" for others.
func ownSign(option bool, separator string) (length int, alone bool) {
	if !option {
		return 0, false
	}
	at := spacedSign.FindStringSubmatchIndex(separator)
	if at == nil {
		return 0, false
	}
	return len(separator) - at[0] - 1, at[2] < at[3]
}

// anyWords matches what stands for any number of words also in double quotes:
// "$@" and "${list[@]}". Without quotes a dollar sign with these is unclear anyway.
var anyWords = regexp.MustCompile(`\$(?:@|\{[^}]*@)`)

// word returns the end of a word that has parts with and without quotes. An
// operator between two parts can belong to a password, so the word goes on.
func word(text string, at int, field, hidden bool) (end int, more, ok bool) {
	more = hidden
	start, comma, afterQuote := at, false, false
	defer func() {
		more = more || ok && comma && nextField.MatchString(text[start:end])
	}()
	for at < len(text) {
		switch c := text[at]; {
		case strings.IndexByte(" \t\n", c) >= 0:
			return at, more, true
		case c == '"' || c == '\'':
			close, _, ok := quotedPart(text, at)
			if !ok {
				return 0, false, false
			}
			if c == '"' && !field && anyWords.MatchString(text[at+1:close]) {
				return 0, false, false // without any, the next word is the value
			}
			more = more || strings.ContainsAny(text[at+1:close], operators+`'"`)
			at, afterQuote = close, true
		case c <= '\x03':
			afterQuote = true // a mask that was there before ends like a quote
		case joined.MatchString(text[at:]):
			return 0, false, false
		case strings.IndexByte(",;&|<>)}]", c) >= 0:
			behind := strings.TrimLeft(text[at:], ",;&|<>)}]")
			run := text[at : len(text)-len(behind)]
			// A comma or a bracket is a part of the word in a shell, also at its end.
			if field || afterQuote && strings.IndexByte(",}]", c) < 0 {
				return at, more, true
			}
			if behind == "" || strings.IndexByte(" \t\r\n", behind[0]) >= 0 {
				own := run[:len(run)-len(strings.TrimLeft(run, ",}]"))]
				return at + len(own), more || strings.Trim(own, ",") != "", true
			}
			comma, more = true, more || strings.Trim(run, ",") != ""
			at += len(run) - 1
		case c == '$':
			if at+1 == len(text) || text[at+1] != '_' && strings.IndexByte(letters, text[at+1]) < 0 {
				return 0, false, false
			}
			afterQuote = false
		case strings.IndexByte("\\`(){}[]#", c) >= 0:
			return 0, false, false
		default:
			afterQuote = false
		}
		at++
	}
	return at, more, true
}
