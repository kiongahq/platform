package agentteam

import (
	"fmt"
	"testing"
)

func TestLessonVector(t *testing.T) {
	a := lessonFixture()
	k, err := NewLessonKey(a.Scope, "reviewer", "<>&\u2028", "schema", "invalid")
	if err != nil || k.Signature != "0f813a8263c990397bacbb8b37549c1fbd700fe0d35fe3d2d419db6445cfea0e" {
		t.Fatal(k, err)
	}
	literal, _ := NewLessonKey(a.Scope, "reviewer", `<>&\u2028`, "schema", "invalid")
	if literal.Lookup == k.Lookup {
		t.Fatal("literal escape changed")
	}
	if _, err := NewLessonKey(a.Scope, "reviewer", "\xff", "schema", ""); err == nil {
		t.Fatal("invalid UTF8")
	}
}
func TestLessonSelection(t *testing.T) {
	a := lessonFixture()
	records := map[LessonKey]Lesson{}
	var exact LessonKey
	for i := 0; i < 8; i++ {
		k, err := NewLessonKey(a.Scope, "reviewer", "step", "schema", fmt.Sprint(i))
		var l Lesson
		if err != nil || l.Propose(a, 0, sourceID(i), "Check output") != nil || l.Decide(a, 1, "keep") != nil {
			t.Fatal(i)
		}
		records[k] = l
		exact = k
	}
	q, _ := NewLessonKey(a.Scope, "reviewer", "step", "schema", "")
	if len(SelectLessons(a, q, records)) != 5 {
		t.Fatal("lookup")
	}
	keys := SelectLessons(a, exact, records)
	if len(keys) != 5 || keys[0] != exact {
		t.Fatal(keys)
	}
	l := records[exact]
	if l.SuggestCheck(a) || l.Propose(a, 2, sourceID(9), "Check output") != nil || l.Propose(a, 3, sourceID(10), "Check output") != nil || !l.SuggestCheck(a) {
		t.Fatal("recurrence")
	}
	records[exact] = l
	a.CanRead = func(_ LessonScope, _, run string) bool { return run != sourceID(9) }
	if keys := SelectLessons(a, exact, records); len(keys) != 5 || keys[0] == exact || l.SuggestCheck(a) {
		t.Fatal("revoked source")
	}
	a.Scope.Tenant = "another"
	if len(SelectLessons(a, q, records)) != 0 {
		t.Fatal("tenant")
	}
}
