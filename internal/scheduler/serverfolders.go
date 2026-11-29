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

// ErrNotVersion marks a snapshot id that does not name exactly one version of
// the host in the repository (foreign, unknown, empty or ambiguous): a
// problem with the request, not with the repository.
var ErrNotVersion = errors.New("not a version of this folder set")

// folderSnapshot finds snapID among host's snapshots in repo: an exact full-id
// match wins, else the id must be a prefix of exactly one of them. It is what
// stops a request from reaching another host's snapshot through a folder
// set's name.
func folderSnapshot(ctx context.Context, repo *restic.Client, host, snapID string) (restic.Snapshot, error) {
	if snapID == "" {
		return restic.Snapshot{}, fmt.Errorf("%w: empty snapshot id", ErrNotVersion)
	}
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return restic.Snapshot{}, err
	}
	var match []restic.Snapshot
	for _, sn := range snaps {
		if sn.Hostname != host {
			continue
		}
		if sn.ID == snapID {
			return sn, nil
		}
		if strings.HasPrefix(sn.ID, snapID) {
			match = append(match, sn)
		}
	}
	switch len(match) {
	case 1:
		return match[0], nil
	case 0:
		return restic.Snapshot{}, fmt.Errorf("%w: snapshot %s is not a version of %s", ErrNotVersion, snapID, host)
	}
	return restic.Snapshot{}, fmt.Errorf("%w: %s matches %d versions of %s, use a longer id", ErrNotVersion, snapID, len(match), host)
}

// FolderSnapshot resolves id to the full id of a version of folder set host in
// repo (see folderSnapshot); errors.Is(err, ErrNotVersion) means the request
// named something else.
func FolderSnapshot(ctx context.Context, repo *restic.Client, host, id string) (string, error) {
	sn, err := folderSnapshot(ctx, repo, host, id)
	return sn.ID, err
}

// DeleteFolderSnapshot deletes one version of a folder set on the storage its
// versions are read from (see FolderRepo) and prunes there. The set's
// snapshots on other storages are separate backups and are left alone.
func (s *Scheduler) DeleteFolderSnapshot(ctx context.Context, host, snapID string) error {
	repo, o, ok := s.FolderRepo(host)
	if !ok {
		return fmt.Errorf("%s is not a folder set with an offsite storage", host)
	}
	if !s.acquire("delete-version") {
		return fmt.Errorf("busy: %s is running", s.Running())
	}
	defer s.release()

	start := time.Now()
	sn, err := folderSnapshot(ctx, repo, host, snapID)
	if err != nil {
		return s.finishDelete(start, "", err, "delete on "+o.Label+" failed")
	}
	_ = repo.Unlock(ctx)
	out, err := repo.ForgetSnapshot(ctx, sn.ID)
	if err == nil {
		_, err = repo.Prune(ctx)
	}
	msg := "deleted version " + snapID + " of " + host + " on " + o.Label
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
	if strings.TrimSpace(targetPath) == "" || snapID == "" {
		return fmt.Errorf("missing version or path")
	}
	repo, o, ok := s.FolderRepo(host)
	if !ok {
		return fmt.Errorf("%s is not a folder set with an offsite storage", host)
	}
	if !s.acquire("purge") {
		return fmt.Errorf("busy: %s is running", s.Running())
	}
	defer s.release()

	start := time.Now()
	sn, err := folderSnapshot(ctx, repo, host, snapID)
	if err != nil {
		return s.finishPurge(start, "", err, "purge on "+o.Label+" failed")
	}
	_ = repo.Unlock(ctx)
	out, err := repo.RewriteExcludePathSnap(ctx, sn.ID, targetPath)
	if err == nil {
		_, err = repo.Prune(ctx)
	}
	msg := fmt.Sprintf("removed %q from version %s of %s on %s", targetPath, snapID, host, o.Label)
	if err != nil {
		msg = "purge on " + o.Label + " failed"
	}
	err = s.finishPurge(start, strings.TrimSpace(out), err, msg)
	s.RefreshFolders(ctx)
	return err
}
