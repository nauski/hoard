package scheduler

import (
	"time"

	"github.com/nauski/hoard/internal/config"
)

// NextRun is the next scheduled server job, for the dashboard's idle line.
type NextRun struct {
	Job   string    `json:"job"`   // "mirror", "check", "verify" or "server-backup:<name>"
	Label string    `json:"label"` // the folder set's name for a server backup, else ""
	At    time.Time `json:"at"`
}

// NextJob returns the first server job scheduled after now, or nil when none
// is. A folder set without storages is off. Ties go to the order mirror,
// check, verify, folder sets in config order.
func NextJob(c *config.Config, now time.Time) *NextRun {
	type cand struct {
		job, label, hhmm string
		weekday          *int
	}
	cands := []cand{
		{"mirror", "", c.Schedule.Mirror, nil},
		{"check", "", c.Schedule.Check, c.Schedule.CheckWeekday},
		{"verify", "", c.Schedule.Verify, c.Schedule.VerifyWeekday},
	}
	for _, f := range c.ServerFolders {
		if len(f.Storages) > 0 {
			cands = append(cands, cand{"server-backup:" + f.Name, f.Name, f.Schedule, nil})
		}
	}
	var best *NextRun
	for _, k := range cands {
		if at, ok := nextAt(k.hhmm, k.weekday, now); ok && (best == nil || at.Before(best.At)) {
			best = &NextRun{Job: k.job, Label: k.label, At: at}
		}
	}
	return best
}

// nextAt is the first time after now at the daily "HH:MM" hhmm, on weekday
// (0 = Sunday) when one is given. Anything but exactly HH:MM never fires in
// the Run loop, so it has no next time either.
func nextAt(hhmm string, weekday *int, now time.Time) (time.Time, bool) {
	if len(hhmm) != 5 {
		return time.Time{}, false
	}
	t, err := time.Parse("15:04", hhmm)
	if err != nil {
		return time.Time{}, false
	}
	for d := 0; d <= 7; d++ {
		day := now.AddDate(0, 0, d)
		at := time.Date(day.Year(), day.Month(), day.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
		if at.After(now) && (weekday == nil || int(at.Weekday()) == *weekday) {
			return at, true
		}
	}
	return time.Time{}, false
}
