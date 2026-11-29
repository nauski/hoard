package scheduler

import (
	"context"
	"strings"
	"time"

	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// Restore restores a backup of host (see restoreVersion) from the hot repo to
// target. It holds the job lock (mutually exclusive with mirror/check/prune/
// verify) and records a JobResult. Progress is delivered through hooks
// supplied by the caller (the API pushes them to the live dashboard).
func (s *Scheduler) Restore(ctx context.Context, host, snapID, subpath, target, overwrite string, hooks restic.RestoreHooks) (*restic.RestoreResult, error) {
	var res *restic.RestoreResult
	err := s.admit(ctx, "restore", true, func(ctx context.Context) (work, error) {
		repo, id, err := s.restoreVersion(ctx, host, snapID)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context) (err error) {
			res, err = s.restore(ctx, repo, id, subpath, target, overwrite, hooks)
			return err
		}, nil
	})
	return res, err
}

// StartRestore admits a restore under the job lock, resolves the id with it
// held (see restoreVersion) and runs it in the background on ctx (not tied to
// the caller's request). nil means it holds the lock and has started; ErrBusy:
// another job runs and nothing was started; ErrNotVersion: the id does not
// name one backup (of host). around wraps the run (set-up and clean-up, also
// on a panic).
func (s *Scheduler) StartRestore(ctx context.Context, host, snapID, subpath, target, overwrite string, hooks restic.RestoreHooks, around func(run func())) error {
	return s.admit(ctx, "restore", false, func(pctx context.Context) (work, error) {
		repo, id, err := s.restoreVersion(pctx, host, snapID)
		if err != nil {
			return nil, err
		}
		return func(context.Context) (err error) {
			around(func() { _, err = s.restore(ctx, repo, id, subpath, target, overwrite, hooks) })
			return err
		}, nil
	})
}

// restoreVersion resolves snapID among the hot snapshots to the full id of
// exactly one backup, of host when host is set (see machineVersion), and the
// repository that holds it. Without a host the id may be of any machine, but
// a prefix of more than one backup is still refused.
func (s *Scheduler) restoreVersion(ctx context.Context, host, snapID string) (*restic.Client, string, error) {
	if host != "" {
		return s.MachineSnapshot(ctx, host, snapID)
	}
	if snapID == "" {
		return nil, "", notVersion("missing version id")
	}
	snaps, err := s.hot.Snapshots(ctx)
	if err != nil {
		return nil, "", err
	}
	sn, err := anyHostSnapshot(snaps, snapID)
	if err != nil {
		return nil, "", err
	}
	repo, err := s.hot.ForSnapshot(ctx, sn.ID)
	return repo, sn.ID, err
}

// anyHostSnapshot is pickSnapshot for a request that names no host.
func anyHostSnapshot(snaps []restic.Snapshot, snapID string) (restic.Snapshot, error) {
	for _, sn := range snaps {
		if strings.HasPrefix(sn.ID, snapID) {
			return pickSnapshot(snaps, sn.Hostname, snapID)
		}
	}
	return restic.Snapshot{}, notVersion("no backup has the id " + snapID)
}

// restore does the work of Restore with the job lock held, by the full id.
func (s *Scheduler) restore(ctx context.Context, repo *restic.Client, snapID, subpath, target, overwrite string, hooks restic.RestoreHooks) (*restic.RestoreResult, error) {
	start := time.Now()
	res, out, err := repo.Restore(ctx, snapID, subpath, target, overwrite, false, hooks)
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
