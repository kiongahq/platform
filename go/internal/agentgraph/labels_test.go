package agentgraph

import "testing"

// The same table is in frontend/tests/designer-project.test.tsx.
func TestNoTwoNodesGetTheSameLabel(t *testing.T) {
	for _, test := range []struct{ names, want [][2]string }{
		{[][2]string{{"a", ""}, {"b", "\u0085"}, {"c", " "}, {"d", "One"}}, [][2]string{{"a", "a"}, {"b", "b"}, {"c", "c"}, {"d", "One"}}},
		{[][2]string{{"s1", "Search"}, {"s2", " Search"}, {"s3", "Search (s1)"}}, [][2]string{{"s1", "Search (s1)"}, {"s2", "Search (s2)"}, {"s3", "Search (s1) (s3)"}}},
		{[][2]string{{"s3", "Search (s1)"}, {"s1", "Search"}, {"s2", "Search"}}, [][2]string{{"s3", "Search (s1) (s3)"}, {"s1", "Search (s1)"}, {"s2", "Search (s2)"}}},
		{[][2]string{{"a", "Route A"}, {"b", "Route \t\n A"}, {"c", "Route\u00a0A"}, {"d", " Route  B "}}, [][2]string{{"a", "Route A (a)"}, {"b", "Route \t\n A (b)"}, {"c", "Route\u00a0A (c)"}, {"d", "Route  B"}}},
		{[][2]string{{"a", "Route A"}, {"b", "Route\ufeff A"}, {"c", "Route \u200b\u00ad A"}, {"d", "\u200b"}, {"e", "\U0001f469\u200d\U0001f4bb"}}, [][2]string{{"a", "Route A (a)"}, {"b", "Route\ufeff A (b)"}, {"c", "Route \u200b\u00ad A (c)"}, {"d", "d"}, {"e", "\U0001f469\u200d\U0001f4bb"}}},
		{[][2]string{{"a", "Caf\u00e9"}, {"b", "Cafe\u0301"}, {"c", "Cafe\u200b\u0301"}, {"d", "Cafe"}}, [][2]string{{"a", "Caf\u00e9 (a)"}, {"b", "Cafe\u0301 (b)"}, {"c", "Cafe\u200b\u0301 (c)"}, {"d", "Cafe"}}},
		{[][2]string{{"a", ""}, {"b", "a"}}, [][2]string{{"a", "a (a)"}, {"b", "a (b)"}}},
		{[][2]string{{"x", "A"}, {"y", "A"}, {"v", "A (x)"}, {"w", "A (x) (v)"}}, [][2]string{{"x", "A (x)"}, {"y", "A (y)"}, {"v", "A (x) (v)"}, {"w", "A (x) (v) (w)"}}},
	} {
		nodes := []Node{}
		for _, name := range test.names {
			nodes = append(nodes, Node{ID: name[0], Name: name[1]})
		}
		label := NodeLabels(nodes)
		for _, want := range append(test.want, [2]string{"gone", "gone"}) {
			if got := label(want[0]); got != want[1] {
				t.Errorf("%v: %s is %q, want %q", test.names, want[0], got, want[1])
			}
		}
	}
}
