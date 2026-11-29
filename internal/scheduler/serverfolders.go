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
		// A snapshot whose summary says it holds no files is what a run over
		// empty folders (a dataset that is not mounted) leaves behind. That run
		// failed; its snapshot is not a backup to show as fresh.
		snaps = slices.DeleteFunc(snaps, func(sn restic.Snapshot) bool {
			return sn.Summary != nil && sn.Summary.TotalFilesProcessed == 0
		})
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
			rows[set.Name] = c
			found = true
			break
		}
		if !found && !unreadable {
			gone = append(gone, set.Name)
		}
		// Retry a hold that could not be set when the mass deletion was found,
		// in the repository of the storage that found it. A finding recorded
		// before the storage was kept (0.36 development builds) is retried
		// where the row was read from, as it was then.
		if a := prev[set.Name].Anomaly; a != nil && !a.Held {
			id := a.Storage
			if id == "" {
				id = rows[set.Name].Storage
			}
			if o, ok := cfg.OffsiteByID(id); ok && slices.Contains(set.Storages, id) {
				s.hold(ctx, a, s.offsiteC(o))
			}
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

// FolderRepo returns the offsite repository that folder set host's versions
// are read from: the storage its freshness row was read from (the first
// listed one that has snapshots), else the set's first storage. While a mass
// deletion found on another of its storages is open (not dismissed), it is
// that storage instead: the snapshot ids of the finding, and the held
// snapshot to review and release, exist only there. ok is false when host is
// not a folder set or the set has no storage.
func (s *Scheduler) FolderRepo(host string) (*restic.Client, config.Offsite, bool) {
	cfg := s.cfg.Load()
	set, ok := cfg.ServerFolder(host)
	if !ok {
		return nil, config.Offsite{}, false
	}
	ids := set.Storages
	row := s.store.Snapshot().Clients[host]
	if a := row.Anomaly; a != nil && slices.Contains(ids, a.Storage) {
		ids = []string{a.Storage}
	} else if slices.Contains(ids, row.Storage) {
		ids = []string{row.Storage}
	}
	for _, id := range ids {
		if o, ok := cfg.OffsiteByID(id); ok {
			return s.offsiteC(o), o, true
		}
	}
	return nil, config.Offsite{}, false
}

// ErrNotVersion marks a snapshot id that does not name exactly one backup of
// the host (foreign, unknown, empty or ambiguous), or a request missing its
// host: a problem with the request, not with the repository.
var ErrNotVersion = errors.New("not a version of this host")

// notVersion is an ErrNotVersion with its own text, the answer to show.
type notVersion string

func (e notVersion) Error() string      { return string(e) }
func (notVersion) Is(target error) bool { return target == ErrNotVersion }

// pickSnapshot finds snapID among snaps: exact full-id matches win, else the
// prefix matches. It must be exactly one snapshot, and one of host.
func pickSnapshot(snaps []restic.Snapshot, host, snapID string) (restic.Snapshot, error) {
	if host == "" {
		return restic.Snapshot{}, notVersion("missing host")
	}
	if snapID == "" {
		return restic.Snapshot{}, notVersion("missing version id")
	}
	var exact, prefix []restic.Snapshot
	for _, sn := range snaps {
		if sn.ID == snapID {
			exact = append(exact, sn)
		} else if strings.HasPrefix(sn.ID, snapID) {
			prefix = append(prefix, sn)
		}
	}
	match := exact
	if len(match) == 0 {
		match = prefix
	}
	switch {
	case len(match) > 1:
		return restic.Snapshot{}, notVersion(fmt.Sprintf("%s matches %d backups, use a longer id", snapID, len(match)))
	case len(match) == 0 || match[0].Hostname != host:
		return restic.Snapshot{}, notVersion("this backup does not belong to " + host)
	}
	return match[0], nil
}

// folderSnapshot finds snapID among the snapshots in repo (see pickSnapshot).
// It is what stops a request from reaching another host's snapshot through a
// folder set's name: the same repository holds the mirrored snapshots of
// clients.
func folderSnapshot(ctx context.Context, repo *restic.Client, host, snapID string) (restic.Snapshot, error) {
	if snapID == "" {
		return restic.Snapshot{}, notVersion("missing version id")
	}
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return restic.Snapshot{}, err
	}
	return pickSnapshot(snaps, host, snapID)
}

