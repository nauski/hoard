package scheduler

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// fakeRestic writes a restic stand-in that logs "<RESTIC_REPOSITORY> <args>"
// per call. The hot repo reports hosts h1 and h2; `copy`, `rewrite`, `forget` and `prune`
// fail on $FAIL_REPO, `snapshots` on $FAIL_SNAP_REPO; a storage lists a twin of
// h1's snapshot when $TWIN is set. Returns a scheduler over storages a (default) and
// b, and a func returning the logged lines.
func fakeRestic(t *testing.T, offsite ...string) (*Scheduler, func() []string) {
	t.Helper()
	dir := t.TempDir()
	logf := filepath.Join(dir, "log")
	script := `#!/bin/sh
echo "$RESTIC_REPOSITORY $*" >> ` + logf + `
case " $* " in
*" snapshots "*)
  [ "$RESTIC_REPOSITORY" = "$FAIL_SNAP_REPO" ] && { echo boom >&2; exit 1; }
  if [ "$RESTIC_REPOSITORY" = /hot ]; then
    echo '[{"id":"a1","short_id":"a1","hostname":"h1","time":"2026-01-01T00:00:00Z"},{"id":"b1","short_id":"b1","hostname":"h2","time":"2026-01-01T00:00:00Z"}]'
  elif [ -n "$TWIN" ]; then
    echo '[{"id":"t1","short_id":"t1","hostname":"h1","time":"2026-01-01T00:00:00Z"}]'
  else echo '[]'; fi ;;
*" rewrite "*|*" forget "*|*" prune "*) [ "$RESTIC_REPOSITORY" = "$FAIL_REPO" ] && { echo boom >&2; exit 1; } ;;
*" stats "*) echo '{"total_size":5}' ;;
*" copy "*) [ "$RESTIC_REPOSITORY" = "$FAIL_REPO" ] && { echo boom >&2; exit 1; } ;;
esac
exit 0
`
	bin := filepath.Join(dir, "restic")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Hot: config.Repo{Repository: "/hot", Password: "x"}}
	for i, id := range offsite {
		c.Offsite = append(c.Offsite, config.Offsite{ID: id, Label: strings.ToUpper(id) + " storage", Default: i == 0,
			Repo: config.Repo{Repository: "/" + id, Password: "x"}})
	}
	st, _ := state.Load("")
	s := New(config.NewStore(c, ""), bin, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return s, func() []string {
		b, _ := os.ReadFile(logf)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

// copyLine returns the logged copy command into repo.
func copyLine(lines []string, repo string) string {
	for _, l := range lines {
		if strings.HasPrefix(l, repo+" ") && strings.Contains(l, " copy ") {
			return l
		}
	}
	return ""
}

func TestMirrorRoutesHostsPerStorage(t *testing.T) {
	s, lines := fakeRestic(t, "a", "b")
	s.cfg.Update(func(c *config.Config) { c.Routing = map[string][]string{"h2": {"b"}} })
	s.Mirror(context.Background())

	a, b := copyLine(lines(), "/a"), copyLine(lines(), "/b")
	if !strings.Contains(a, "--host h1") || strings.Contains(a, "h2") {
		t.Errorf("copy into a = %q, want h1 only", a)
	}
	if !strings.Contains(b, "--host h2") || strings.Contains(b, "h1") {
		t.Errorf("copy into b = %q, want h2 only", b)
	}
	last := s.store.Snapshot().LastByJob
	for _, k := range []string{"mirror@a", "mirror@b"} {
		if !last[k].OK {
			t.Errorf("%s = %+v, want OK", k, last[k])
		}
	}
	for _, k := range []string{"prune@a", "prune@b"} {
		if _, ok := last[k]; !ok {
			t.Errorf("%s not recorded", k)
		}
	}
}

func TestMirrorContinuesAfterOneStorageFails(t *testing.T) {
	t.Setenv("FAIL_REPO", "/a")
	s, _ := fakeRestic(t, "a", "b")
	note := &recordingNotifier{}
	s.SetNotifier(note)
	s.Mirror(context.Background())

	last := s.store.Snapshot().LastByJob
	if last["mirror@a"].OK || !last["mirror@b"].OK {
		t.Fatalf("mirror@a = %+v, mirror@b = %+v", last["mirror@a"], last["mirror@b"])
	}
	if note.count() != 1 || !strings.Contains(note.calls[0], "A storage") {
		t.Fatalf("alerts = %v, want exactly one naming A storage", note.calls)
	}
}

func TestMirrorClientWishAdds(t *testing.T) {
	s, lines := fakeRestic(t, "a", "b")
	s.cfg.Update(func(c *config.Config) { c.Routing = map[string][]string{"h1": {}} })
	s.store.SetClientInfo("h1", state.ClientInfo{OffsiteWish: []string{"b"}})
	s.Mirror(context.Background())

	if l := copyLine(lines(), "/a"); strings.Contains(l, "h1") {
		t.Errorf("h1 copied to a: %q", l)
	}
	if l := copyLine(lines(), "/b"); !strings.Contains(l, "--host h1") {
		t.Errorf("h1 not copied to b: %q", l)
	}
}

func TestCheckRunsEveryStorage(t *testing.T) {
	s, _ := fakeRestic(t, "a", "b")
	s.Check(context.Background())
	last := s.store.Snapshot().LastByJob
	if !last["check@a"].OK || !last["check@b"].OK {
		t.Fatalf("check@a = %+v, check@b = %+v", last["check@a"], last["check@b"])
	}
}

func TestPurgeReachesEveryStorage(t *testing.T) {
	s, lines := fakeRestic(t, "a", "b")
	if err := s.PurgePath(context.Background(), "h1", "/secret"); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"/hot", "/a", "/b"} {
		if !slices.ContainsFunc(lines(), func(l string) bool {
			return strings.HasPrefix(l, repo+" ") && strings.Contains(l, " rewrite ")
		}) {
			t.Errorf("no rewrite against %s", repo)
		}
	}
}

func TestNoStorageMirrorIsOK(t *testing.T) {
	s, _ := fakeRestic(t)
	note := &recordingNotifier{}
	s.SetNotifier(note)
	s.Mirror(context.Background())
	m := s.store.Snapshot().LastByJob["mirror"]
	if !m.OK || m.Message != "no offsite storage configured" || note.count() != 0 {
		t.Fatalf("mirror = %+v, alerts %v", m, note.calls)
	}
}

func TestPurgeContinuesAfterOneStorageFails(t *testing.T) {
	t.Setenv("FAIL_REPO", "/a")
	s, lines := fakeRestic(t, "a", "b")
	note := &recordingNotifier{}
	s.SetNotifier(note)
	if err := s.PurgePath(context.Background(), "h1", "/secret"); err == nil {
		t.Fatal("want an error when a storage failed")
	}
	if !slices.ContainsFunc(lines(), func(l string) bool { return strings.HasPrefix(l, "/b ") && strings.Contains(l, " rewrite ") }) {
		t.Error("storage b was skipped after a failed")
	}
	p := s.store.Snapshot().LastByJob["purge"]
	if p.OK || !strings.Contains(p.Message, "A storage") || strings.Contains(p.Message, "B storage") {
		t.Fatalf("purge = %+v, want not OK naming only A storage", p)
	}
	if note.count() != 1 {
		t.Errorf("alerts = %v", note.calls)
	}
}

func TestDeleteSnapshotFailsWhenStorageListingFails(t *testing.T) {
	t.Setenv("TWIN", "1")
	t.Setenv("FAIL_SNAP_REPO", "/a")
	s, lines := fakeRestic(t, "a", "b")
	if err := s.DeleteSnapshot(context.Background(), "h1", "a1"); err == nil {
		t.Fatal("want an error when a storage could not be reached")
	}
	if !slices.ContainsFunc(lines(), func(l string) bool { return strings.HasPrefix(l, "/b ") && strings.Contains(l, " forget ") }) {
		t.Error("twin on b was not forgotten")
	}
	d := s.store.Snapshot().LastByJob["delete-version"]
	if d.OK || !strings.Contains(d.Message, "A storage") {
		t.Fatalf("delete = %+v", d)
	}
}

func TestPurgeInVersionReportsFailedStorage(t *testing.T) {
	t.Setenv("TWIN", "1")
	t.Setenv("FAIL_REPO", "/a")
	s, lines := fakeRestic(t, "a", "b")
	if err := s.PurgePathInVersion(context.Background(), "h1", "a1", "/secret"); err == nil {
		t.Fatal("want an error when a rewrite failed")
	}
	if !slices.ContainsFunc(lines(), func(l string) bool { return strings.HasPrefix(l, "/b ") && strings.Contains(l, " rewrite ") }) {
		t.Error("b was skipped")
	}
	p := s.store.Snapshot().LastByJob["purge"]
	if p.OK || !strings.Contains(p.Message, "A storage") {
		t.Fatalf("purge = %+v", p)
	}
}

func TestMirrorHostListErrorCopiesNothing(t *testing.T) {
	t.Setenv("FAIL_SNAP_REPO", "/hot")
	s, lines := fakeRestic(t, "a", "b")
	s.Mirror(context.Background())
	for _, l := range lines() {
		if strings.Contains(l, " copy ") {
			t.Errorf("copied despite host list error: %s", l)
		}
	}
	last := s.store.Snapshot().LastByJob
	if last["mirror@a"].OK || last["mirror@b"].OK || last["mirror@a"].Message == "" {
		t.Fatalf("mirror@a = %+v, mirror@b = %+v", last["mirror@a"], last["mirror@b"])
	}
}

// A storage that receives no client (nothing to mirror) but holds a folder
// set still gets its retention pass, and the set is grouped by host there.
func TestRetentionRunsForFolderOnlyStorage(t *testing.T) {
	t.Setenv("TWIN", "1")
	s, lines := fakeRestic(t, "a", "b")
	s.cfg.Update(func(c *config.Config) {
		c.Routing = map[string][]string{"h1": {"a"}, "h2": {"a"}} // no client goes to b
		c.Retention = config.Retention{Last: 1}
		c.ServerFolders = []config.ServerFolders{{Name: "h1", Storages: []string{"b"}}}
	})
	s.Mirror(context.Background())

	last := s.store.Snapshot().LastByJob
	if m := last["mirror@b"]; !m.OK || !strings.Contains(m.Message, "nothing to mirror") {
		t.Fatalf("mirror@b = %+v", m)
	}
	if p, ok := last["prune@b"]; !ok || !p.OK {
		t.Fatalf("prune@b = %+v, recorded %v: retention did not run on the folder-only storage", p, ok)
	}
	if !slices.ContainsFunc(lines(), func(l string) bool {
		return strings.HasPrefix(l, "/b ") && strings.Contains(l, " forget --host h1 --group-by host --keep-tag")
	}) {
		t.Errorf("no forget grouped by host on /b:\n%s", strings.Join(lines(), "\n"))
	}
}

// Unchanged: a storage with nothing to mirror and no folder set is left alone.
func TestNoRetentionOnUnusedStorage(t *testing.T) {
	s, lines := fakeRestic(t, "a", "b")
	s.cfg.Update(func(c *config.Config) { c.Routing = map[string][]string{"h1": {"a"}, "h2": {"a"}} })
	s.Mirror(context.Background())
	if _, ok := s.store.Snapshot().LastByJob["prune@b"]; ok {
		t.Fatal("prune ran on a storage nothing is stored on")
	}
	for _, l := range lines() {
		if strings.HasPrefix(l, "/b ") && strings.Contains(l, " prune") {
			t.Fatalf("prune against /b: %s", l)
		}
	}
}

// A folder set has no hot copy: purging one of its paths from all versions
// must not rewrite or prune a hot repository, and still reaches every storage.
func TestPurgePathOfFolderSetSkipsHot(t *testing.T) {
	s, lines := fakeRestic(t, "a", "b")
	s.cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "set", Storages: []string{"a"}}}
	})
	if err := s.PurgePath(context.Background(), "set", "/secret"); err != nil {
		t.Fatal(err)
	}
	for _, l := range lines() {
		if strings.HasPrefix(l, "/hot ") && (strings.Contains(l, " rewrite ") || strings.Contains(l, " prune")) {
			t.Errorf("hot repository touched: %s", l)
		}
	}
	for _, repo := range []string{"/a", "/b"} {
		if !slices.ContainsFunc(lines(), func(l string) bool {
			return strings.HasPrefix(l, repo+" ") && strings.Contains(l, " rewrite --forget --host set ")
		}) {
			t.Errorf("no rewrite against %s", repo)
		}
	}
}

