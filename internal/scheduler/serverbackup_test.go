package scheduler

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// addSet adds folder set name over a fresh directory holding n files and
// returns that directory.
func addSet(t *testing.T, s *Scheduler, name string, n int, storages ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), []byte(fmt.Sprint(i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s.cfg.Update(func(c *config.Config) {
		c.ServerFolders = append(slices.Clone(c.ServerFolders),
			config.ServerFolders{Name: name, Paths: []string{dir}, Storages: storages})
	})
	return dir
}

// hostSnaps returns repo's snapshots of host.
func hostSnaps(t *testing.T, repo *restic.Client, host string) []restic.Snapshot {
	t.Helper()
	all, err := repo.Snapshots(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []restic.Snapshot
	for _, sn := range all {
		if sn.Hostname == host {
			out = append(out, sn)
		}
	}
	return out
}

func TestServerBackupRunsEachStorageInOrder(t *testing.T) {
	s, repos := folderSched(t, "a", "b")
	dir := addSet(t, s, "nas", 3, "b", "a") // b is listed first
	s.ServerBackup(context.Background(), "nas")

	for _, id := range []string{"a", "b"} {
		snaps := hostSnaps(t, repos[id], "nas")
		if len(snaps) != 1 || !slices.Contains(snaps[0].Paths, dir) {
			t.Fatalf("storage %s: snapshots of nas = %+v", id, snaps)
		}
	}
	view := s.store.Snapshot()
	ra, rb := view.LastByJob["server-backup:nas@a"], view.LastByJob["server-backup:nas@b"]
	if !ra.OK || !rb.OK || !strings.HasPrefix(rb.Message, "backed up to B storage · ") || !strings.HasSuffix(rb.Message, " added") {
		t.Fatalf("results: a = %+v, b = %+v", ra, rb)
	}
	var order []string
	for _, h := range view.History {
		if h.Job == "server-backup:nas" {
			order = append(order, h.Target)
		}
	}
	if !slices.Equal(order, []string{"b", "a"}) {
		t.Fatalf("storage order = %v, want [b a]", order)
	}
	if row := view.Clients["nas"]; row.Storage != "b" || row.SnapshotID == "" {
		t.Fatalf("freshness row = %+v, want it read from the first listed storage b", row)
	}
	if s.Running() != "" || s.ServerJob() != nil {
		t.Fatal("job lock or live view left behind")
	}
}

func TestServerBackupContinuesAfterOneStorageFailsAndAlertsAtThreshold(t *testing.T) {
	s, repos := folderSched(t, "a", "b")
	note := &recordingNotifier{}
	s.SetNotifier(note)
	addSet(t, s, "nas", 2, "a", "b")
	s.cfg.Update(func(c *config.Config) {
		off := slices.Clone(c.Offsite)
		off[0].Repository = filepath.Join(t.TempDir(), "missing") // storage a is broken
		c.Offsite = off
		c.Alert = config.Alert{OnFailure: true, FailureThreshold: 2}
	})

	s.ServerBackup(context.Background(), "nas")
	last := s.store.Snapshot().LastByJob
	if last["server-backup:nas@a"].OK || last["server-backup:nas@a"].Message == "" || !last["server-backup:nas@b"].OK {
		t.Fatalf("a = %+v, b = %+v", last["server-backup:nas@a"], last["server-backup:nas@b"])
	}
	if len(hostSnaps(t, repos["b"], "nas")) != 1 {
		t.Fatal("storage b did not get its backup after a failed")
	}
	if note.count() != 0 {
		t.Fatalf("alerted below the threshold: %v", note.calls)
	}

	s.ServerBackup(context.Background(), "nas")
	if note.count() != 1 || !strings.Contains(note.calls[0], "nas") || !strings.Contains(note.calls[0], "A storage") {
		t.Fatalf("alerts = %v, want one naming nas and A storage", note.calls)
	}
	s.ServerBackup(context.Background(), "nas")
	if note.count() != 1 {
		t.Fatalf("alerted again above the threshold: %v", note.calls)
	}
	if o := s.store.OutcomeFor("server-backup:nas@a"); o.ConsecutiveFailures != 3 {
		t.Fatalf("outcome for a = %+v, want 3 consecutive failures", o)
	}
	if o := s.store.OutcomeFor("server-backup:nas@b"); !o.OK || o.ConsecutiveFailures != 0 {
		t.Fatalf("outcome for b = %+v", o)
	}
}

// restic exit code 3 (a file could not be read): the snapshot exists, the
// result is OK and carries the count.
func TestServerBackupUnreadableFileIsAWarning(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read chmod 000 files")
	}
	s, repos := folderSched(t, "a")
	dir := addSet(t, s, "nas", 2, "a")
	if err := os.WriteFile(filepath.Join(dir, "locked"), []byte("secret"), 0o000); err != nil {
		t.Fatal(err)
	}
	s.ServerBackup(context.Background(), "nas")
	r := s.store.Snapshot().LastByJob["server-backup:nas@a"]
	if !r.OK || !strings.Contains(r.Message, "warning: 1 files could not be read") {
		t.Fatalf("result = %+v, want OK with a warning count", r)
	}
	if len(hostSnaps(t, repos["a"], "nas")) != 1 {
		t.Fatal("no snapshot")
	}
}

// The arguments restic gets: host = set name, parent picked by host, the
// set's excludes plus hoard's own data, the storage's upload limit.
func TestServerBackupArguments(t *testing.T) {
	s, lines := fakeRestic(t, "a")
	s.cfg.Update(func(c *config.Config) {
		c.SourceRoot = "/"
		off := slices.Clone(c.Offsite)
		off[0].LimitUploadKiBps = 500
		c.Offsite = off
		c.ServerFolders = []config.ServerFolders{{Name: "set", Paths: []string{"/"}, Excludes: []string{"*.tmp"}, Storages: []string{"a"}}}
	})
	s.ServerBackup(context.Background(), "set")
	var call string
	for _, l := range lines() {
		if strings.HasPrefix(l, "/a ") && strings.Contains(l, " backup ") {
			call = l
		}
	}
	for _, want := range []string{" --limit-upload 500 ", " --host set ", " --group-by host ", " --exclude *.tmp ", " --exclude /hot ", " --exclude /repos "} {
		if !strings.Contains(call, want) {
			t.Errorf("backup call %q lacks %q", call, want)
		}
	}
	if !strings.HasSuffix(call, " /") {
		t.Errorf("backup call %q does not end with the path", call)
	}
	// The stand-in prints no summary: that is a failure, not a silent success.
	if r := s.store.Snapshot().LastByJob["server-backup:set@a"]; r.OK {
		t.Fatalf("a backup without a summary was recorded as OK: %+v", r)
	}
}

func TestServerBackupHoldsPreviousSnapshotOnMassDeletion(t *testing.T) {
	s, repos := folderSched(t, "a")
	note := &recordingNotifier{}
	s.SetNotifier(note)
	s.cfg.Update(func(c *config.Config) { c.Anomaly = config.Anomaly{Percent: 50} })
	dir := addSet(t, s, "nas", 10, "a")
	ctx := context.Background()

	s.ServerBackup(ctx, "nas")
	if a := s.store.Snapshot().Clients["nas"].Anomaly; a != nil {
		t.Fatalf("anomaly on the first backup: %+v", a)
	}
	// One file stays: a run without any file is a failure whose empty snapshot
	// is removed (see TestServerBackupRemovesTheEmptySnapshot).
	for i := 1; i < 10; i++ {
		if err := os.Remove(filepath.Join(dir, fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	s.ServerBackup(ctx, "nas")

	a := s.store.Snapshot().Clients["nas"].Anomaly
	if a == nil || !a.Held || a.FilesBefore != 10 || a.FilesAfter != 1 {
		t.Fatalf("anomaly = %+v, want held, 10 -> 1 files", a)
	}
	held := slices.ContainsFunc(hostSnaps(t, repos["a"], "nas"), func(sn restic.Snapshot) bool {
		return sn.ShortID == a.PrevID && slices.Contains(sn.Tags, restic.TagHold)
	})
	if !held {
		t.Fatal("the snapshot before the deletion does not carry the hold tag in the offsite repository")
	}
	if note.count() != 1 || !strings.Contains(note.calls[0], "files vanished") {
		t.Fatalf("alerts = %v", note.calls)
	}
	// The row survives the per-minute refresh with its anomaly.
	s.RefreshClients(ctx)
	if got := s.store.Snapshot().Clients["nas"].Anomaly; got == nil || got.PrevID != a.PrevID {
		t.Fatalf("anomaly lost on refresh: %+v", got)
	}
	// The folder stays as it is: the deletion is not reported again on the next run.
	s.ServerBackup(ctx, "nas")
	if note.count() != 1 {
		t.Fatalf("the same deletion was alerted again: %v", note.calls)
	}
	if got := s.store.Snapshot().Clients["nas"].Anomaly; got == nil || got.PrevID != a.PrevID || !got.Held {
		t.Fatalf("anomaly after another run = %+v, want it unchanged", got)
	}
}

func TestServerBackupWaitsForARunningJob(t *testing.T) {
	old := acquirePoll
	acquirePoll = 10 * time.Millisecond
	defer func() { acquirePoll = old }()

	s, repos := folderSched(t, "a")
	addSet(t, s, "nas", 1, "a")
	if !s.acquire("mirror") { // another job holds the lock
		t.Fatal("could not take the lock")
	}
	done := make(chan struct{})
	go func() { s.ServerBackup(context.Background(), "nas"); close(done) }()

	time.Sleep(150 * time.Millisecond)
	if _, ran := s.store.Snapshot().LastByJob["server-backup:nas@a"]; ran || s.Running() != "mirror" {
		t.Fatal("the backup ran while another job held the lock")
	}
	s.release()
	pollUntil(t, 30*time.Second, 20*time.Millisecond, func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
	if !s.store.Snapshot().LastByJob["server-backup:nas@a"].OK || len(hostSnaps(t, repos["a"], "nas")) != 1 {
		t.Fatal("the waiting backup did not run after the lock was released")
	}
}

func TestAcquireWaitGivesUpWhenContextEnds(t *testing.T) {
	old := acquirePoll
	acquirePoll = 10 * time.Millisecond
	defer func() { acquirePoll = old }()
	s, _ := fakeRestic(t, "a")
	s.acquire("mirror")
	s.enqueue("server-backup:x", "x", time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if s.acquireWait(ctx, "server-backup:x") {
		t.Fatal("got the lock although another job holds it")
	}
	if s.Running() != "mirror" {
		t.Fatalf("running = %q", s.Running())
	}
	if len(s.Waiting()) != 0 {
		t.Fatalf("still waiting after the context ended: %+v", s.Waiting())
	}
}

// Two sets due at the same minute both run, one after the other in config
// order; a set without storages is off.
func TestDueServerFoldersBothRun(t *testing.T) {
	s, repos := folderSched(t, "a")
	addSet(t, s, "x", 1, "a")
	addSet(t, s, "later", 1, "a")
	addSet(t, s, "y", 1, "a")
	addSet(t, s, "off", 1)
	s.cfg.Update(func(c *config.Config) {
		sets := slices.Clone(c.ServerFolders)
		for i, hhmm := range []string{"04:30", "05:00", "04:30", "04:30"} {
			sets[i].Schedule = hhmm
		}
		c.ServerFolders = sets
	})
	due := dueServerFolders(s.cfg.Load(), "04:30")
	if !slices.Equal(due, []string{"x", "y"}) {
		t.Fatalf("due = %v, want [x y]", due)
	}
	for _, name := range due { // what the loop's goroutine does
		s.ServerBackup(context.Background(), name)
	}
	var order []string
	for _, h := range s.store.Snapshot().History {
		order = append(order, h.Job)
	}
	if !slices.Equal(order, []string{"server-backup:x", "server-backup:y"}) {
		t.Fatalf("jobs run = %v", order)
	}
	if len(hostSnaps(t, repos["a"], "x")) != 1 || len(hostSnaps(t, repos["a"], "y")) != 1 {
		t.Fatal("a due set has no snapshot")
	}
}

// A folder that is gone (dataset not mounted) fails the run; restic alone
// would write a snapshot without it.
func TestServerBackupFailsWhenAFolderIsMissing(t *testing.T) {
	s, repos := folderSched(t, "a")
	dir := addSet(t, s, "nas", 2, "a")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	s.ServerBackup(context.Background(), "nas")
	r := s.store.Snapshot().LastByJob["server-backup:nas@a"]
	if r.OK || !strings.Contains(r.Message, "does not exist") {
		t.Fatalf("result = %+v, want a failure naming the missing folder", r)
	}
	if len(hostSnaps(t, repos["a"], "nas")) != 0 {
		t.Fatal("a snapshot was written although a folder was missing")
	}
}

func TestServerBackupCancelStopsTheRun(t *testing.T) {
	s, repos := folderSched(t, "a", "b")
	addSet(t, s, "nas", 1, "a", "b")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancelled before the first storage: nothing may be written
	s.ServerBackup(ctx, "nas")
	last := s.store.Snapshot().LastByJob
	if r := last["server-backup:nas@a"]; r.OK || r.Message != "cancelled" {
		t.Fatalf("a = %+v, want cancelled", r)
	}
	if _, ran := last["server-backup:nas@b"]; ran {
		t.Fatal("the next storage ran after a cancel")
	}
	if len(hostSnaps(t, repos["a"], "nas"))+len(hostSnaps(t, repos["b"], "nas")) != 0 {
		t.Fatal("a snapshot was written after a cancel")
	}
}

func TestServerBackupOfUnknownOrOffSetDoesNothing(t *testing.T) {
	s, _ := folderSched(t, "a")
	addSet(t, s, "off", 1)
	s.ServerBackup(context.Background(), "off")
	s.ServerBackup(context.Background(), "nope")
	if n := len(s.store.Snapshot().History); n != 0 || s.Running() != "" {
		t.Fatalf("history has %d entries, running = %q", n, s.Running())
	}
}

// restic exits 0 when the folders hold no files (the mountpoint of a dataset
// that is not mounted). That run backed up nothing: it is a failure, and its
// empty snapshot must not make the row look fresh.
func TestServerBackupWithNoFilesIsAFailure(t *testing.T) {
	s, _ := folderSched(t, "a")
	dir := addSet(t, s, "nas", 2, "a")
	ctx := context.Background()
	s.ServerBackup(ctx, "nas")
	good := s.store.Snapshot().Clients["nas"]
	if good.SnapshotID == "" {
		t.Fatal("no row after the first backup")
	}
	for i := 0; i < 2; i++ {
		if err := os.Remove(filepath.Join(dir, fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}

	s.ServerBackup(ctx, "nas")
	r := s.store.Snapshot().LastByJob["server-backup:nas@a"]
	if r.OK || !strings.Contains(r.Message, "no files found under the selected folders") || !strings.Contains(r.Message, "A storage") {
		t.Fatalf("result = %+v, want a failure saying no files were found, naming the storage", r)
	}
	if o := s.store.OutcomeFor("server-backup:nas@a"); o.OK || o.ConsecutiveFailures != 1 {
		t.Fatalf("outcome = %+v, want one failure", o)
	}
	row := s.store.Snapshot().Clients["nas"]
	if row.SnapshotID != good.SnapshotID || !row.LastSnapshot.Equal(good.LastSnapshot) {
		t.Fatalf("row = %+v, want it still at the last backup that held files (%s)", row, good.SnapshotID)
	}
	// The hourly refresh does not pick the empty snapshot up either.
	s.RefreshFolders(ctx)
	if row := s.store.Snapshot().Clients["nas"]; row.SnapshotID != good.SnapshotID {
		t.Fatalf("row after a refresh = %+v, want %s", row, good.SnapshotID)
	}
}

// A set that never held a file has no row to show as protected.
func TestServerBackupOfEmptyFolderLeavesNoFreshRow(t *testing.T) {
	s, _ := folderSched(t, "a")
	addSet(t, s, "nas", 0, "a")
	s.ServerBackup(context.Background(), "nas")
	if r := s.store.Snapshot().LastByJob["server-backup:nas@a"]; r.OK {
		t.Fatalf("result = %+v, want a failure", r)
	}
	if row, ok := s.store.Snapshot().Clients["nas"]; ok && !row.LastSnapshot.IsZero() {
		t.Fatalf("row = %+v, want no backup time from an empty snapshot", row)
	}
}

// A saved folder that was later replaced by a symlink (even to a directory
// inside the root) fails the run: restic would store the link alone.
func TestServerBackupFailsWhenAFolderBecameASymlink(t *testing.T) {
	s, repos := folderSched(t, "a")
	dir := addSet(t, s, "nas", 2, "a")
	moved := dir + "-moved"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, dir); err != nil {
		t.Fatal(err)
	}
	s.ServerBackup(context.Background(), "nas")
	r := s.store.Snapshot().LastByJob["server-backup:nas@a"]
	if r.OK || !strings.Contains(r.Message, "symbolic link") {
		t.Fatalf("result = %+v, want a failure naming the symbolic link", r)
	}
	if len(hostSnaps(t, repos["a"], "nas")) != 0 {
		t.Fatal("a snapshot was written for a folder that is a symlink")
	}
}

// A missing folder and a run without files are alerted the first time, not
// after alert.failure_threshold failures, and not again while the cause stays
// the same, except where the threshold alert falls due anyway.
func TestServerBackupPathAndEmptyFailuresAlertAtOnce(t *testing.T) {
	s, _ := folderSched(t, "a")
	note := &recordingNotifier{}
	s.SetNotifier(note)
	s.cfg.Update(func(c *config.Config) { c.Alert = config.Alert{OnFailure: true, FailureThreshold: 3} })
	dir := addSet(t, s, "nas", 1, "a")
	ctx := context.Background()

	// No files under the folder.
	if err := os.Remove(filepath.Join(dir, "0")); err != nil {
		t.Fatal(err)
	}
	s.ServerBackup(ctx, "nas")
	if note.count() != 1 || !strings.Contains(note.calls[0], "nas") || !strings.Contains(note.calls[0], "no files found") {
		t.Fatalf("alerts after the first empty run = %v, want one saying no files were found", note.calls)
	}
	s.ServerBackup(ctx, "nas")
	if note.count() != 1 {
		t.Fatalf("the same cause alerted again on the next run: %v", note.calls)
	}

	// The cause changes: the folder is gone. That is told at once too.
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	s.ServerBackup(ctx, "nas") // third failure in a row: also the threshold
	if note.count() != 2 || !strings.Contains(note.calls[1], "does not exist") {
		t.Fatalf("alerts after the folder vanished = %v, want a second one naming the missing folder", note.calls)
	}
	s.ServerBackup(ctx, "nas")
	if note.count() != 2 {
		t.Fatalf("alerted again while nothing changed: %v", note.calls)
	}

	// alert.on_failure off: no alert at all.
	note2 := &recordingNotifier{}
	s.SetNotifier(note2)
	s.cfg.Update(func(c *config.Config) { c.Alert = config.Alert{FailureThreshold: 3} })
	s.store.SetOutcome("server-backup:nas@a", state.Outcome{OK: true})
	s.ServerBackup(ctx, "nas")
	if note2.count() != 0 {
		t.Fatalf("alerted although alert.on_failure is off: %v", note2.calls)
	}
}

// The threshold alert still falls due for a cause that was told at once.
func TestServerBackupImmediateAlertKeepsTheThresholdAlert(t *testing.T) {
	s, _ := folderSched(t, "a")
	note := &recordingNotifier{}
	s.SetNotifier(note)
	s.cfg.Update(func(c *config.Config) { c.Alert = config.Alert{OnFailure: true, FailureThreshold: 2} })
	dir := addSet(t, s, "nas", 1, "a")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	for want := 1; want <= 2; want++ {
		s.ServerBackup(context.Background(), "nas")
		if note.count() != want {
			t.Fatalf("run %d: alerts = %v, want %d", want, note.calls, want)
		}
	}
	s.ServerBackup(context.Background(), "nas")
	if note.count() != 2 {
		t.Fatalf("alerted above the threshold: %v", note.calls)
	}
}

// holdsIn lists the short ids of host's snapshots in repo that carry the hold tag.
func holdsIn(t *testing.T, repo *restic.Client, host string) []string {
	t.Helper()
	var ids []string
	for _, sn := range hostSnaps(t, repo, host) {
		if slices.Contains(sn.Tags, restic.TagHold) {
			ids = append(ids, sn.ShortID)
		}
	}
	return ids
}

// Two storages, and only the second finds the mass deletion: the anomaly
// names that storage, the hold is set in its repository, and review, release
// and the other reads of the set go there while the finding is open.
func TestServerBackupHoldsOnTheStorageThatFoundTheDeletion(t *testing.T) {
	s, repos := folderSched(t, "a", "b")
	s.cfg.Update(func(c *config.Config) { c.Anomaly = config.Anomaly{Percent: 50} })
	dir := addSet(t, s, "nas", 10, "b")
	ctx := context.Background()
	s.ServerBackup(ctx, "nas") // only b holds the backup with 10 files

	for i := 1; i < 10; i++ {
		if err := os.Remove(filepath.Join(dir, fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	s.cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "nas", Paths: []string{dir}, Storages: []string{"a", "b"}}}
	})
	s.ServerBackup(ctx, "nas") // a: first backup there; b: 10 -> 1 files

	row := s.store.Snapshot().Clients["nas"]
	an := row.Anomaly
	if an == nil || an.Storage != "b" || !an.Held || an.FilesBefore != 10 || an.FilesAfter != 1 {
		t.Fatalf("anomaly = %+v, want held, 10 -> 1 files, found on storage b", an)
	}
	if row.Storage != "a" {
		t.Fatalf("row = %+v, want it read from the first storage a", row)
	}
	if held := holdsIn(t, repos["b"], "nas"); !slices.Equal(held, []string{an.PrevID}) {
		t.Fatalf("held in b = %v, want [%s]", held, an.PrevID)
	}
	if held := holdsIn(t, repos["a"], "nas"); len(held) != 0 {
		t.Fatalf("held in a = %v, want none", held)
	}
	// Review (diff), browse and release reach the set through FolderRepo.
	repo, o, ok := s.FolderRepo("nas")
	if !ok || o.ID != "b" {
		t.Fatalf("FolderRepo while the finding is open = %q, %v; want b", o.ID, ok)
	}
	for _, id := range []string{an.PrevID, an.NewID} {
		if _, err := FolderSnapshot(ctx, repo, "nas", id); err != nil {
			t.Fatalf("snapshot %s of the finding is not in the repository the review reads: %v", id, err)
		}
	}
	// Dismissed: the set is read from its first storage again.
	s.store.ClearAnomaly("nas")
	if _, o, _ := s.FolderRepo("nas"); o.ID != "a" {
		t.Fatalf("FolderRepo after the dismissal = %q, want a", o.ID)
	}
}

// A hold that could not be set when the deletion was found is retried in the
// repository of the storage that found it, not in the one the row is read from.
func TestRefreshFoldersRetriesHoldOnItsStorage(t *testing.T) {
	ctx := context.Background()
	s, repos := folderSched(t, "a", "b")
	s.cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "nas", Storages: []string{"a", "b"}}}
	})
	src := srcDir(t)
	for _, id := range []string{"a", "b", "b"} {
		if _, _, err := repos[id].Backup(ctx, []string{src}, nil, "nas", nil, restic.BackupHooks{}); err != nil {
			t.Fatal(err)
		}
	}
	inB := hostSnaps(t, repos["b"], "nas")
	slices.SortFunc(inB, func(x, y restic.Snapshot) int { return x.Time.Compare(y.Time) })
	s.RefreshFolders(ctx)
	s.store.UpdateClients(func(m map[string]state.Client) {
		c := m["nas"]
		c.Anomaly = &state.Anomaly{PrevID: inB[0].ShortID, NewID: inB[1].ShortID, Storage: "b"} // the hold failed
		m["nas"] = c
	})

	s.RefreshFolders(ctx)
	row := s.store.Snapshot().Clients["nas"]
	if row.Storage != "a" || row.Anomaly == nil || !row.Anomaly.Held {
		t.Fatalf("row = %+v, anomaly = %+v; want the row from a and the hold set", row, row.Anomaly)
	}
	if held := holdsIn(t, repos["b"], "nas"); !slices.Equal(held, []string{row.Anomaly.PrevID}) {
		t.Fatalf("held in b = %v, want [%s]", held, row.Anomaly.PrevID)
	}
	if held := holdsIn(t, repos["a"], "nas"); len(held) != 0 {
		t.Fatalf("held in a = %v, want none", held)
	}
}

// wrapRestic puts a logging wrapper around the real restic for s and returns
// a func listing the calls made through it ("<args>" per line). $SWAP_ID
// replaces the snapshot id a backup reports, $FAIL_LOOKUP fails the first
// `snapshots` after a backup, $FAIL_FORGET fails every `forget`, $SHORT_ID cuts
// the reported id to 8 characters and $STRIP_SUMMARY removes the summary from
// the entries of the first `snapshots` after a backup.
func wrapRestic(t *testing.T, s *Scheduler) func() []string {
	t.Helper()
	dir := t.TempDir()
	logf, mark := filepath.Join(dir, "log"), filepath.Join(dir, "after-backup")
	script := `#!/bin/sh
echo "$*" >> ` + logf + `
case " $* " in
*" backup "*)
  : > ` + mark + `
  if [ -n "$SWAP_ID" ]; then
    restic "$@" | sed "s/\"snapshot_id\":\"[0-9a-f]*\"/\"snapshot_id\":\"$SWAP_ID\"/"
    exit 0
  fi
  if [ -n "$SHORT_ID" ]; then
    restic "$@" | sed 's/"snapshot_id":"\([0-9a-f]\{8\}\)[0-9a-f]*"/"snapshot_id":"\1"/'
    exit 0
  fi ;;
*" snapshots "*)
  if [ -f ` + mark + ` ]; then
    rm ` + mark + `
    [ -n "$FAIL_LOOKUP" ] && { echo boom >&2; exit 1; }
    if [ -n "$STRIP_SUMMARY" ]; then
      restic "$@" | sed 's/"summary":{[^}]*}/"x":1/g'
      exit 0
    fi
  fi ;;
*" forget "*) [ -n "$FAIL_FORGET" ] && { echo boom >&2; exit 1; } ;;
esac
exec restic "$@"
`
	bin := filepath.Join(dir, "restic")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s.resticBin = bin
	return func() []string {
		b, _ := os.ReadFile(logf)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

// callsOf returns the logged calls of one restic command.
func callsOf(lines []string, cmd string) []string {
	var out []string
	for _, l := range lines {
		if strings.Contains(" "+l+" ", " "+cmd+" ") {
			out = append(out, l)
		}
	}
	return out
}

// snapIDs returns the sorted full ids of repo's snapshots of host.
func snapIDs(t *testing.T, repo *restic.Client, host string) []string {
	t.Helper()
	var ids []string
	for _, sn := range hostSnaps(t, repo, host) {
		ids = append(ids, sn.ID)
	}
	slices.Sort(ids)
	return ids
}

// emptiedSet returns a scheduler (restic wrapped, mass-deletion check on)
// whose set "nas" was backed up once to storage a with 10 files and has lost
// all of them since.
func emptiedSet(t *testing.T) (*Scheduler, *restic.Client, func() []string, *recordingNotifier) {
	t.Helper()
	s, repos := folderSched(t, "a")
	lines := wrapRestic(t, s)
	note := &recordingNotifier{}
	s.SetNotifier(note)
	s.cfg.Update(func(c *config.Config) { c.Anomaly = config.Anomaly{Percent: 50} })
	dir := addSet(t, s, "nas", 10, "a")
	s.ServerBackup(context.Background(), "nas")
	for i := 0; i < 10; i++ {
		if err := os.Remove(filepath.Join(dir, fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	return s, repos["a"], lines, note
}

// The empty snapshot of a run without files is forgotten, that one alone and
// without a prune. The run is still a failure; the backup before it is the
// newest again, so there is no mass deletion to report and nothing to hold.
func TestServerBackupRemovesTheEmptySnapshot(t *testing.T) {
	s, repo, lines, note := emptiedSet(t)
	ctx := context.Background()
	if _, _, err := repo.Backup(ctx, []string{t.TempDir()}, nil, "other", nil, restic.BackupHooks{}); err != nil {
		t.Fatal(err) // another host's empty snapshot must survive
	}
	before, other := snapIDs(t, repo, "nas"), snapIDs(t, repo, "other")

	for run := 1; run <= 2; run++ { // the folders stay empty
		s.ServerBackup(ctx, "nas")
		r := s.store.Snapshot().LastByJob["server-backup:nas@a"]
		if r.OK || !strings.Contains(r.Message, "no files found under the selected folders") ||
			!strings.HasSuffix(r.Message, " · the empty backup was removed") {
			t.Fatalf("run %d: result = %+v, want a failure saying the empty backup was removed", run, r)
		}
		forgets := callsOf(lines(), "forget")
		if len(forgets) != run {
			t.Fatalf("run %d: forget calls = %v, want one per run", run, forgets)
		}
		f := strings.Fields(forgets[run-1])
		if id := f[len(f)-1]; f[len(f)-2] != "forget" || len(id) != 64 || slices.Contains(before, id) || slices.Contains(other, id) {
			t.Fatalf("run %d: forget call %q, want exactly the full id of the new snapshot", run, forgets[run-1])
		}
		if got := snapIDs(t, repo, "nas"); !slices.Equal(got, before) {
			t.Fatalf("run %d: snapshots of nas = %v, want them as before the run: %v", run, got, before)
		}
	}
	if got := snapIDs(t, repo, "other"); !slices.Equal(got, other) {
		t.Fatalf("snapshots of another host = %v, want %v", got, other)
	}
	if p := callsOf(lines(), "prune"); len(p) != 0 {
		t.Fatalf("pruned: %v", p)
	}
	if a := s.store.Snapshot().Clients["nas"].Anomaly; a != nil {
		t.Fatalf("anomaly = %+v, want none: nothing was lost", a)
	}
	if held := holdsIn(t, repo, "nas"); len(held) != 0 {
		t.Fatalf("held = %v, want none", held)
	}
	if slices.ContainsFunc(note.calls, func(c string) bool { return strings.Contains(c, "files vanished") }) {
		t.Fatalf("alerts = %v, want no mass deletion", note.calls)
	}
}

// Nothing is forgotten unless the repository confirms that the reported id is
// this set's empty snapshot of this run. The run then says the empty backup
// stayed, and the mass-deletion check and hold work as they did before.
func TestServerBackupLeavesAnEmptySnapshotItCannotConfirm(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		// prep arranges the fault and returns the reason the message must give.
		prep    func(t *testing.T, s *Scheduler, repo *restic.Client) string
		forgets int // forget calls expected
	}{
		{"the id belongs to another host", func(t *testing.T, s *Scheduler, repo *restic.Client) string {
			if _, _, err := repo.Backup(ctx, []string{t.TempDir()}, nil, "other", nil, restic.BackupHooks{}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SWAP_ID", snapIDs(t, repo, "other")[0])
			return "belongs to another host"
		}, 0},
		{"the snapshot has files", func(t *testing.T, s *Scheduler, repo *restic.Client) string {
			t.Setenv("SWAP_ID", snapIDs(t, repo, "nas")[0]) // the good backup
			return "is not empty"
		}, 0},
		{"the id is not in the repository", func(t *testing.T, s *Scheduler, repo *restic.Client) string {
			t.Setenv("SWAP_ID", strings.Repeat("0", 64))
			return "is not listed"
		}, 0},
		{"the reported id is only an 8-character prefix", func(t *testing.T, s *Scheduler, repo *restic.Client) string {
			t.Setenv("SHORT_ID", "1")
			return "is not listed"
		}, 0},
		{"the listed snapshot has no summary", func(t *testing.T, s *Scheduler, repo *restic.Client) string {
			t.Setenv("STRIP_SUMMARY", "1")
			return "is not empty"
		}, 0},
		{"the lookup fails", func(t *testing.T, s *Scheduler, repo *restic.Client) string {
			t.Setenv("FAIL_LOOKUP", "1")
			return "restic snapshots"
		}, 0},
		{"an empty snapshot of an earlier run", func(t *testing.T, s *Scheduler, repo *restic.Client) string {
			t.Setenv("FAIL_FORGET", "1")
			s.ServerBackup(ctx, "nas") // leaves its empty snapshot behind
			os.Unsetenv("FAIL_FORGET")
			good := s.store.Snapshot().Clients["nas"].SnapshotID
			for _, sn := range hostSnaps(t, repo, "nas") {
				if !strings.HasPrefix(sn.ID, good) && sn.Original == "" {
					t.Setenv("SWAP_ID", sn.ID)
				}
			}
			return "was there before this run"
		}, 1},
		{"the forget fails", func(t *testing.T, s *Scheduler, repo *restic.Client) string {
			t.Setenv("FAIL_FORGET", "1")
			return "restic forget"
		}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, repo, lines, note := emptiedSet(t)
			why := tc.prep(t, s, repo)
			before, other := snapIDs(t, repo, "nas"), snapIDs(t, repo, "other")

			s.ServerBackup(ctx, "nas")
			r := s.store.Snapshot().LastByJob["server-backup:nas@a"]
			if r.OK || !strings.Contains(r.Message, "no files found under the selected folders") ||
				!strings.Contains(r.Message, " · the empty backup was left in the repository: ") || !strings.Contains(r.Message, why) {
				t.Fatalf("result = %+v, want a failure saying the empty backup was left in the repository (%s)", r, why)
			}
			if f := callsOf(lines(), "forget"); len(f) != tc.forgets {
				t.Fatalf("forget calls = %v, want %d", f, tc.forgets)
			}
			if p := callsOf(lines(), "prune"); len(p) != 0 {
				t.Fatalf("pruned: %v", p)
			}
			// Nothing is gone: one snapshot more than before (the hold may
			// have given the held one a new id), the other host untouched.
			if n := len(hostSnaps(t, repo, "nas")); n != len(before)+1 {
				t.Fatalf("nas has %d snapshots, want %d", n, len(before)+1)
			}
			if got := snapIDs(t, repo, "other"); !slices.Equal(got, other) {
				t.Fatalf("snapshots of another host = %v, want %v", got, other)
			}
			a := s.store.Snapshot().Clients["nas"].Anomaly
			if a == nil || !a.Held || a.FilesBefore != 10 || a.FilesAfter != 0 {
				t.Fatalf("anomaly = %+v, want held, 10 -> 0 files", a)
			}
			if held := holdsIn(t, repo, "nas"); !slices.Equal(held, []string{a.PrevID}) {
				t.Fatalf("held = %v, want [%s]", held, a.PrevID)
			}
			vanished := func() (n int) {
				for _, c := range note.calls {
					if strings.Contains(c, "files vanished") {
						n++
					}
				}
				return n
			}
			// The folders stay empty and the snapshot stays: the deletion is
			// not reported again on the next run.
			s.ServerBackup(ctx, "nas")
			if vanished() != 1 {
				t.Fatalf("alerts = %v, want the mass deletion told once", note.calls)
			}
			if got := s.store.Snapshot().Clients["nas"].Anomaly; got == nil || got.PrevID != a.PrevID || !got.Held {
				t.Fatalf("anomaly after another empty run = %+v, want it unchanged", got)
			}
		})
	}
}

// A run with files forgets nothing, and neither does one over an unchanged
// set: no file changed, but the files are there.
func TestServerBackupWithFilesForgetsNothing(t *testing.T) {
	s, repos := folderSched(t, "a")
	lines := wrapRestic(t, s)
	addSet(t, s, "nas", 3, "a")
	for run := 1; run <= 2; run++ {
		s.ServerBackup(context.Background(), "nas")
		if r := s.store.Snapshot().LastByJob["server-backup:nas@a"]; !r.OK {
			t.Fatalf("run %d: result = %+v, want OK", run, r)
		}
		if n := len(hostSnaps(t, repos["a"], "nas")); n != run {
			t.Fatalf("run %d: %d snapshots", run, n)
		}
	}
	if f := callsOf(lines(), "forget"); len(f) != 0 {
		t.Fatalf("forget calls = %v, want none", f)
	}
}

// The count of unreadable files is not part of the cause: when only it
// changes, the failure is not alerted again.
func TestFolderOutcomeIgnoresTheUnreadableCount(t *testing.T) {
	s, _ := fakeRestic(t, "a")
	note := &recordingNotifier{}
	s.SetNotifier(note)
	s.cfg.Update(func(c *config.Config) { c.Alert = config.Alert{OnFailure: true, FailureThreshold: 9} })
	o, _ := s.cfg.Load().OffsiteByID("a")
	const cause = "no files found under the selected folders, nothing backed up to A storage"
	for _, msg := range []string{
		cause + " · 1 files could not be read · the empty backup was removed",
		cause + " · 2 files could not be read · the empty backup was removed",
		cause + " · the empty backup was removed",
	} {
		s.folderOutcome("nas", o, false, msg, true)
	}
	if note.count() != 1 {
		t.Fatalf("alerts = %v, want one for the one cause", note.calls)
	}
	s.folderOutcome("nas", o, false, "/data/x does not exist", true)
	if note.count() != 2 {
		t.Fatalf("alerts = %v, want a second one for the new cause", note.calls)
	}
}

// A set waits on a list while another job runs; asking again while it waits
// does not queue it twice; a skipped set does not run.
func TestServerBackupWaitsOnTheListAndCanBeSkipped(t *testing.T) {
	old := acquirePoll
	acquirePoll = 10 * time.Millisecond
	defer func() { acquirePoll = old }()

	s, _ := fakeRestic(t, "a")
	addSet(t, s, "nas", 1, "a")
	if !s.acquire("mirror") {
		t.Fatal("could not take the lock")
	}
	done := make(chan struct{})
	go func() { s.ServerBackup(context.Background(), "nas"); close(done) }()
	pollUntil(t, 5*time.Second, 5*time.Millisecond, func() bool { return len(s.Waiting()) == 1 })
	w := s.Waiting()[0]
	if w.Job != "server-backup:nas" || w.Label != "nas" || w.Since.IsZero() || w.Due.IsZero() {
		t.Fatalf("waiting = %+v", w)
	}

	again := make(chan struct{})
	go func() { s.ServerBackup(context.Background(), "nas"); close(again) }()
	select {
	case <-again:
	case <-time.After(5 * time.Second):
		t.Fatal("a second request for a waiting set waited too")
	}
	if n := len(s.Waiting()); n != 1 {
		t.Fatalf("waiting list has %d entries, want 1", n)
	}

	if !s.Skip("server-backup:nas") || s.Skip("server-backup:nas") {
		t.Fatal("Skip: want true once, then false")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the skipped run kept waiting")
	}
	s.release()
	if _, ran := s.store.Snapshot().LastByJob["server-backup:nas@a"]; ran {
		t.Fatal("a skipped set ran")
	}
	if len(s.Waiting()) != 0 {
		t.Fatalf("waiting = %+v after the skip", s.Waiting())
	}
}

// The Run loop's queue: every due set once, in order, with its due minute.
func TestQueueListsDueSetsOnceInOrder(t *testing.T) {
	s, _ := fakeRestic(t, "a")
	s.acquire("mirror")
	due := time.Date(2026, 11, 29, 4, 30, 0, 0, time.Local)
	if got := s.queue([]string{"x", "y"}, due); !slices.Equal(got, []string{"x", "y"}) {
		t.Fatalf("queued = %v", got)
	}
	if got := s.queue([]string{"y", "z"}, due); !slices.Equal(got, []string{"z"}) {
		t.Fatalf("queued again = %v, want only z", got)
	}
	w := s.Waiting()
	if len(w) != 3 || w[0].Job != "server-backup:x" || !w[0].Due.Equal(due) || w[2].Label != "z" {
		t.Fatalf("waiting = %+v", w)
	}
}

func TestServerBackupRecordsTheAmountAdded(t *testing.T) {
	s, _ := folderSched(t, "a")
	addSet(t, s, "nas", 3, "a")
	s.ServerBackup(context.Background(), "nas")
	r := s.store.Snapshot().LastByJob["server-backup:nas@a"]
	if !r.OK || r.BytesAdded == nil || *r.BytesAdded == 0 {
		t.Fatalf("result = %+v, want an amount above zero", r)
	}
}