// FolderSnapshot resolves id to the full id of a version of folder set host in
// repo (see folderSnapshot); errors.Is(err, ErrNotVersion) means the request
// named something else.
func FolderSnapshot(ctx context.Context, repo *restic.Client, host, id string) (string, error) {
	sn, err := folderSnapshot(ctx, repo, host, id)
	return sn.ID, err
}

// folderVersion resolves snapID to a version of folder set host on the
// storage its versions are read from (see FolderRepo).
func (s *Scheduler) folderVersion(ctx context.Context, host, snapID string) (*restic.Client, config.Offsite, restic.Snapshot, error) {
	repo, o, ok := s.FolderRepo(host)
	if !ok {
		return nil, o, restic.Snapshot{}, fmt.Errorf("%s is not a folder set with an offsite storage", host)
	}
	sn, err := folderSnapshot(ctx, repo, host, snapID)
	return repo, o, sn, err
}

// machineVersion resolves snapID among the hot snapshots (of every hot
// repository: a prefix shared with another host's snapshot is ambiguous) to
// a backup of host, and returns the repository that holds it.
func (s *Scheduler) machineVersion(ctx context.Context, host, snapID string) (*restic.Client, restic.Snapshot, error) {
	if host == "" || snapID == "" {
		_, err := pickSnapshot(nil, host, snapID)
		return nil, restic.Snapshot{}, err
	}
	snaps, err := s.hot.Snapshots(ctx)
	if err != nil {
		return nil, restic.Snapshot{}, err
	}
	sn, err := pickSnapshot(snaps, host, snapID)
	if err != nil {
		return nil, sn, err
	}
	repo, err := s.hot.ForSnapshot(ctx, sn.ID)
	return repo, sn, err
}

// MachineSnapshot resolves id to the full id of a hot snapshot of host and
// the repository that holds it (see machineVersion).
func (s *Scheduler) MachineSnapshot(ctx context.Context, host, id string) (*restic.Client, string, error) {
	repo, sn, err := s.machineVersion(ctx, host, id)
	return repo, sn.ID, err
}

// DeleteFolderSnapshot deletes one version of a folder set on the storage its
// versions are read from (see FolderRepo) and prunes there. The set's
// snapshots on other storages are separate backups and are left alone.
func (s *Scheduler) DeleteFolderSnapshot(ctx context.Context, host, snapID string) error {
	if _, isSet := s.cfg.Load().ServerFolder(host); !isSet {
		return fmt.Errorf("%s is not a folder set", host)
	}
	return s.DeleteSnapshot(ctx, host, snapID)
}

func (s *Scheduler) deleteFolderVersion(ctx context.Context, host string, repo *restic.Client, o config.Offsite, sn restic.Snapshot) error {
	start := time.Now()
	_ = repo.Unlock(ctx)
	out, err := repo.ForgetSnapshot(ctx, sn.ID)
	if err == nil {
		_, err = repo.Prune(ctx)
	}
	msg := "deleted version " + sn.ShortID + " of " + host + " on " + o.Label
	if err != nil {
		msg = "delete on " + o.Label + " failed"
	}
	err = s.finishDelete(start, strings.TrimSpace(out), err, msg)
	s.RefreshFolders(ctx)
	return err
}

// PurgeFolderPathInVersion removes targetPath from one version of a folder
// set on the storage its versions are read from, then prunes there.
func (s *Scheduler) PurgeFolderPathInVersion(ctx context.Context, host, snapID, targetPath string) error {
	if _, isSet := s.cfg.Load().ServerFolder(host); !isSet {
		return fmt.Errorf("%s is not a folder set", host)
	}
	return s.PurgePathInVersion(ctx, host, snapID, targetPath)
}

func (s *Scheduler) purgeFolderVersion(ctx context.Context, host string, repo *restic.Client, o config.Offsite, sn restic.Snapshot, targetPath string) error {
	start := time.Now()
	_ = repo.Unlock(ctx)
	out, err := repo.RewriteExcludePathSnap(ctx, sn.ID, targetPath)
	if err == nil {
		_, err = repo.Prune(ctx)
	}
	msg := fmt.Sprintf("removed %q from version %s of %s on %s", targetPath, sn.ShortID, host, o.Label)
	if err != nil {
		msg = "purge on " + o.Label + " failed"
	}
	err = s.finishPurge(start, strings.TrimSpace(out), err, msg)
	s.RefreshFolders(ctx)
	return err
}
