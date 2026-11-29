package restic

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nauski/hoard/internal/config"
)

// repoForTest exposes the unexported repo for tests that need to rebuild an
// equivalent client with different config (e.g. bandwidth limits).
func (c *Client) repoForTest() string { return c.repo.Repository }

// newTestRepo inits a local restic repo in a temp dir and backs up a fixture
// tree, returning a Client and the fixture root. Skips if restic is absent.
func newTestRepo(t *testing.T) (*Client, string) {
	t.Helper()
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	repoDir := t.TempDir()
	fixtures := t.TempDir()
	if err := os.WriteFile(filepath.Join(fixtures, "hello.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(fixtures, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "nested.txt"), []byte("nested data"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := New("restic", config.Repo{Repository: repoDir, Password: "test"})
	ctx := context.Background()
	if err := c.EnsureInit(ctx); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, _, err := c.Backup(ctx, []string{fixtures}, nil, "testhost", nil, BackupHooks{}); err != nil {
		t.Fatalf("backup: %v", err)
	}
	return c, fixtures
}

func TestRestoreWholeSnapshot(t *testing.T) {
	c, _ := newTestRepo(t)
	ctx := context.Background()
	target := t.TempDir()

	res, _, err := c.Restore(ctx, "latest", "", target, "always", false, RestoreHooks{})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if res == nil || res.FilesRestored == 0 {
		t.Fatalf("expected files restored, got %+v", res)
	}
	// hello.txt must exist somewhere under target with the right contents.
	var found bool
	filepath.Walk(target, func(p string, info os.FileInfo, _ error) error {
		if info != nil && info.Name() == "hello.txt" {
			b, _ := os.ReadFile(p)
			if string(b) == "hello world" {
				found = true
			}
		}
		return nil
	})
	if !found {
		t.Fatal("hello.txt not restored with correct contents")
	}
}

func TestRestoreSubpath(t *testing.T) {
	c, fixtures := newTestRepo(t)
	ctx := context.Background()
	target := t.TempDir()
	// Restore only the "sub" folder from the fixtures.
	sub := filepath.Join(fixtures, "sub")
	if _, _, err := c.Restore(ctx, "latest", sub, target, "always", false, RestoreHooks{}); err != nil {
		t.Fatalf("restore subpath: %v", err)
	}
	var sawNested, sawHello bool
	filepath.Walk(target, func(p string, info os.FileInfo, _ error) error {
		if info == nil {
			return nil
		}
		if info.Name() == "nested.txt" {
			sawNested = true
		}
		if info.Name() == "hello.txt" {
			sawHello = true
		}
		return nil
	})
	if !sawNested {
		t.Fatal("subpath restore missing nested.txt")
	}
	if sawHello {
		t.Fatal("subpath restore should not include hello.txt (outside sub)")
	}
}

// TestRestoreSingleFile covers the case the old "id:subpath" spec form
// couldn't handle: a subpath that points at a single FILE, not a directory.
// restic hard-errors ("not a directory") on that spec form; --include does not.
func TestRestoreSingleFile(t *testing.T) {
	c, fixtures := newTestRepo(t)
	ctx := context.Background()
	target := t.TempDir()
	hello := filepath.Join(fixtures, "hello.txt")
	if _, _, err := c.Restore(ctx, "latest", hello, target, "always", false, RestoreHooks{}); err != nil {
		t.Fatalf("restore single file: %v", err)
	}
	var sawNested, sawHello bool
	var helloContents string
	filepath.Walk(target, func(p string, info os.FileInfo, _ error) error {
		if info == nil {
			return nil
		}
		if info.Name() == "nested.txt" {
			sawNested = true
		}
		if info.Name() == "hello.txt" {
			sawHello = true
			b, _ := os.ReadFile(p)
			helloContents = string(b)
		}
		return nil
	})
	if !sawHello {
		t.Fatal("single-file restore missing hello.txt")
	}
	if helloContents != "hello world" {
		t.Fatalf("hello.txt restored with wrong contents: %q", helloContents)
	}
	if sawNested {
		t.Fatal("single-file restore should not include nested.txt")
	}
}

func TestRestoreActivityHook(t *testing.T) {
	c, _ := newTestRepo(t)
	ctx := context.Background()
	target := t.TempDir()

	var mu sync.Mutex
	type activity struct{ action, item string }
	var activities []activity

	hooks := RestoreHooks{
		OnActivity: func(action, item string) {
			mu.Lock()
			defer mu.Unlock()
			activities = append(activities, activity{action, item})
		},
	}
	if _, _, err := c.Restore(ctx, "latest", "", target, "always", false, hooks); err != nil {
		t.Fatalf("restore: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(activities) == 0 {
		t.Fatal("OnActivity never fired; expected at least one per-file event")
	}
	var sawHello bool
	for _, a := range activities {
		if filepath.Base(a.item) == "hello.txt" {
			sawHello = true
		}
	}
	if !sawHello {
		t.Fatalf("OnActivity never named hello.txt, got %+v", activities)
	}
}

func TestRestoreCancel(t *testing.T) {
	c, _ := newTestRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel before running
	_, _, err := c.Restore(ctx, "latest", "", t.TempDir(), "always", false, RestoreHooks{})
	if err == nil {
		t.Fatal("expected error on cancelled context")
	}
}

func TestGlobalArgs(t *testing.T) {
	c := New("restic", config.Repo{Repository: "/x", LimitUploadKiBps: 500, LimitDownloadKiBps: 300})
	got := c.globalArgs()
	want := []string{"--limit-upload", "500", "--limit-download", "300"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("globalArgs = %v, want %v", got, want)
	}
	if n := New("restic", config.Repo{Repository: "/x"}).globalArgs(); len(n) != 0 {
		t.Fatalf("expected no flags when unset, got %v", n)
	}
	if l := New("restic", config.Repo{Repository: "/x"}).WithRetryLock("30m").globalArgs(); strings.Join(l, " ") != "--retry-lock 30m" {
		t.Fatalf("retry-lock = %v", l)
	}
	up := New("restic", config.Repo{Repository: "/x", LimitUploadKiBps: 42}).globalArgs()
	if strings.Join(up, " ") != "--limit-upload 42" {
		t.Fatalf("upload-only = %v", up)
	}
}

func TestLimitedClientStillRuns(t *testing.T) {
	c, _ := newTestRepo(t)
	// Rebuild the same repo client WITH a limit and confirm restic accepts the
	// prepended global flag (no-op on a local repo, but must not error).
	limited := New("restic", config.Repo{Repository: c.repoForTest(), Password: "test", LimitUploadKiBps: 999999})
	if _, err := limited.Snapshots(context.Background()); err != nil {
		t.Fatalf("limited snapshots failed: %v", err)
	}
}

func TestListFiles(t *testing.T) {
	c, _ := newTestRepo(t)
	files, err := c.ListFiles(context.Background(), "latest")
	if err != nil {
		t.Fatalf("list files: %v", err)
	}
	var names = map[string]bool{}
	for _, f := range files {
		if f.Type != "file" {
			t.Fatalf("ListFiles returned non-file: %+v", f)
		}
		names[filepath.Base(f.Path)] = true
	}
	if !names["hello.txt"] || !names["nested.txt"] {
		t.Fatalf("expected hello.txt and nested.txt, got %v", names)
	}
}

func TestForgetDryRun(t *testing.T) {
	c, fixtures := newTestRepo(t)
	ctx := context.Background()
	// A second snapshot so keep_last:1 would forget the first.
	if _, _, err := c.Backup(ctx, []string{fixtures}, nil, "testhost", nil, BackupHooks{}); err != nil {
		t.Fatal(err)
	}
	rm, err := c.ForgetDryRun(ctx, config.Retention{Last: 1})
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if len(rm) != 1 {
		t.Fatalf("expected 1 snapshot to be forgotten, got %d", len(rm))
	}
	// Dry-run must NOT have deleted anything.
	all, _ := c.Snapshots(ctx)
	if len(all) != 2 {
		t.Fatalf("dry-run deleted snapshots! now have %d", len(all))
	}
}

func TestStatsModes(t *testing.T) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}

	// Build a repo with a large, highly-compressible fixture to robustly test both modes.
	// 4 MiB of zeros will compress to a few KB, so restore-size (logical) >> raw-data (stored).
	repoDir := t.TempDir()
	fixtures := t.TempDir()
	if err := os.WriteFile(filepath.Join(fixtures, "big.dat"), bytes.Repeat([]byte{0}, 4<<20), 0o644); err != nil {
		t.Fatal(err)
	}

	c := New("restic", config.Repo{Repository: repoDir, Password: "test"})
	ctx := context.Background()
	if err := c.EnsureInit(ctx); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, _, err := c.Backup(ctx, []string{fixtures}, nil, "testhost", nil, BackupHooks{}); err != nil {
		t.Fatalf("backup: %v", err)
	}

	// Get stats in both modes and verify restore-size exceeds raw-data due to decompression.
	stored, err := c.StatsMode(ctx, "raw-data")
	if err != nil {
		t.Fatalf("raw-data: %v", err)
	}
	logical, err := c.StatsMode(ctx, "restore-size")
	if err != nil {
		t.Fatalf("restore-size: %v", err)
	}

	// Logical (restore-size) is >= deduplicated stored size.
	// With 4 MiB of zeros, logical ~4 MiB while stored << 1 MiB after compression.
	if logical.TotalSize < stored.TotalSize {
		t.Fatalf("logical %d < stored %d; modes may not be working correctly", logical.TotalSize, stored.TotalSize)
	}
}

func TestDiff(t *testing.T) {
	c, fixtures := newTestRepo(t)
	ctx := context.Background()
	first, _ := c.Snapshots(ctx)
	// add a file and back up again
	if err := os.WriteFile(filepath.Join(fixtures, "added.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Backup(ctx, []string{fixtures}, nil, "testhost", nil, BackupHooks{}); err != nil {
		t.Fatal(err)
	}
	all, _ := c.Snapshots(ctx)
	// newest first? use the two distinct ids
	var a, b string
	a = first[0].ShortID
	for _, s := range all {
		if s.ShortID != a {
			b = s.ShortID
			break
		}
	}
	d, err := c.Diff(ctx, a, b)
	if err != nil {
		t.Fatalf("diff: %v", err)
	}
	if d.Added < 1 {
		t.Fatalf("expected >=1 added, got %+v", d)
	}
	var sawAdded bool
	for _, ch := range d.Changes {
		if strings.Contains(ch.Path, "added.txt") && ch.Modifier == "+" {
			sawAdded = true
		}
	}
	if !sawAdded {
		t.Fatalf("added.txt not in changes: %+v", d.Changes)
	}
}

func TestForgetDryRunEmptyRepo(t *testing.T) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	repoDir := t.TempDir()
	c := New("restic", config.Repo{Repository: repoDir, Password: "test"})
	ctx := context.Background()
	if err := c.EnsureInit(ctx); err != nil {
		t.Fatalf("init: %v", err)
	}
	// forget --dry-run --json on a repo with no snapshots emits empty output;
	// that must be treated as "nothing to forget", not a parse error.
	rm, err := c.ForgetDryRun(ctx, config.Retention{Last: 1})
	if err != nil {
		t.Fatalf("empty-repo dry-run errored: %v", err)
	}
	if len(rm) != 0 {
		t.Fatalf("expected 0 snapshots, got %d", len(rm))
	}
}

// TestBackupUnreadableFileIsWarning: restic exits 3 when a file cannot be
// read; the snapshot still exists, so Backup must return it with a warning
// and no error.
func TestBackupUnreadableFileIsWarning(t *testing.T) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	if os.Geteuid() == 0 {
		t.Skip("root can read chmod 000 files")
	}
	ctx := context.Background()
	cl := New("restic", config.Repo{Repository: t.TempDir(), Password: "test"})
	if err := cl.EnsureInit(ctx); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "ok.txt"), []byte("fine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "locked.txt"), []byte("secret"), 0o000); err != nil {
		t.Fatal(err)
	}

	res, _, err := cl.Backup(ctx, []string{src}, nil, "h", nil, BackupHooks{})
	if err != nil {
		t.Fatalf("exit 3 must not be an error: %v", err)
	}
	if res == nil || res.SnapshotID == "" {
		t.Fatalf("no snapshot in result: %+v", res)
	}
	if res.WarningCount != 1 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "locked.txt") {
		t.Fatalf("warnings = %d %q, want one naming locked.txt", res.WarningCount, res.Warnings)
	}
}

