package agentteam

import (
	"testing"
	"time"
)

func TestTriggerMinute(t *testing.T) {
	for _, c := range []struct {
		zone, expr, stamp string
		due               bool
	}{
		{"America/New_York", "30 1 * * *", "2026-11-01T05:30:17Z", true},
		{"America/New_York", "30 1 * * *", "2026-11-01T06:30:00Z", false},
		{"America/New_York", "30 2 * * *", "2026-03-08T07:30:00Z", false},
		{"Australia/Lord_Howe", "45 1 * * *", "2026-04-04T15:15:00Z", false},
		{"UTC", "*/5 * * * *", "2026-03-08T07:30:59Z", true},
	} {
		now, err := time.Parse(time.RFC3339, c.stamp)
		if err != nil {
			t.Fatal(err)
		}
		tick := now.Truncate(time.Minute)
		d, err := ScanMinute(c.expr, c.zone, tick.Add(-time.Hour), now)
		if err != nil || d.Due != c.due || !d.MissedWindow || !d.Watermark.Equal(tick) {
			t.Fatal(c, d, err)
		}
		for _, again := range []time.Time{now, now.Add(-time.Hour)} {
			r, err := ScanMinute(c.expr, c.zone, d.Watermark, again)
			if err != nil || r.Due || r.MissedWindow || !r.Watermark.Equal(tick) {
				t.Fatal(r, err)
			}
		}
	}
	for _, c := range [][2]string{{"@daily", "UTC"}, {"* * * * * *", "UTC"}, {"60 * * * *", "UTC"}, {"* * * * *", "Local"}, {"* * * * *", "bad/zone"}, {"TZ=UTC * * * *", "UTC"}} {
		if _, err := ScanMinute(c[0], c[1], time.Time{}, time.Unix(1700000000, 0)); err == nil {
			t.Fatal(c)
		}
	}
}

func TestTriggerWindow(t *testing.T) {
	w := AdmissionWindow{Concurrency: 1, DailyRuns: 5, DailyTokens: 100, Busy: "queue", ReservedTokens: 90}
	check := func(owner bool, tokens int, want Admission) {
		t.Helper()
		got, err := w.Decide(owner, tokens)
		if got != want || (err != nil) != (want == "") {
			t.Fatal(w, got, err)
		}
	}
	check(false, 10, PauseOwner)
	check(true, 0, "")
	check(true, 11, "")
	check(true, 10, StartNow)
	w.Running = 1
	check(true, 10, Enqueue)
	w.Queued = 10
	check(true, 10, "")
	w.Busy = "skip"
	check(true, 10, SkipBusy)
	w.Started = 5
	check(true, 10, "")
	w.Failures = 5
	check(true, 10, PauseFailures)
}
