package scheduler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// acquirePoll is how often a waiting job retries the job lock.
var acquirePoll = 5 * time.Second

// Waiting is a server backup, or a timed mirror, check or test restore, that
// waits for the job lock while another job runs. The dashboard lists these so
// that a job that waits is never invisible.
type Waiting struct {
	Job   string    `json:"job"`   // "server-backup:<name>", "mirror", "check" or "verify"
	Label string    `json:"label"` // the folder set's name, or the job in words
	Since time.Time `json:"since"` // when it started waiting
	Due   time.Time `json:"due"`   // its scheduled minute, or when "Back up now" was pressed
}

// Waiting returns the jobs waiting for the lock, in queue order (due order:
// each is added at its due time).
func (s *Scheduler) Waiting() []Waiting {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Waiting{}, s.waiting...)
}

// enqueue puts job on the waiting list. It reports false when job is already
// there: a set cannot wait twice.
func (s *Scheduler) enqueue(job, label string, due time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.waiting, func(w Waiting) bool { return w.Job == job }) {
		return false
	}
	s.waiting = append(s.waiting, Waiting{Job: job, Label: label, Since: time.Now(), Due: due})
	return true
}

// dequeueLocked takes job off the waiting list and reports whether it was
// there. The caller holds s.mu. A new slice is built: Waiting hands out copies.
func (s *Scheduler) dequeueLocked(job string) bool {
	i := slices.IndexFunc(s.waiting, func(w Waiting) bool { return w.Job == job })
	if i < 0 {
		return false
	}
	s.waiting = slices.Delete(slices.Clone(s.waiting), i, i+1)
	return true
}

// queue puts the folder sets names on the waiting list, due at due, and
// returns those that were not waiting already, in the given order.
func (s *Scheduler) queue(names []string, due time.Time) []string {
	var queued []string
	for _, name := range names {
		if s.enqueue("server-backup:"+name, name, due) {
			queued = append(queued, name)
		}
	}
	return queued
}

// startQueued puts the folder sets names on the waiting list, due at due, and
// starts each that was not waiting already.
func (s *Scheduler) startQueued(ctx context.Context, names []string, due time.Time) {
	// One goroutine per entry: only the head of the list may take the lock, so
	// each entry must be polled whatever is skipped or queued again meanwhile.
	for _, name := range s.queue(names, due) {
		go s.runServerBackup(ctx, name)
	}
}

// Skip takes job off the waiting list, so it does not run this time. It
// reports false when job was not waiting.
func (s *Scheduler) Skip(job string) bool {
	s.mu.Lock()
	ok := s.dequeueLocked(job)
	s.mu.Unlock()
	if ok {
		s.log.Info("waiting job skipped", "job", job)
	}
	return ok
}

// acquireWait takes the job lock for job, which must be on the waiting list
// (see enqueue), as soon as no other job runs and it is first on the list,
// and takes it off the list. It
// reports false when job left the list meanwhile (it was skipped) or ctx
// ended first; then the job does not run. A folder set whose time falls into
// a long mirror is so not skipped for the day.
func (s *Scheduler) acquireWait(ctx context.Context, job string) bool {
	for {
		s.mu.Lock()
		if ctx.Err() != nil { // no job starts after a cancel
			s.dequeueLocked(job)
			s.mu.Unlock()
			return false
		}
		if !slices.ContainsFunc(s.waiting, func(w Waiting) bool { return w.Job == job }) {
			s.mu.Unlock()
			return false
		}
		if s.running == "" && s.waiting[0].Job == job { // first come, first served
			s.running = job
			s.dequeueLocked(job)
			s.mu.Unlock()
			return true
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			s.mu.Lock()
			s.dequeueLocked(job)
			s.mu.Unlock()
			return false
		case <-time.After(acquirePoll):
		}
	}
}

// dueServerFolders lists the folder sets scheduled at hhmm, in config order.
// A set without storages is off.
func dueServerFolders(c *config.Config, hhmm string) []string {
	var due []string
	for _, f := range c.ServerFolders {
		if f.Schedule == hhmm && len(f.Storages) > 0 {
			due = append(due, f.Name)
		}
	}
	return due
}

// ServerBackup backs up folder set name straight to each of its offsite
// storages, in order, with no local copy. It waits for a running job on the
// waiting list, and returns at once when the set is already waiting there. A
// storage that fails is recorded and the next one still runs; a cancel stops
// the run. No filesystem snapshot is taken: files are read as they are.
func (s *Scheduler) ServerBackup(ctx context.Context, name string) {
	if !s.enqueue("server-backup:"+name, name, time.Now()) {
		return
	}
	s.runServerBackup(ctx, name)
}

