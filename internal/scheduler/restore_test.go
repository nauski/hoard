package scheduler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nauski/hoard/internal/restic"
)

func TestSchedulerRestore(t *testing.T) {
	s := newVerifyScheduler(t) // hot repo has one snapshot with a.txt
	target := t.TempDir()
	snaps, err := s.hot.Snapshots(context.Background())
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots: %v %d", err, len(snaps))
	}
	if _, err := s.Restore(context.Background(), "other", snaps[0].ID, "", target, "always", restic.RestoreHooks{}); !errors.Is(err, ErrNotVersion) {
		t.Fatalf("restore of another host's backup: %v", err)
	}
	res, err := s.Restore(context.Background(), "vhost", snaps[0].ID[:8], "", target, "always", restic.RestoreHooks{})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if res == nil || res.FilesRestored == 0 {
		t.Fatalf("expected restored files, got %+v", res)
	}
	var found bool
	filepath.Walk(target, func(p string, info os.FileInfo, _ error) error {
		if info != nil && info.Name() == "a.txt" {
			found = true
		}
		return nil
	})
	if !found {
		t.Fatal("a.txt not restored")
	}
}

// Without a host the id must still name exactly one backup: a prefix shared by
// two (of any hosts) or an unknown id is refused, an exact id wins.
func TestAnyHostSnapshot(t *testing.T) {
	snaps := []restic.Snapshot{{ID: "ab12", Hostname: "a"}, {ID: "ab34", Hostname: "b"}, {ID: "cd56", Hostname: "b"}}
	for id, want := range map[string]string{"ab": "", "ab3": "ab34", "cd56": "cd56", "c": "cd56", "ef": "", "latest": ""} {
		sn, err := anyHostSnapshot(snaps, id)
		if sn.ID != want || (want == "") != errors.Is(err, ErrNotVersion) {
			t.Errorf("%q: %q %v, want %q", id, sn.ID, err, want)
		}
	}
}
