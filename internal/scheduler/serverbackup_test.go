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
	for i := 0; i < 10; i++ {
		if err := os.Remove(filepath.Join(dir, fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	s.ServerBackup(ctx, "nas")

	a := s.store.Snapshot().Clients["nas"].Anomaly
	if a == nil || !a.Held || a.FilesBefore != 10 || a.FilesAfter != 0 {
		t.Fatalf("anomaly = %+v, want held, 10 -> 0 files", a)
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
	// The folders stay empty: the deletion is not reported again on the next run.
	s.ServerBackup(ctx, "nas")
	if note.count() != 1 {
		t.Fatalf("the same deletion was alerted again: %v", note.calls)
	}
	if got := s.store.Snapshot().Clients["nas"].Anomaly; got == nil || got.PrevID != a.PrevID || !got.Held {
		t.Fatalf("anomaly after another empty run = %+v, want it unchanged", got)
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
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if s.acquireWait(ctx, "server-backup:x") {
		t.Fatal("got the lock although another job holds it")
	}
	if s.Running() != "mirror" {
		t.Fatalf("running = %q", s.Running())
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