// runServerBackup runs folder set name, which enqueue or queue has already put
// on the waiting list.
func (s *Scheduler) runServerBackup(ctx context.Context, name string) {
	job := "server-backup:" + name
	if !s.acquireWait(ctx, job) {
		return
	}
	defer s.release()

	cfg := s.cfg.Load() // after the wait: the set may have been edited or removed
	set, ok := cfg.ServerFolder(name)
	if !ok || len(set.Storages) == 0 {
		return
	}
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.beginJob(job, cancel)
	defer s.endJob()

	// Every path is checked again at each run. A folder that is gone or has
	// become a symlink must fail the run: restic would only warn and write a
	// snapshot without it.
	var pathErr error
	for _, p := range set.Paths {
		if err := config.CheckFolder(cfg.SourceRoot, p); err != nil {
			pathErr = err
			break
		}
	}
	// hoard never backs up its own repositories and state.
	excludes := append(slices.Clone(set.Excludes), cfg.OwnDataExcludes(set.Paths)...)

	var found *state.Anomaly
	for _, id := range set.Storages {
		o, ok := cfg.OffsiteByID(id)
		if !ok {
			continue
		}
		s.phaseJobAt(job, o.Label)
		s.job.mu.Lock()
		s.job.view.Unit = "files"
		s.job.mu.Unlock()
		s.jobLine("— backing up to " + o.Label + " —")
		a, cancelled := s.serverBackupTo(jctx, set, o, excludes, pathErr)
		if found == nil {
			found = a
		}
		if cancelled {
			break
		}
	}

	s.RefreshFolders(ctx)
	if found != nil {
		s.store.UpdateClients(func(m map[string]state.Client) {
			if c, ok := m[name]; ok {
				c.Anomaly = found
				m[name] = c
			}
		})
	}
}

// serverBackupTo runs one folder set against one storage and records the
// result. It returns the mass deletion it found, if any, and whether the user
// cancelled.
func (s *Scheduler) serverBackupTo(ctx context.Context, set config.ServerFolders, o config.Offsite, excludes []string, pathErr error) (*state.Anomaly, bool) {
	res := state.JobResult{Job: "server-backup:" + set.Name, Target: o.ID, StartedAt: time.Now()}
	// failed records err; it reports true when the run was cancelled. atOnce
	// marks a cause that is alerted on its first occurrence (see folderOutcome).
	failed := func(err error, out string, atOnce bool) bool {
		res.EndedAt, res.Output = time.Now(), out
		if ctx.Err() == context.Canceled {
			res.Message = "cancelled"
			s.store.RecordJob(res)
			s.log.Info("server backup cancelled", "set", set.Name, "storage", o.Label)
			return true
		}
		res.Message = err.Error()
		s.store.RecordJob(res)
		s.log.Error("server backup failed", "set", set.Name, "storage", o.Label, "err", err)
		s.folderOutcome(set.Name, o, false, res.Message, atOnce)
		return false
	}
	if pathErr != nil {
		return nil, failed(pathErr, "", true)
	}

	repo := s.offsiteC(o) // carries the storage's upload limit
	// The newest snapshot of this set before the run, for the mass-deletion
	// check. An empty one that a failed run could not remove counts here: the
	// deletion was reported when it was written and is not reported again on
	// every run.
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return nil, failed(err, "", false)
	}
	var before *restic.Snapshot
	if sn := newestSnapshot(snaps, set.Name); sn != nil {
		cp := *sn
		before = &cp
	}

	hooks := restic.BackupHooks{
		OnProgress: func(p restic.Progress) {
			s.jobProgress(p.PercentDone*100, p.FilesDone, p.TotalFiles)
			s.jobFiles(p.BytesDone, p.TotalBytes, p.ErrorCount, p.CurrentFiles)
		},
		OnActivity: func(action, item string) {
			if action != "unchanged" { // millions of unchanged files would drown the tail
				s.jobLine(action + "  " + item)
			}
		},
	}
	// --group-by host: the previous snapshot of this set is the parent even
	// when its path list changed.
	r, out, err := repo.WithBackupArgs([]string{"--group-by", "host"}).
		Backup(ctx, set.Paths, excludes, set.Name, nil, hooks)
	if err == nil && (r == nil || r.SnapshotID == "") {
		err = errors.New("restic reported no snapshot")
	}
	if err != nil {
		return nil, failed(err, out, false)
	}

	if r.TotalFiles == 0 {
		// restic succeeded but read no file at all: the folders are empty, as the
		// mountpoint of a dataset that is not mounted is. Nothing was backed up.
		// restic wrote an empty snapshot all the same; it is removed so that it
		// does not count against the keep rules.
		msg := "no files found under the selected folders, nothing backed up to " + o.Label
		if r.WarningCount > 0 {
			msg += fmt.Sprintf(" · %d files could not be read", r.WarningCount)
		}
		rmErr := forgetEmptySnapshot(ctx, repo, snaps, set.Name, r.SnapshotID)
		if rmErr == nil {
			msg += " · the empty backup was removed"
		} else {
			msg += " · the empty backup was left in the repository: " + rmErr.Error()
		}
		// Removed: the backup before this run is the newest again and nothing
		// was lost, so there is no mass deletion to report or hold. Left
		// behind: checked below as before; RefreshFolders ignores it.
		if cancelled := failed(errors.New(msg), out, true); cancelled || rmErr == nil {
			return nil, cancelled
		}
	} else {
		res.EndedAt, res.Output, res.OK = time.Now(), out, true
		added := r.DataAddedPacked
		res.BytesAdded = &added
		res.Message = "backed up to " + o.Label + " · " + humanBytes(r.DataAddedPacked) + " added"
		if r.WarningCount > 0 { // restic exit code 3: a warning, not a failure
			res.Message += fmt.Sprintf(" · warning: %d files could not be read", r.WarningCount)
		}
		s.store.RecordJob(res)
		s.log.Info("server backup ok", "set", set.Name, "storage", o.Label)
		s.folderOutcome(set.Name, o, true, res.Message, false)
	}

	// Also after a run that found no files and whose empty snapshot stayed: the
	// backup before it is the one to hold when everything vanished.
	if before == nil {
		return nil, false
	}
	after := restic.Snapshot{ID: r.SnapshotID, ShortID: r.SnapshotID[:min(8, len(r.SnapshotID))],
		Time: res.EndedAt, Hostname: set.Name,
		Summary: &restic.SnapshotSummary{TotalFilesProcessed: r.TotalFiles, TotalBytesProcessed: r.TotalBytes}}
	a := s.checkAnomaly(ctx, set.Name, *before, after, repo)
	if a != nil {
		a.Storage = o.ID // the hold, the review and the release act on this storage
		s.hold(ctx, a, repo)
	}
	return a, false
}

