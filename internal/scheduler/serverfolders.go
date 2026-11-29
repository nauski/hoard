package scheduler

import (
	"context"
	"slices"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// newestSnapshot returns host's newest snapshot among snaps, nil if none.
func newestSnapshot(snaps []restic.Snapshot, host string) *restic.Snapshot {
	var newest *restic.Snapshot
	for i, sn := range snaps {
		if sn.Hostname == host && (newest == nil || sn.Time.After(newest.Time)) {
			newest = &snaps[i]
		}
	}
	return newest
}

// isStale reports whether host's last snapshot is older than its stale window.
func isStale(cfg *config.Config, host string, last time.Time) bool {
	window := cfg.Schedule.StaleFor(host)
	return window > 0 && time.Since(last) > window
}

// RefreshFolders rebuilds the freshness rows of the server folder sets from
// their offsite storages: a set's newest snapshot comes from the first listed
// storage that has one. It lists remote repositories, so it runs at start,
// hourly and after anything that changes a set's snapshots, not every tick;
// RefreshClients keeps the rows (and their staleness) in between. A storage
// that cannot be read leaves the row as it was.
func (s *Scheduler) RefreshFolders(ctx context.Context) {
	cfg := s.cfg.Load()
	if len(cfg.ServerFolders) == 0 {
		return
	}
	type listing struct {
		snaps []restic.Snapshot
		ok    bool
	}
	cache := map[string]listing{} // each storage is listed once
	list := func(o config.Offsite) listing {
		if l, done := cache[o.ID]; done {
			return l
		}
		snaps, err := s.offsiteC(o).Snapshots(ctx)
		if err != nil {
			s.log.Warn("refresh folder sets: snapshots failed", "storage", o.Label, "err", err)
		}
		cache[o.ID] = listing{snaps, err == nil}
		return cache[o.ID]
	}

	prev := s.store.Snapshot().Clients
	rows := map[string]state.Client{}
	var gone []string
	for _, set := range cfg.ServerFolders {
		found, unreadable := false, false
		for _, id := range set.Storages {
			o, ok := cfg.OffsiteByID(id)
			if !ok {
				continue
			}
			l := list(o)
			if !l.ok {
				unreadable = true
				continue
			}
			sn := newestSnapshot(l.snaps, set.Name)
			if sn == nil {
				continue
			}
			// Stale can only be cleared here. RefreshClients is the one place
			// that sets it, because it also sends the alert on that transition.
			c := state.Client{Hostname: set.Name, LastSnapshot: sn.Time, SnapshotID: sn.ShortID,
				Paths: sn.Paths, Storage: id, Stale: prev[set.Name].Stale && isStale(cfg, set.Name, sn.Time)}
			if sn.Summary != nil {
				c.Size = sn.Summary.TotalBytesProcessed
			}
			// Retry a hold that could not be set when the mass deletion was found.
			if a := prev[set.Name].Anomaly; a != nil && !a.Held {
				s.hold(ctx, a, s.offsiteC(o))
			}
			rows[set.Name] = c
			found = true
			break
		}
		if !found && !unreadable {
			gone = append(gone, set.Name)
		}
	}
	s.store.UpdateClients(func(m map[string]state.Client) {
		for name, c := range rows {
			c.Anomaly = m[name].Anomaly // keeps a dismissal made meanwhile
			m[name] = c
		}
		for _, name := range gone {
			if m[name].Storage != "" {
				delete(m, name)
			}
		}
	})
}

// FolderRepo returns the offsite repository that holds folder set host's
// snapshots: the storage its freshness row was read from (the first listed
// one that has snapshots), else the set's first storage. ok is false when
// host is not a folder set or the set has no storage.
func (s *Scheduler) FolderRepo(host string) (*restic.Client, config.Offsite, bool) {
	cfg := s.cfg.Load()
	set, ok := cfg.ServerFolder(host)
	if !ok {
		return nil, config.Offsite{}, false
	}
	ids := set.Storages
	if id := s.store.Snapshot().Clients[host].Storage; slices.Contains(ids, id) {
		ids = []string{id}
	}
	for _, id := range ids {
		if o, ok := cfg.OffsiteByID(id); ok {
			return s.offsiteC(o), o, true
		}
	}
	return nil, config.Offsite{}, false
}
