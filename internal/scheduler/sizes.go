package scheduler

import (
	"context"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/hot"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// HotKey is the size-cache key of the hot storage (all hot repositories summed).
const HotKey = "hot"

// sizer coalesces size measurements: at most one runs per key, and a trigger
// arriving while one runs asks for exactly one more run after it.
type sizer struct {
	running map[string]bool
	again   map[string]bool
}

// record stores a finished job's result, with a lock failure in plain words,
// and measures again the storages the job may have changed.
func (s *Scheduler) record(r state.JobResult) {
	r.Message = restic.Plain(r.Message)
	s.store.RecordJob(r)
	for _, k := range changedBy(r, s.cfg.Load()) {
		s.MeasureSize(k)
	}
}

// changedBy names the size-cache keys a finished job may have changed.
func changedBy(r state.JobResult, cfg *config.Config) []string {
	switch {
	case r.Job == "check" || r.Job == "verify" || r.Job == "restore":
		return nil
	case r.Job == "prune-hot":
		return []string{HotKey}
	case r.Job == "purge" || r.Job == "delete-version":
		return append([]string{HotKey}, cfg.OffsiteIDs()...)
	case r.Target != "": // mirror, prune, server-backup:<set>
		return []string{r.Target}
	}
	return nil
}

// MeasureSize measures key's size in the background, without the job lock.
// While a measurement of key runs, triggers coalesce into one more run after
// it. A no-op until Run has started (background work belongs to the daemon).
func (s *Scheduler) MeasureSize(key string) {
	if !s.sizing.Load() {
		return
	}
	s.mu.Lock()
	if s.sz.running == nil {
		s.sz.running, s.sz.again = map[string]bool{}, map[string]bool{}
	}
	if s.sz.running[key] {
		s.sz.again[key] = true
		s.mu.Unlock()
		return
	}
	s.sz.running[key] = true
	s.mu.Unlock()
	go func() {
		for {
			s.measure(key)
			s.mu.Lock()
			if !s.sz.again[key] {
				delete(s.sz.running, key)
				s.mu.Unlock()
				return
			}
			delete(s.sz.again, key)
			s.mu.Unlock()
		}
	}()
}

// measureMissing measures every storage that has no figure yet.
func (s *Scheduler) measureMissing() {
	sizes := s.store.SizesSnapshot()
	for _, k := range append([]string{HotKey}, s.cfg.Load().OffsiteIDs()...) {
		if sizes[k].MeasuredAt.IsZero() {
			s.MeasureSize(k)
		}
	}
}

// measure reads key's stored size (raw-data) and stores it, then its logical
// size (restore-size, slow) and stores that. stats runs with --no-lock. A
// failure keeps the previous figure.
func (s *Scheduler) measure(key string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	var repos []*restic.Client
	label := "this server"
	if key == HotKey {
		for _, k := range s.hot.Keys() {
			repos = append(repos, s.hot.Repo(k))
		}
	} else if o, ok := s.cfg.Load().OffsiteByID(key); ok {
		repos, label = []*restic.Client{s.offsiteC(o)}, o.Label
	} else {
		return // the storage was removed
	}
	s.store.UpdateSize(key, func(z *state.Size) { z.Measuring = true })
	defer s.store.UpdateSize(key, func(z *state.Size) { z.Measuring = false })
	var raw restic.Stats
	for _, r := range repos {
		st, err := r.StatsMode(ctx, "raw-data")
		if err != nil {
			s.log.Warn("size measurement failed", "storage", label, "err", err)
			return
		}
		raw.TotalSize += st.TotalSize
		raw.SnapshotsCount += st.SnapshotsCount
	}
	now := time.Now()
	s.store.UpdateSize(key, func(z *state.Size) {
		z.Stored, z.Snapshots, z.MeasuredAt = raw.TotalSize, raw.SnapshotsCount, now
	})
	var logical uint64
	for _, r := range repos {
		st, err := r.StatsMode(ctx, "restore-size")
		if err != nil {
			s.log.Warn("logical size measurement failed", "storage", label, "err", err)
			return
		}
		logical += st.TotalSize
	}
	s.store.UpdateSize(key, func(z *state.Size) { z.Logical = logical })
}

// unlockAll removes stale locks from every hot repository and offsite storage
// once, so a job killed by a restart does not block the next one. Errors are
// only logged; it never takes the job lock.
func (s *Scheduler) unlockAll(ctx context.Context) {
	try := func(c *restic.Client, label string) {
		uctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if err := c.Unlock(uctx); err != nil {
			s.log.Warn("unlock at start failed", "storage", label, "err", err)
		}
	}
	for _, k := range s.hot.Keys() {
		try(s.hot.Repo(k), hot.Label(k))
	}
	for _, o := range s.cfg.Load().Offsite {
		try(s.offsiteC(o), o.Label)
	}
}
