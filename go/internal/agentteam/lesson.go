package agentteam

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kiongahq/platform/internal/redact"
)

// Lesson is one scoped signature's decision state. The caller must lock
// the record and deduplicate occurrences and uses in the same transaction.
// No runner or tool can supply the identity, revision or access callbacks.
type Lesson struct {
	scope                               LessonScope
	sources                             []string
	revision, occurrences, uses, passes int
	state, advice, pending              string
	last                                []bool
}
type LessonScope struct{ Tenant, Project, Team string }
type LessonAccess struct {
	Scope         LessonScope
	Subject, Mode string
	// CanRead must check team, source run and all source resource grants.
	CanRead func(scope LessonScope, subject, run string) bool
	// CanReview requires a live human session with agents write.
	CanReview func(scope LessonScope, subject string) bool
}

var errLesson = errors.New("lesson transition refused")
var lessonRun = regexp.MustCompile(`^atr-[a-f0-9]{24}$`)

func (l Lesson) visible(a LessonAccess) bool {
	if (a.Mode != "" && a.Mode != "review") || a.CanRead == nil || strings.TrimSpace(a.Subject) == "" || strings.TrimSpace(a.Scope.Tenant) == "" || strings.TrimSpace(a.Scope.Project) == "" || strings.TrimSpace(a.Scope.Team) == "" {
		return false
	}
	if l.revision == 0 {
		return l.state == "" && len(l.sources) == 0
	}
	if l.scope != a.Scope || len(l.sources) == 0 || len(l.sources) > 64 || l.state == "retired" {
		return false
	}
	for _, run := range l.sources {
		if !a.CanRead(l.scope, a.Subject, run) {
			return false
		}
	}
	return true
}

func (l Lesson) writable(a LessonAccess, revision int) bool {
	return revision == l.revision && revision < math.MaxInt32 && l.visible(a)
}

// Propose accepts only a gateway-observed failed-then-verified occurrence.
// Prior source checks must also run before reflection or similarity search.
func (l *Lesson) Propose(a LessonAccess, revision int, run, text string) error {
	if !l.writable(a, revision) || !lessonRun.MatchString(run) || !a.CanRead(a.Scope, a.Subject, run) {
		return errLesson
	}
	if !slices.Contains(l.sources, run) && len(l.sources) == 64 {
		l.revision++
		l.state, l.pending = "retired", ""
		return nil
	}
	if len(text) > MaxToolOutput || !utf8.ValidString(text) {
		return errLesson
	}
	// Reduce hidden formatting before review. This cannot guarantee
	// identical rendering across fonts, clients or model tokenizers.
	for _, r := range text {
		if unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) || (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t') {
			return errLesson
		}
	}
	text = Neutralize(strings.TrimSpace(redact.String(text)))
	if text == "" || utf8.RuneCountInString(text) > 600 {
		return errLesson
	}
	if !slices.Contains(l.sources, run) {
		l.sources = append(slices.Clone(l.sources), run)
	}
	l.scope = a.Scope
	l.revision++
	l.occurrences++
	if l.state == "active" {
		if text != l.advice {
			l.pending = text
		}
	} else {
		l.state, l.advice = "proposed", text
	}
	return nil
}

func (l *Lesson) Decide(a LessonAccess, revision int, decision string) error {
	if !l.writable(a, revision) || revision == 0 || a.CanReview == nil || !a.CanReview(l.scope, a.Subject) {
		return errLesson
	}
	switch decision {
	case "keep":
		if l.state == "active" && l.pending != "" {
			l.advice = l.pending
		} else if l.state != "proposed" {
			return errLesson
		}
		l.state = "active"
	case "discard":
		if l.state == "proposed" {
			l.state = "retired"
		} else if l.pending == "" {
			return errLesson
		}
	case "retire":
		l.state = "retired"
	default:
		return errLesson
	}
	l.pending = ""
	l.revision++
	return nil
}

// Deliver rechecks every source immediately before framing. Always use a
// fresh gateway nonce. Never use advice to authorize actions or checks.
func (l Lesson) Deliver(a LessonAccess, nonce string) (string, bool) {
	if l.state != "active" || nonce == "" || !l.visible(a) {
		return "", false
	}
	return Frame("platform", "lesson", nonce, l.advice), true
}

// Record is for a deduplicated first-attempt outcome, in completion order.
func (l *Lesson) Record(a LessonAccess, revision int, passed bool) error {
	if l.state != "active" || !l.writable(a, revision) {
		return errLesson
	}
	l.uses++
	if passed {
		l.passes++
	}
	l.last = append(slices.Clone(l.last), passed)
	if len(l.last) > 10 {
		l.last = l.last[1:]
	}
	if len(l.last) == 10 {
		failures := 0
		for _, ok := range l.last {
			if !ok {
				failures++
			}
		}
		if failures >= 6 {
			l.state, l.pending = "retired", ""
		}
	}
	l.revision++
	return nil
}