// forgetEmptySnapshot removes the empty snapshot id that the run of folder set
// host just wrote to repo. It does not prune: an empty snapshot references no
// data. Nothing is deleted unless the repository lists a snapshot with exactly
// that full id, of that host, whose summary says no file was processed, and
// which was not in pre, the listing taken before the run. The error says why
// the snapshot was left.
func forgetEmptySnapshot(ctx context.Context, repo *restic.Client, pre []restic.Snapshot, host, id string) error {
	if id == "" {
		return errors.New("restic reported no snapshot id")
	}
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return err
	}
	sameID := func(sn restic.Snapshot) bool { return sn.ID == id }
	i := slices.IndexFunc(snaps, sameID)
	switch {
	case i < 0:
		return errors.New("the snapshot of this run is not listed there")
	case snaps[i].Hostname != host:
		return errors.New("the snapshot reported for this run belongs to another host")
	case snaps[i].Summary == nil || snaps[i].Summary.TotalFilesProcessed != 0:
		return errors.New("the snapshot reported for this run is not empty")
	case slices.ContainsFunc(pre, sameID):
		return errors.New("the snapshot reported for this run was there before this run")
	}
	_, err = repo.ForgetSnapshot(ctx, snaps[i].ID) // the id the repository lists, not the reported string
	return err
}

// alertCause is the part of a failure message that names its cause: the text
// before the first " · ". What follows (how many files could not be read,
// what became of the empty snapshot) may change from run to run.
func alertCause(msg string) string {
	cause, _, _ := strings.Cut(msg, " · ")
	return cause
}

// folderOutcome keeps the consecutive-failure count of one set on one storage
// (key "server-backup:<name>@<id>") and alerts when it first reaches
// alert.failure_threshold, like a client whose backups keep failing. atOnce
// marks a failure that will not go away by itself and means nothing is being
// backed up (a selected folder is missing, outside the root or a symlink; no
// files were found): it is alerted the first time it is seen, and not again
// while the cause (see alertCause) stays the same.
func (s *Scheduler) folderOutcome(name string, o config.Offsite, ok bool, msg string, atOnce bool) {
	key := state.JobKey("server-backup:"+name, o.ID)
	prev := s.store.OutcomeFor(key)
	n := 0
	if !ok {
		n = prev.ConsecutiveFailures + 1
	}
	s.store.SetOutcome(key, state.Outcome{OK: ok, Message: msg, ConsecutiveFailures: n, At: time.Now()})
	al := s.cfg.Load().Alert
	threshold := al.FailureThreshold
	if threshold <= 0 {
		threshold = 3
	}
	reached := n >= threshold && prev.ConsecutiveFailures < threshold
	fresh := atOnce && (prev.ConsecutiveFailures == 0 || alertCause(prev.Message) != alertCause(msg))
	if !ok && al.OnFailure && (reached || fresh) {
		s.alert("server folder backup failing", fmt.Sprintf("%s to %s: %s (failed %d times)", name, o.Label, msg, n))
	}
}
