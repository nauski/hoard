package scheduler

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// folderSched returns a scheduler over an initialised (empty) hot repository
// and one initialised local repository per id standing in for an offsite
// storage (id "a" has the label "A storage"), plus those repositories by id.
// The source root is "/", so any temp dir can be a folder-set path.
func folderSched(t *testing.T, ids ...string) (*Scheduler, map[string]*restic.Client) {
	t.Helper()
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	ctx := context.Background()
	c := &config.Config{Hot: config.Repo{Repository: t.TempDir(), Password: "test"}, SourceRoot: "/"}
	if err := restic.New("restic", c.Hot).EnsureInit(ctx); err != nil {
		t.Fatal(err)
	}
	repos := map[string]*restic.Client{}
	for _, id := range ids {
		r := config.Repo{Repository: t.TempDir(), Password: "test"}
		repos[id] = restic.New("restic", r)
		if err := repos[id].EnsureInit(ctx); err != nil {
			t.Fatal(err)
		}
		c.Offsite = append(c.Offsite, config.Offsite{ID: id, Label: strings.ToUpper(id) + " storage", Repo: r})
	}
	st, _ := state.Load("")
	return New(config.NewStore(c, ""), "restic", st, slog.New(slog.NewTextHandler(io.Discard, nil))), repos
}

// srcDir returns a fresh directory holding one small file.
func srcDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "f.txt"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRefreshFoldersReadsFirstStorageThatHasSnapshots(t *testing.T) {
	ctx := context.Background()
	s, repos := folderSched(t, "a", "b")
	s.cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "nas", Storages: []string{"a", "b"}}}
	})
	src := srcDir(t)

	s.RefreshFolders(ctx)
	if _, ok := s.store.Snapshot().Clients["nas"]; ok {
		t.Fatal("row for a set without any snapshot")
	}

	// Only the second storage has a snapshot: the row comes from there.
	if _, _, err := repos["b"].Backup(ctx, []string{src}, nil, "nas", nil, restic.BackupHooks{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repos["b"].Backup(ctx, []string{src}, nil, "someone-else", nil, restic.BackupHooks{}); err != nil {
		t.Fatal(err)
	}
	s.RefreshFolders(ctx)
	row := s.store.Snapshot().Clients["nas"]
	if row.Storage != "b" || row.SnapshotID == "" || row.Size == 0 || row.LastSnapshot.IsZero() || !slices.Contains(row.Paths, src) {
		t.Fatalf("row = %+v, want it read from b", row)
	}
	if _, o, ok := s.FolderRepo("nas"); !ok || o.ID != "b" {
		t.Fatalf("FolderRepo = %q, %v; want b", o.ID, ok)
	}

	// Once the first listed storage has one too, it wins.
	if _, _, err := repos["a"].Backup(ctx, []string{src}, nil, "nas", nil, restic.BackupHooks{}); err != nil {
		t.Fatal(err)
	}
	s.RefreshFolders(ctx)
	if row := s.store.Snapshot().Clients["nas"]; row.Storage != "a" {
		t.Fatalf("row = %+v, want it read from a", row)
	}
	if _, o, ok := s.FolderRepo("nas"); !ok || o.ID != "a" {
		t.Fatalf("FolderRepo = %q, %v; want a", o.ID, ok)
	}
	if _, _, ok := s.FolderRepo("someone-else"); ok {
		t.Fatal("FolderRepo answered for a host that is not a folder set")
	}
}

func TestFolderRepoFallsBackToFirstStorage(t *testing.T) {
	s, _ := folderSched(t, "a", "b")
	s.cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "nas", Storages: []string{"b", "a"}}, {Name: "off"}}
	})
	if _, o, ok := s.FolderRepo("nas"); !ok || o.ID != "b" {
		t.Fatalf("no row yet: FolderRepo = %q, %v; want the first listed storage b", o.ID, ok)
	}
	if _, _, ok := s.FolderRepo("off"); ok {
		t.Fatal("a set without storages has no repository")
	}
}

func TestRefreshClientsKeepsFolderRowsAndMarksThemStale(t *testing.T) {
	ctx := context.Background()
	s, repos := folderSched(t, "a")
	note := &recordingNotifier{}
	s.SetNotifier(note)
	s.cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "nas", Storages: []string{"a"}}}
		c.Alert.OnStale = true
	})
	if _, _, err := repos["a"].Backup(ctx, []string{srcDir(t)}, nil, "nas", nil, restic.BackupHooks{}); err != nil {
		t.Fatal(err)
	}
	s.RefreshFolders(ctx)

	// The per-minute refresh reads hot repositories only; the row must survive it.
	s.RefreshClients(ctx)
	if row, ok := s.store.Snapshot().Clients["nas"]; !ok || row.Stale || row.Storage != "a" {
		t.Fatalf("row after RefreshClients = %+v (present %v)", row, ok)
	}

	// Past its stale window: flagged, and alerted exactly once.
	s.cfg.Update(func(c *config.Config) {
		c.Schedule.StaleAfterHosts = map[string]config.Duration{"nas": config.Duration(time.Nanosecond)}
	})
	s.RefreshClients(ctx)
	s.RefreshClients(ctx)
	if row := s.store.Snapshot().Clients["nas"]; !row.Stale {
		t.Fatalf("row not stale: %+v", row)
	}
	if note.count() != 1 || !strings.Contains(note.calls[0], "nas") {
		t.Fatalf("alerts = %v, want exactly one naming nas", note.calls)
	}

	// A set removed from the config loses its row at the next refresh.
	s.cfg.Update(func(c *config.Config) { c.ServerFolders = nil })
	s.RefreshClients(ctx)
	if _, ok := s.store.Snapshot().Clients["nas"]; ok {
		t.Fatal("row of a removed set is still there")
	}
}

