package scheduler

import (
	"testing"
	"time"

	"github.com/nauski/hoard/internal/config"
)

func TestNextJob(t *testing.T) {
	sun := 0
	c := &config.Config{
		Schedule: config.Schedule{Mirror: "02:30", Check: "04:00", CheckWeekday: &sun, Verify: "05:00"},
		ServerFolders: []config.ServerFolders{
			{Name: "nas", Schedule: "06:00", Storages: []string{"a"}},
			{Name: "off", Schedule: "05:30"},                         // no storage: off
			{Name: "odd", Schedule: "7:00", Storages: []string{"a"}}, // never fires
		},
	}
	at := func(day, h, m int) time.Time { return time.Date(2026, 11, day, h, m, 0, 0, time.Local) } // 28 = Saturday, 29 = Sunday
	for _, tc := range []struct {
		now        time.Time
		job, label string
		want       time.Time
	}{
		{at(28, 1, 0), "mirror", "", at(28, 2, 30)},
		{at(28, 3, 0), "verify", "", at(28, 5, 0)}, // check waits for Sunday
		{at(28, 5, 0), "server-backup:nas", "nas", at(28, 6, 0)},
		{at(28, 6, 0), "mirror", "", at(29, 2, 30)},
		{at(29, 3, 0), "check", "", at(29, 4, 0)},
	} {
		got := NextJob(c, tc.now)
		if got == nil || got.Job != tc.job || got.Label != tc.label || !got.At.Equal(tc.want) {
			t.Errorf("at %s: next = %+v, want %s %q at %s", tc.now, got, tc.job, tc.label, tc.want)
		}
	}
	if got := NextJob(&config.Config{}, at(28, 1, 0)); got != nil {
		t.Errorf("nothing scheduled: next = %+v, want nil", got)
	}
}
