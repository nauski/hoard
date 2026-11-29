package scheduler

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestAdmitReleasesTheLockOnEveryPath: busy is ErrBusy naming the running
// job; a refusal, a panic in the check and a panic in the background work
// all leave the lock free, and the background panic is recorded.
func TestAdmitReleasesTheLockOnEveryPath(t *testing.T) {
	s, _ := fakeRestic(t)
	ctx := context.Background()
	noWork := func(context.Context) error { return nil }

	s.acquire("mirror")
	err := s.admit(ctx, "purge", false, func(context.Context) (work, error) { t.Fatal("prep ran while busy"); return nil, nil })
	if !errors.Is(err, ErrBusy) || err.Error() != "a job is already running: mirror" {
		t.Fatalf("busy: %v", err)
	}
	s.release()

	refused := errors.New("no")
	if err := s.admit(ctx, "purge", false, func(context.Context) (work, error) { return nil, refused }); err != refused || s.Running() != "" {
		t.Fatalf("refusal: %v, running %q", err, s.Running())
	}

	func() {
		defer func() { _ = recover() }()
		_ = s.admit(ctx, "purge", false, func(context.Context) (work, error) { panic("check") })
	}()
	if s.Running() != "" {
		t.Fatal("lock kept after a panic in the check")
	}

	if err := s.admit(ctx, "purge", false, func(context.Context) (work, error) {
		return func(context.Context) error { panic("work") }, nil
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for s.Running() != "" || s.store.Snapshot().LastByJob["purge"].Message == "" {
		if time.Now().After(deadline) {
			t.Fatal("lock kept or nothing recorded after a panic in the work")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if r := s.store.Snapshot().LastByJob["purge"]; r.OK || !strings.Contains(r.Message, "work") {
		t.Fatalf("recorded %+v", r)
	}
	if err := s.admit(ctx, "purge", true, func(context.Context) (work, error) { return noWork, nil }); err != nil || s.Running() != "" {
		t.Fatalf("next job: %v, running %q", err, s.Running())
	}
}
