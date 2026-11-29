package scheduler

import (
	"context"
	"time"

	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// Restore restores from the hot repo to target. It holds the job lock (mutually
// exclusive with mirror/check/prune/verify) and records a JobResult. Progress is
// delivered through hooks supplied by the caller (the API pushes them to the
// live dashboard).
func (s *Scheduler) Restore(ctx context.Context, snapID, subpath, target, overwrite string, hooks restic.RestoreHooks) (*restic.RestoreResult, error) {
	var res *restic.RestoreResult
	err := s.admit(ctx, "restore", true, func(context.Context) (work, error) {
		return func(ctx context.Context) (err error) {
			res, err = s.restore(ctx, snapID, subpath, target, overwrite, hooks)
			return err
		}, nil
	})
	return res, err
}

// StartRestore admits a restore under the job lock and runs it in the
// background on ctx (not tied to the caller's request). nil means it holds the
// lock and has started; ErrBusy: another job runs and nothing was started.
// around wraps the run (set-up and clean-up, also on a panic).
func (s *Scheduler) StartRestore(ctx context.Context, snapID, subpath, target, overwrite string, hooks restic.RestoreHooks, around func(run func())) error {
	return s.admit(ctx, "restore", false, func(context.Context) (work, error) {
		return func(context.Context) (err error) {
			around(func() { _, err = s.restore(ctx, snapID, subpath, target, overwrite, hooks) })
			return err
		}, nil
	})
}

// restore does the work of Restore with the job lock held.
func (s *Scheduler) restore(ctx context.Context, snapID, subpath, target, overwrite string, hooks restic.RestoreHooks) (*restic.RestoreResult, error) {
	start := time.Now()
	var res *restic.RestoreResult
	var out string
	repo, err := s.hot.ForSnapshot(ctx, snapID)
	if err == nil {
		res, out, err = repo.Restore(ctx, snapID, subpath, target, overwrite, false, hooks)
	}
	jr := state.JobResult{Job: "restore", StartedAt: start, EndedAt: time.Now(), Output: out}
	if err != nil {
		jr.OK = false
		jr.Message = err.Error()
		s.store.RecordJob(jr)
		return res, err
	}
	jr.OK = true
	if res != nil {
		jr.Message = "restored " + humanBytes(res.BytesRestored) + " to " + target
	} else {
		jr.Message = "restored to " + target
	}
	s.store.RecordJob(jr)
	return res, nil
}
