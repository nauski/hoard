package scheduler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// acquirePoll is how often a waiting server backup retries the job lock.
var acquirePoll = 5 * time.Second

// acquireWait takes the job lock like acquire, but waits for a running job to
// finish instead of giving up, so a folder set whose time falls into a long
// mirror is not skipped for the day. It reports false only when ctx ends first.
func (s *Scheduler) acquireWait(ctx context.Context, job string) bool {
	for {
		s.mu.Lock()
		if s.running == "" {
			s.running = job
			s.mu.Unlock()
			return true
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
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
// storages, in order, with no local copy. It waits for a running job. A
// storage that fails is recorded and the next one still runs; a cancel stops
// the run. No filesystem snapshot is taken: files are read as they are.
func (s *Scheduler) ServerBackup(ctx context.Context, name string) {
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
		s.phaseJob(job)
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
	// check. An empty one from a failed run counts here: the deletion was
	// reported when it was written and is not reported again on every run.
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
		OnProgress: func(p restic.Progress) { s.jobProgress(p.PercentDone*100, p.FilesDone, p.TotalFiles) },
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
		// The empty snapshot stays in the repository; RefreshFolders ignores it.
		msg := "no files found under the selected folders, nothing backed up to " + o.Label
		if r.WarningCount > 0 {
			msg += fmt.Sprintf(" · %d files could not be read", r.WarningCount)
		}
		if failed(errors.New(msg), out, true) {
			return nil, true
		}
	} else {
		res.EndedAt, res.Output, res.OK = time.Now(), out, true
		res.Message = "backed up to " + o.Label + " · " + humanBytes(r.DataAddedPacked) + " added"
		if r.WarningCount > 0 { // restic exit code 3: a warning, not a failure
			res.Message += fmt.Sprintf(" · warning: %d files could not be read", r.WarningCount)
		}
		s.store.RecordJob(res)
		s.log.Info("server backup ok", "set", set.Name, "storage", o.Label)
		s.folderOutcome(set.Name, o, true, res.Message, false)
	}

	// Also after a run that found no files: the backup before it is the one to
	// hold when everything vanished.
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

// folderOutcome keeps the consecutive-failure count of one set on one storage
// (key "server-backup:<name>@<id>") and alerts when it first reaches
// alert.failure_threshold, like a client whose backups keep failing. atOnce
// marks a failure that will not go away by itself and means nothing is being
// backed up (a selected folder is missing, outside the root or a symlink; no
// files were found): it is alerted the first time it is seen, and not again
// while the message stays the same.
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
	fresh := atOnce && (prev.ConsecutiveFailures == 0 || prev.Message != msg)
	if !ok && al.OnFailure && (reached || fresh) {
		s.alert("server folder backup failing", fmt.Sprintf("%s to %s: %s (failed %d times)", name, o.Label, msg, n))
	}
}
