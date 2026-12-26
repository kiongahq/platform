package agentteam

import (
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// ScanMinute evaluates only the current minute. The caller must commit
// the UTC watermark with any claim, downtime record and run creation.
type MinuteDecision struct {
	Watermark    time.Time
	MissedWindow bool
	Due          bool
}

func ScanMinute(expr, zone string, previous, now time.Time) (MinuteDecision, error) {
	var d MinuteDecision
	if now.IsZero() || zone == "" || zone == "Local" || len(zone) > 128 || len(expr) > 256 || len(strings.Fields(expr)) != 5 || strings.ContainsAny(expr, "=@") {
		return d, ErrTriggerDenied
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return d, ErrTriggerDenied
	}
	spec, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(expr)
	if err != nil {
		return d, ErrTriggerDenied
	}
	tick := now.UTC().Truncate(time.Minute)
	if !previous.IsZero() && !previous.Equal(previous.Truncate(time.Minute)) {
		return d, ErrTriggerDenied
	}
	if !tick.After(previous) {
		return MinuteDecision{Watermark: previous.UTC()}, nil
	}
	d.Watermark = tick
	d.MissedWindow = !previous.IsZero() && tick.Sub(previous) > time.Minute
	local := tick.In(loc)
	// Compare civil fields in a fixed zone. No UTC tick maps into a gap.
	wall := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), 0, 0, time.UTC)
	if !spec.Next(wall.Add(-time.Minute)).Equal(wall) {
		return d, nil
	}
	// Suppress the second copy of a folded minute, including half-hour folds.
	start, _ := local.ZoneBounds()
	if !start.IsZero() {
		_, before := start.Add(-time.Second).Zone()
		_, after := local.Zone()
		if before > after && local.Before(start.Add(time.Duration(before-after)*time.Second)) {
			return d, nil
		}
	}
	d.Due = true
	return d, nil
}

type AdmissionWindow struct {
	Concurrency, DailyRuns, DailyTokens                int
	Busy                                               string
	QueueLimit                                         int // zero selects the default
	Running, Queued, Started, ReservedTokens, Failures int
}

type Admission string

const (
	StartNow      Admission = "start"
	Enqueue       Admission = "queue"
	SkipBusy      Admission = "skip"
	PauseOwner    Admission = "owner_access_lost"
	PauseFailures Admission = "failure_limit"
)

// Decide requires fresh locked state. ReservedTokens includes spent usage
// plus all outstanding reservations for the UTC day. Recheck at dequeue.
func (w AdmissionWindow) Decide(ownerAllowed bool, tokens int) (Admission, error) {
	if !ownerAllowed {
		return PauseOwner, nil
	}
	if w.Failures >= 5 {
		return PauseFailures, nil
	}
	if w.Concurrency < 1 || w.Concurrency > 32 || w.DailyRuns < 1 || w.DailyRuns > 10000 || w.DailyTokens < 1 || w.DailyTokens > 2000000000 ||
		w.Running < 0 || w.Queued < 0 || w.Started < 0 || w.ReservedTokens < 0 || w.Failures < 0 || tokens <= 0 ||
		w.QueueLimit < 0 || w.QueueLimit > 100 || (w.Busy != "skip" && w.Busy != "queue") ||
		w.Started >= w.DailyRuns || tokens > w.DailyTokens-w.ReservedTokens {
		return "", ErrTriggerDenied
	}
	if w.Running < w.Concurrency {
		return StartNow, nil
	}
	if w.Busy == "skip" {
		return SkipBusy, nil
	}
	if w.QueueLimit == 0 {
		w.QueueLimit = 10
	}
	if w.Queued >= w.QueueLimit {
		return "", ErrTriggerDenied
	}
	return Enqueue, nil
}