func TestBackupWrongPasswordMessage(t *testing.T) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	ctx := context.Background()
	dir := t.TempDir()
	if err := New("restic", config.Repo{Repository: dir, Password: "right"}).EnsureInit(ctx); err != nil {
		t.Fatal(err)
	}
	bad := New("restic", config.Repo{Repository: dir, Password: "wrong"})
	_, _, err := bad.Backup(ctx, []string{t.TempDir()}, nil, "h", nil, BackupHooks{})
	if err == nil || !strings.Contains(err.Error(), "wrong repository password") {
		t.Fatalf("err = %v, want it to mention wrong repository password", err)
	}
}

// TestPerHostRetentionAndCopyFilter: host "vm" has its own policy (keep 2),
// "desk" falls back to the default (keep 1); the copy filter mirrors only desk.
func TestPerHostRetentionAndCopyFilter(t *testing.T) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	ctx := context.Background()
	hotRepo := config.Repo{Repository: t.TempDir(), Password: "test"}
	hot := New("restic", hotRepo)
	if err := hot.EnsureInit(ctx); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	for i := 0; i < 3; i++ {
		if err := os.WriteFile(filepath.Join(src, "f.txt"), []byte{byte('a' + i)}, 0o644); err != nil {
			t.Fatal(err)
		}
		for _, h := range []string{"vm", "desk"} {
			if _, _, err := hot.Backup(ctx, []string{src}, nil, h, nil, BackupHooks{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	policy := config.Retention{Last: 1, Hosts: map[string]config.Retention{"vm": {Last: 2}}}
	count := func(c *Client) map[string]int {
		snaps, err := c.Snapshots(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n := map[string]int{}
		for _, s := range snaps {
			n[s.Hostname]++
		}
		return n
	}

	rm, err := hot.ForgetDryRun(ctx, policy)
	if err != nil {
		t.Fatal(err)
	}
	if len(rm) != 3 { // vm loses 1, desk loses 2
		t.Fatalf("dry-run would forget %d, want 3", len(rm))
	}

	// Copy only desk into a second repo, before retention touches hot.
	cold := New("restic", config.Repo{Repository: t.TempDir(), Password: "test"})
	if err := cold.EnsureInit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := cold.CopyFrom(ctx, hotRepo, []string{"desk"}, StreamHooks{}); err != nil {
		t.Fatal(err)
	}
	if got := count(cold); got["vm"] != 0 || got["desk"] != 3 {
		t.Fatalf("cold after filtered copy = %v, want only desk x3", got)
	}

	if _, err := hot.ForgetPrune(ctx, policy, StreamHooks{}); err != nil {
		t.Fatal(err)
	}
	if got := count(hot); got["vm"] != 2 || got["desk"] != 1 {
		t.Fatalf("hot after retention = %v, want vm:2 desk:1", got)
	}

	// A policy with no keep rules must not delete anything.
	if _, err := hot.ForgetPrune(ctx, config.Retention{}, StreamHooks{}); err != nil {
		t.Fatal(err)
	}
	if got := count(hot); got["vm"] != 2 || got["desk"] != 1 {
		t.Fatalf("empty policy deleted snapshots: %v", got)
	}
}

// A folder set's path list may change. With host,paths grouping that starts a
// new group and the old one never expires; grouped by host only it does.
func TestForgetGroupsFolderSetsByHost(t *testing.T) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	ctx := context.Background()
	repo := config.Repo{Repository: t.TempDir(), Password: "test"}
	cl := New("restic", repo)
	if err := cl.EnsureInit(ctx); err != nil {
		t.Fatal(err)
	}
	a, b := t.TempDir(), t.TempDir()
	for _, d := range []string{a, b} {
		if err := os.WriteFile(filepath.Join(d, "f.txt"), []byte(d), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range []string{"set", "pc"} {
		if _, _, err := cl.Backup(ctx, []string{a}, nil, h, nil, BackupHooks{}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := cl.Backup(ctx, []string{a, b}, nil, h, nil, BackupHooks{}); err != nil {
			t.Fatal(err)
		}
	}
	policy := config.Retention{Last: 1}

	rm, err := New("restic", repo).ForgetDryRun(ctx, policy)
	if err != nil {
		t.Fatal(err)
	}
	if len(rm) != 0 {
		t.Fatalf("host,paths grouping would forget %d, want 0 (each path list is its own group)", len(rm))
	}

	grouped := New("restic", repo).WithGroupByHost([]string{"set"})
	rm, err = grouped.ForgetDryRun(ctx, policy)
	if err != nil {
		t.Fatal(err)
	}
	if len(rm) != 1 || rm[0].Hostname != "set" {
		t.Fatalf("dry run = %+v, want exactly the older snapshot of set", rm)
	}
	if _, err := grouped.ForgetPrune(ctx, policy, StreamHooks{}); err != nil {
		t.Fatal(err)
	}
	snaps, err := cl.Snapshots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, s := range snaps {
		n[s.Hostname]++
	}
	if n["set"] != 1 || n["pc"] != 2 {
		t.Fatalf("after retention = %v, want set:1 pc:2", n)
	}
}

// An existing repository is adopted as it is: InitLike reports that it was
// already there, leaves its snapshots alone, and a copy into it still works
// although its chunker parameters differ from the hot repository's.
func TestInitLikeAdoptsExistingRepo(t *testing.T) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	ctx := context.Background()
	hotRepo := config.Repo{Repository: t.TempDir(), Password: "hot"}
	hot := New("restic", hotRepo)
	if err := hot.EnsureInit(ctx); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "f.txt"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := hot.Backup(ctx, []string{src}, nil, "desk", nil, BackupHooks{}); err != nil {
		t.Fatal(err)
	}
	adopted := New("restic", config.Repo{Repository: t.TempDir(), Password: "box"})
	if err := adopted.EnsureInit(ctx); err != nil { // made elsewhere, with its own chunker parameters
		t.Fatal(err)
	}
	if _, _, err := adopted.Backup(ctx, []string{src}, nil, "truenas", nil, BackupHooks{}); err != nil {
		t.Fatal(err)
	}

	created, err := adopted.InitLike(ctx, &hotRepo)
	if err != nil || created {
		t.Fatalf("InitLike on an existing repo = created %v, err %v; want false, nil", created, err)
	}
	if _, err := adopted.CopyFrom(ctx, hotRepo, nil, StreamHooks{}); err != nil {
		t.Fatalf("mirroring into an adopted repository must work: %v", err)
	}
	snaps, err := adopted.Snapshots(ctx)
	if err != nil || len(snaps) != 2 {
		t.Fatalf("snapshots = %d, %v; want the adopted one plus the copy", len(snaps), err)
	}

	fresh := New("restic", config.Repo{Repository: filepath.Join(t.TempDir(), "new"), Password: "x"})
	if created, err := fresh.InitLike(ctx, &hotRepo); err != nil || !created {
		t.Fatalf("InitLike on an empty folder = created %v, err %v; want true, nil", created, err)
	}
}