func TestRefreshFoldersKeepsRowWhenStorageUnreachable(t *testing.T) {
	ctx := context.Background()
	s, repos := folderSched(t, "a")
	s.cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "nas", Storages: []string{"a"}}}
	})
	if _, _, err := repos["a"].Backup(ctx, []string{srcDir(t)}, nil, "nas", nil, restic.BackupHooks{}); err != nil {
		t.Fatal(err)
	}
	s.RefreshFolders(ctx)
	want := s.store.Snapshot().Clients["nas"]

	s.cfg.Update(func(c *config.Config) {
		off := slices.Clone(c.Offsite)
		off[0].Repository = filepath.Join(t.TempDir(), "missing")
		c.Offsite = off
	})
	s.RefreshFolders(ctx)
	if got := s.store.Snapshot().Clients["nas"]; got.SnapshotID != want.SnapshotID || got.Storage != "a" {
		t.Fatalf("row after an unreachable storage = %+v, want it unchanged", got)
	}
}

func TestDeleteFolderSnapshotOnlyTouchesItsOwnVersions(t *testing.T) {
	ctx := context.Background()
	s, repos := folderSched(t, "a")
	s.cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "nas", Storages: []string{"a"}}}
	})
	src := srcDir(t)
	for _, h := range []string{"nas", "nas", "other"} {
		if _, _, err := repos["a"].Backup(ctx, []string{src}, nil, h, nil, restic.BackupHooks{}); err != nil {
			t.Fatal(err)
		}
	}
	other := hostSnaps(t, repos["a"], "other")[0]
	if err := s.DeleteFolderSnapshot(ctx, "nas", other.ShortID); err == nil {
		t.Fatal("deleted another host's snapshot through the folder set")
	}
	if len(hostSnaps(t, repos["a"], "other")) != 1 {
		t.Fatal("the other host's snapshot is gone")
	}
	if err := s.DeleteFolderSnapshot(ctx, "client", other.ShortID); err == nil {
		t.Fatal("a host that is not a folder set was accepted")
	}

	mine := hostSnaps(t, repos["a"], "nas")
	if err := s.DeleteFolderSnapshot(ctx, "nas", mine[0].ShortID); err != nil {
		t.Fatal(err)
	}
	left := hostSnaps(t, repos["a"], "nas")
	if len(left) != 1 || left[0].ID != mine[1].ID {
		t.Fatalf("versions left = %+v, want only %s", left, mine[1].ShortID)
	}
	if r := s.store.Snapshot().LastByJob["delete-version"]; !r.OK || !strings.Contains(r.Message, "A storage") {
		t.Fatalf("job = %+v", r)
	}
	if row := s.store.Snapshot().Clients["nas"]; row.SnapshotID != mine[1].ShortID {
		t.Fatalf("freshness row not refreshed after the delete: %+v", row)
	}
	if s.Running() != "" {
		t.Fatal("job lock left behind")
	}
}

func TestPurgeFolderPathInVersion(t *testing.T) {
	ctx := context.Background()
	s, repos := folderSched(t, "a")
	s.cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "nas", Storages: []string{"a"}}}
	})
	src := srcDir(t) // holds f.txt
	if err := os.WriteFile(filepath.Join(src, "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repos["a"].Backup(ctx, []string{src}, nil, "nas", nil, restic.BackupHooks{}); err != nil {
		t.Fatal(err)
	}
	id := hostSnaps(t, repos["a"], "nas")[0].ShortID
	if err := s.PurgeFolderPathInVersion(ctx, "nas", id, filepath.Join(src, "f.txt")); err != nil {
		t.Fatal(err)
	}
	snaps := hostSnaps(t, repos["a"], "nas")
	if len(snaps) != 1 {
		t.Fatalf("snapshots after the rewrite = %d, want 1", len(snaps))
	}
	files, err := repos["a"].ListFiles(ctx, snaps[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	if !slices.Equal(names, []string{"keep.txt"}) {
		t.Fatalf("files in the version = %v, want only keep.txt", names)
	}
	if r := s.store.Snapshot().LastByJob["purge"]; !r.OK {
		t.Fatalf("job = %+v", r)
	}
}

func TestFolderSnapshotResolution(t *testing.T) {
	ctx := context.Background()
	_, repos := folderSched(t, "a")
	src := srcDir(t)
	for i := 0; i < 40; i++ { // enough ids that some one-character prefix is shared
		if _, _, err := repos["a"].Backup(ctx, []string{src}, nil, "nas", nil, restic.BackupHooks{}); err != nil {
			t.Fatal(err)
		}
	}
	snaps := hostSnaps(t, repos["a"], "nas")
	count := map[string]int{}
	for _, sn := range snaps {
		count[sn.ID[:1]]++
	}
	var amb string
	for p, n := range count {
		if n > 1 {
			amb = p
		}
	}
	if amb == "" {
		t.Skip("no shared one-character prefix")
	}
	if _, err := folderSnapshot(ctx, repos["a"], "nas", amb); err == nil || !strings.Contains(err.Error(), fmt.Sprint(count[amb])) {
		t.Fatalf("ambiguous prefix: err = %v, want one naming %d matches", err, count[amb])
	}
	if sn, err := folderSnapshot(ctx, repos["a"], "nas", snaps[0].ID); err != nil || sn.ID != snaps[0].ID {
		t.Fatalf("full id: %v", err)
	}
	if _, err := folderSnapshot(ctx, repos["a"], "nas", ""); err == nil {
		t.Fatal("empty id accepted")
	}
}