// A host in a hot repository that carries a folder set's name is never
// copied offsite: there its snapshots would mix with the set's own and be
// expired with them. It is alerted instead, once per mirror run.
func TestMirrorSkipsHotHostNamedLikeAFolderSet(t *testing.T) {
	s, lines := fakeRestic(t, "a", "b")
	note := &recordingNotifier{}
	s.SetNotifier(note)
	s.cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "h1", Paths: []string{"/srv"}, Storages: []string{"a"}}}
	})
	s.cfg.Update(func(c *config.Config) { c.Routing = map[string][]string{"h1": {"a", "b"}, "h2": {"a", "b"}} })
	s.Mirror(context.Background())

	for _, repo := range []string{"/a", "/b"} {
		l := copyLine(lines(), repo)
		if strings.Contains(l, "h1") || !strings.Contains(l, "--host h2") {
			t.Errorf("copy into %s = %q, want h2 only", repo, l)
		}
	}
	if note.count() != 1 || !strings.Contains(note.calls[0], "h1") || !strings.Contains(note.calls[0], "folder set") {
		t.Fatalf("alerts = %v, want exactly one saying a client uses the folder set name h1", note.calls)
	}
	// Without the clash nothing changes: both hosts are copied, nobody is alerted.
	s.cfg.Update(func(c *config.Config) { c.ServerFolders = nil })
	s.Mirror(context.Background())
	if note.count() != 1 {
		t.Fatalf("alerted without a clash: %v", note.calls)
	}
	if !strings.Contains(strings.Join(lines(), "\n"), "--host h1") {
		t.Fatal("h1 is not copied once no folder set has its name")
	}
}

// A hold that cannot be set says why; once it is set the reason is cleared.
func TestHoldRecordsWhyItFailed(t *testing.T) {
	s, _ := fakeRestic(t, "a")
	a := &state.Anomaly{PrevID: "abc"}
	s.hold(context.Background(), a, restic.New(filepath.Join(t.TempDir(), "no-restic"), config.Repo{Repository: "/r"}))
	if a.Held || a.HoldError == "" {
		t.Fatalf("after a failed hold: %+v", a)
	}
	s.hold(context.Background(), a, restic.New(s.resticBin, config.Repo{Repository: "/a", Password: "x"}))
	if !a.Held || a.HoldError != "" {
		t.Fatalf("after a hold that worked: %+v", a)
	}
}
