package scheduler

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/state"
)

// sizeFake is a scheduler over storage "a" whose restic logs each stats mode,
// takes $SLOW seconds for raw-data and fails stats when $FAIL is set.
func sizeFake(t *testing.T) (*Scheduler, func() []string) {
	t.Helper()
	dir := t.TempDir()
	logf := filepath.Join(dir, "log")
	script := `#!/bin/sh
case " $* " in
*" stats "*)
  [ -n "$FAIL" ] && { echo boom >&2; exit 1; }
  case " $* " in *raw-data*) echo raw >> ` + logf + `; sleep ${SLOW:-0}; echo '{"total_size":5,"snapshots_count":2}' ;;
  *) echo restore >> ` + logf + `; echo '{"total_size":9}' ;; esac ;;
esac
exit 0
`
	bin := filepath.Join(dir, "restic")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Hot: config.Repo{Repository: "/hot", Password: "x"},
		Offsite: []config.Offsite{{ID: "a", Label: "A", Default: true, Repo: config.Repo{Repository: "/a", Password: "x"}}}}
	st, _ := state.Load("")
	s := New(config.NewStore(c, ""), bin, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.sizing.Store(true)
	return s, func() []string { b, _ := os.ReadFile(logf); return strings.Fields(string(b)) }
}

// settle waits until no measurement runs.
func settle(t *testing.T, s *Scheduler) {
	t.Helper()
	for i := 0; i < 500; i++ {
		s.mu.Lock()
		n := len(s.sz.running)
		s.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("measurement did not finish")
}

func TestTriggerMeasuresAndStamps(t *testing.T) {
	s, _ := sizeFake(t)
	before := time.Now()
	s.record(state.JobResult{Job: "mirror", Target: "a", OK: true})
	settle(t, s)
	z := s.store.SizesSnapshot()["a"]
	if z.Stored != 5 || z.Logical != 9 || z.Snapshots != 2 || z.MeasuredAt.Before(before) || z.Measuring {
		t.Fatalf("%+v", z)
	}
	s.record(state.JobResult{Job: "check", Target: "a", OK: true}) // a check changes nothing
	settle(t, s)
	if s.store.SizesSnapshot()["a"].MeasuredAt != z.MeasuredAt {
		t.Fatal("a check measured again")
	}
}

func TestFailedMeasurementKeepsTheFigure(t *testing.T) {
	s, _ := sizeFake(t)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.store.UpdateSize("a", func(z *state.Size) { z.Stored, z.MeasuredAt = 7, t0 })
	t.Setenv("FAIL", "1")
	s.measure("a")
	if z := s.store.SizesSnapshot()["a"]; z.Stored != 7 || !z.MeasuredAt.Equal(t0) || z.Measuring {
		t.Fatalf("%+v", z)
	}
}

func TestTriggersDuringAMeasurementCoalesce(t *testing.T) {
	s, log := sizeFake(t)
	t.Setenv("SLOW", "0.5")
	s.MeasureSize("a")
	time.Sleep(100 * time.Millisecond)
	s.MeasureSize("a")
	s.MeasureSize("a")
	settle(t, s)
	if n := strings.Count(strings.Join(log(), " "), "raw"); n != 2 {
		t.Fatalf("raw-data ran %d times, want 2: %v", n, log())
	}
}
