package scheduler

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nauski/hoard/internal/state"
)

// fastPoll makes waiting jobs retry the lock quickly for the test.
func fastPoll(t *testing.T) {
	old := acquirePoll
	acquirePoll = 10 * time.Millisecond
	t.Cleanup(func() { acquirePoll = old })
}

func jobsRun(s *Scheduler) []string {
	var out []string
	for _, r := range s.store.Snapshot().History {
		out = append(out, state.JobKey(r.Job, r.Target))
	}
	return out
}

// A timed copy offsite that finds the server busy waits on the list, records
// nothing meanwhile (the last good result stays), and runs once the lock frees.
func TestScheduledMirrorWaitsItsTurn(t *testing.T) {
	fastPoll(t)
	s, _ := fakeRestic(t, "a")
	good := state.JobResult{Job: "mirror", Target: "a", OK: true, Message: "good"}
	s.store.RecordJob(good)
	if !s.acquire("server-backup:nas") {
		t.Fatal("lock")
	}
	due := time.Date(2026, 11, 29, 3, 0, 0, 0, time.Local)
	s.runScheduled(context.Background(), "mirror", due)

	w := s.Waiting()
	if len(w) != 1 || w[0].Job != "mirror" || w[0].Label != "Machines go offsite" || !w[0].Due.Equal(due) {
		t.Fatalf("waiting = %+v", w)
	}
	time.Sleep(100 * time.Millisecond)
	if h := s.store.Snapshot().History; len(h) != 1 || s.store.Snapshot().LastByJob["mirror@a"].Message != "good" {
		t.Fatalf("a waiting mirror recorded %+v", h)
	}

	s.release()
	pollUntil(t, 10*time.Second, 10*time.Millisecond, func() bool {
		return s.store.Snapshot().LastByJob["mirror@a"].Message != "good" && s.Running() == ""
	})
	if r := s.store.Snapshot().LastByJob["mirror@a"]; !r.OK || r.Message == "good" {
		t.Fatalf("mirror after the wait = %+v", r)
	}
	if len(s.Waiting()) != 0 {
		t.Fatalf("waiting = %+v", s.Waiting())
	}
}

// Still waiting when its next time comes: one failed result per storage, an
// alert, and still one entry; a later run clears the failure as usual.
func TestScheduledJobStillWaitingAtItsNextTimeFails(t *testing.T) {
	fastPoll(t)
	s, _ := fakeRestic(t, "a", "b")
	note := &recordingNotifier{}
	s.SetNotifier(note)
	if !s.acquire("server-backup:nas") {
		t.Fatal("lock")
	}
	ctx := context.Background()
	s.runScheduled(ctx, "check", time.Now())
	since := s.Waiting()[0].Since.Format("15:04")
	s.runScheduled(ctx, "check", time.Now().Add(24*time.Hour))

	if n := len(s.Waiting()); n != 1 {
		t.Fatalf("waiting has %d entries, want 1", n)
	}
	want := "did not run: waited since " + since + " for server-backup:nas to finish"
	got := jobsRun(s)
	if strings.Join(got, " ") != "check@a check@b" {
		t.Fatalf("recorded %v", got)
	}
	for _, r := range s.store.Snapshot().History {
		if r.OK || r.Message != want {
			t.Fatalf("recorded %+v, want message %q", r, want)
		}
	}
	if note.count() != 1 {
		t.Fatalf("alerts %v, want one", note.calls)
	}

	s.release()
	pollUntil(t, 10*time.Second, 10*time.Millisecond, func() bool { return len(s.Waiting()) == 0 && s.Running() == "" })
	if last := s.store.Snapshot().LastByJob; !last["check@a"].OK || !last["check@b"].OK {
		t.Fatalf("after the run: %+v", last)
	}
}

// Skip takes a waiting timed job off the list; it does not run and nothing is
// recorded.
func TestScheduledJobCanBeSkipped(t *testing.T) {
	fastPoll(t)
	s, _ := fakeRestic(t, "a")
	if !s.acquire("server-backup:nas") {
		t.Fatal("lock")
	}
	s.runScheduled(context.Background(), "verify", time.Now())
	if !s.Skip("verify") || s.Skip("verify") {
		t.Fatal("Skip: want true once, then false")
	}
	s.release()
	time.Sleep(100 * time.Millisecond)
	if h := jobsRun(s); len(h) != 0 || s.Running() != "" || len(s.Waiting()) != 0 {
		t.Fatalf("after a skip: recorded %v, running %q, waiting %+v", h, s.Running(), s.Waiting())
	}
}

// Waiting jobs run in due order, timed jobs and folder sets alike.
func TestWaitingJobsRunInDueOrder(t *testing.T) {
	fastPoll(t)
	s, _ := folderSched(t, "a")
	addSet(t, s, "nas", 1, "a")
	if !s.acquire("delete-version") {
		t.Fatal("lock")
	}
	ctx := context.Background()
	t0 := time.Date(2026, 11, 29, 2, 0, 0, 0, time.Local)
	s.runScheduled(ctx, "check", t0)
	queued := s.queue([]string{"nas"}, t0.Add(time.Minute))
	go func() {
		for _, name := range queued {
			s.runServerBackup(ctx, name)
		}
	}()
	pollUntil(t, 5*time.Second, 5*time.Millisecond, func() bool { return len(s.Waiting()) == 2 })
	s.runScheduled(ctx, "mirror", t0.Add(2*time.Minute))
	if n := len(s.Waiting()); n != 3 {
		t.Fatalf("waiting = %+v", s.Waiting())
	}

	s.release()
	pollUntil(t, 60*time.Second, 20*time.Millisecond, func() bool { return len(s.Waiting()) == 0 && s.Running() == "" })
	var order []string
	for _, j := range jobsRun(s) {
		if j = strings.Split(j, "@")[0]; j != "prune" && !slices.Contains(order, j) { // prune: part of the mirror
			order = append(order, j)
		}
	}
	if !slices.Equal(order, []string{"check", "server-backup:nas", "mirror"}) {
		t.Fatalf("ran %v, want check, the set, then the mirror", order)
	}
	if !s.store.Snapshot().LastByJob["server-backup:nas@a"].OK || !s.store.Snapshot().LastByJob["mirror@a"].OK {
		t.Fatalf("results %+v", s.store.Snapshot().LastByJob)
	}
}
