package scheduler

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/state"
)

// A scheduled copy offsite, integrity check or test restore that finds the
// job lock taken does not wait and does not vanish: it is recorded as a
// failed run (per storage for the copy and the check) and alerted. Started by
// hand (the API's path) it records nothing: the API answers 409 itself.
func TestScheduledJobFindingTheLockTakenIsRecorded(t *testing.T) {
	cfg := config.NewStore(&config.Config{
		Hot: config.Repo{Repository: t.TempDir(), Password: "x"},
		Offsite: []config.Offsite{
			{ID: "box", Label: "Box", Repo: config.Repo{Repository: "/nonexistent/box"}},
			{ID: "e2", Label: "E2", Repo: config.Repo{Repository: "/nonexistent/e2"}},
		},
	}, "")
	st, _ := state.Load("")
	s := New(cfg, "/nonexistent/restic", st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	note := &recordingNotifier{}
	s.SetNotifier(note)
	if _, ok := s.tryAcquire("delete-version"); !ok {
		t.Fatal("lock")
	}

	ctx := context.Background()
	s.Mirror(ctx)
	s.Check(ctx)
	s.Verify(ctx)
	if h := st.Snapshot().History; len(h) != 0 || note.count() != 0 {
		t.Fatalf("a job started by hand recorded %+v, alerted %v", h, note.calls)
	}

	for _, job := range []string{"mirror", "check", "verify"} {
		s.runScheduled(ctx, job)
	}
	var got []string
	for _, r := range st.Snapshot().History {
		if r.OK || r.Message != "skipped: delete-version was running" {
			t.Errorf("recorded %+v", r)
		}
		got = append(got, state.JobKey(r.Job, r.Target))
	}
	want := []string{"mirror@box", "mirror@e2", "check@box", "check@e2", "verify"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("recorded %v, want %v", got, want)
	}
	if note.count() != 3 {
		t.Fatalf("alerts %v, want one per job", note.calls)
	}
	if s.Running() != "delete-version" {
		t.Fatalf("running = %q: a skipped job touched the lock", s.Running())
	}
}
