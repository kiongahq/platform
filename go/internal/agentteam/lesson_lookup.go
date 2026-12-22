package agentteam

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

// LessonKey is a gateway-derived binding. The scope is a separate part of
// the storage key. Never query by digest alone.
type LessonKey struct {
	Scope             LessonScope
	Lookup, Signature string
}

func lessonDigest(parts []string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	// Only validated strings are encoded. Restore literal line separators
	// while preserving escaped backslashes such as the six characters \u2028.
	_ = enc.Encode(parts)
	raw := bytes.TrimSuffix(b.Bytes(), []byte{'\n'})
	var canonical bytes.Buffer
	for len(raw) > 0 {
		if raw[0] == '\\' {
			switch {
			case bytes.HasPrefix(raw, []byte(`\u2028`)):
				canonical.WriteRune('\u2028')
				raw = raw[6:]
			case bytes.HasPrefix(raw, []byte(`\u2029`)):
				canonical.WriteRune('\u2029')
				raw = raw[6:]
			default:
				canonical.Write(raw[:2])
				raw = raw[2:]
			}
		} else {
			canonical.WriteByte(raw[0])
			raw = raw[1:]
		}
	}
	sum := sha256.Sum256(canonical.Bytes())
	return hex.EncodeToString(sum[:])
}

// Empty code requests a lookup before a failure is known.
func NewLessonKey(s LessonScope, agent, step, kind, code string) (LessonKey, error) {
	for _, v := range []string{s.Tenant, s.Project, s.Team, agent, step, kind} {
		if strings.TrimSpace(v) == "" || !utf8.ValidString(v) {
			return LessonKey{}, errLesson
		}
	}
	fields := []string{agent, step, kind}
	key := LessonKey{Scope: s, Lookup: lessonDigest(fields)}
	if code != "" {
		if !utf8.ValidString(code) || strings.TrimSpace(code) == "" {
			return LessonKey{}, errLesson
		}
		key.Signature = lessonDigest(append(fields, code))
	}
	return key, nil
}

// SelectLessons returns keys only. Reload and call Deliver on the current
// locked record with a fresh nonce at use. No task similarity provider.
func SelectLessons(a LessonAccess, query LessonKey, records map[LessonKey]Lesson) []LessonKey {
	if query.Scope != a.Scope || len(query.Lookup) != 64 {
		return nil
	}
	var keys []LessonKey
	for k, l := range records {
		if k.Scope != query.Scope || k.Lookup != query.Lookup || len(k.Signature) != 64 || l.state != "active" || !l.visible(a) {
			continue
		}
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(x, y LessonKey) int {
		if x.Signature == y.Signature {
			return 0
		}
		if x.Signature == query.Signature {
			return -1
		}
		if y.Signature == query.Signature {
			return 1
		}
		return strings.Compare(x.Signature, y.Signature)
	})
	return keys[:min(len(keys), 5):min(len(keys), 5)]
}

func (l Lesson) SuggestCheck(a LessonAccess) bool {
	return l.occurrences >= 3 && l.visible(a)
}
