// Package scheduler runs hoard's recurring jobs — mirror, check, prune, and the
// freshness refresh that drives staleness alerting. It deliberately avoids a
// cron dependency: jobs fire "daily at HH:MM" (optionally on a given weekday),
// which is all the cadence a backup hub needs, and it keeps the binary dep-free.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/forecast"
	"github.com/nauski/hoard/internal/hot"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// errBusy is returned when a restore is requested while another job holds the lock.
var errBusy = fmt.Errorf("busy: another job is running")

// Notifier sends a failure/staleness alert. Implemented by internal/api's
// webhook sender; nil disables alerts.
type Notifier interface {
	Notify(ctx context.Context, title, body string)
}

// Scheduler owns the background job loop and can also run jobs on demand
// (triggered from the API).
type Scheduler struct {
	cfg       *config.Store
	resticBin string
	store     *state.Store
	log       *slog.Logger
	note      Notifier
	hot       *hot.Set

	mu      sync.Mutex // serializes restic operations; only one runs at a time
	running string     // name of the currently running job, "" if idle
	waiting []Waiting  // server backups waiting for the lock, in order; guarded by mu
	sz      sizer      // size measurements in flight; guarded by mu

	sizing atomic.Bool // set by Run: size measurements may start

	job liveJob // live view of the in-flight server job; own mutex, never nested with mu
}

// ServerJobView is a point-in-time snapshot of the currently running server
// job (mirror/prune/check/server-backup), for the dashboard's live progress display.
type ServerJobView struct {
	Name       string    `json:"name"`
	StartedAt  time.Time `json:"started_at"`
	Percent    float64   `json:"percent"`
	PacksDone  int       `json:"packs_done"`
	PacksTotal int       `json:"packs_total"`
	// Unit names what PacksDone/PacksTotal count; empty means packs (mirror,
	// check). A server backup counts files.
	Unit string `json:"unit,omitempty"`
	// Target is the label of the storage the job works on now (mirror, check,
	// prune, server backup); empty when it has none.
	Target string `json:"target,omitempty"`
	// A server backup also reports the bytes read of the total, the files it
	// could not read so far and the files it is reading now.
	BytesDone  uint64   `json:"bytes_done,omitempty"`
	BytesTotal uint64   `json:"bytes_total,omitempty"`
	Errors     int      `json:"errors,omitempty"`
	Current    []string `json:"current,omitempty"`
	Tail       []string `json:"tail"`
}

// liveJob holds the mutable state behind ServerJob/CancelServerJob. It has
// its own mutex, deliberately separate from Scheduler.mu (which only guards
// the acquire/release "one job at a time" lock): hooks fire from inside the
// running restic command and must never risk lock ordering against acquire.
type liveJob struct {
	mu     sync.Mutex
	active bool
	view   ServerJobView
	cancel context.CancelFunc
}

// beginJob starts tracking a new live job (e.g. "mirror") and stores its
// cancel func so CancelServerJob can abort it.
func (s *Scheduler) beginJob(name string, cancel context.CancelFunc) {
	s.job.mu.Lock()
	defer s.job.mu.Unlock()
	s.job.active = true
	s.job.cancel = cancel
	s.job.view = ServerJobView{Name: name, StartedAt: time.Now(), Percent: -1}
}

// phaseJob switches the live view to a new phase of the same job (e.g.
// mirror -> prune) without touching the stored cancel func.
func (s *Scheduler) phaseJob(name string) { s.phaseJobAt(name, "") }

// phaseJobAt is phaseJob for a phase that works on one storage, named by its
// label for the dashboard.
func (s *Scheduler) phaseJobAt(name, target string) {
	s.job.mu.Lock()
	defer s.job.mu.Unlock()
	s.job.view = ServerJobView{Name: name, Target: target, StartedAt: time.Now(), Percent: -1}
}

// jobFiles records a server backup's bytes read, the files it could not read
// and the files it is reading now.
func (s *Scheduler) jobFiles(done, total uint64, unreadable int, current []string) {
	s.job.mu.Lock()
	defer s.job.mu.Unlock()
	s.job.view.BytesDone, s.job.view.BytesTotal, s.job.view.Errors = done, total, unreadable
	s.job.view.Current = append([]string(nil), current...)
}

// jobProgress is a restic.StreamHooks.OnProgress callback that updates the
// live view's percent/pack counters.
func (s *Scheduler) jobProgress(pct float64, done, total int) {
	s.job.mu.Lock()
	defer s.job.mu.Unlock()
	s.job.view.Percent = pct
	s.job.view.PacksDone = done
	s.job.view.PacksTotal = total
}

// jobLine is a restic.StreamHooks.OnActivity callback that appends to the
// live tail, capped at 200 lines.
func (s *Scheduler) jobLine(line string) {
	s.job.mu.Lock()
	defer s.job.mu.Unlock()
	s.job.view.Tail = append(s.job.view.Tail, line)
	if len(s.job.view.Tail) > 200 {
		s.job.view.Tail = s.job.view.Tail[len(s.job.view.Tail)-200:]
	}
}

// endJob clears the live view once the job (all phases) has finished.
func (s *Scheduler) endJob() {
	s.job.mu.Lock()
	defer s.job.mu.Unlock()
	s.job.active = false
	s.job.cancel = nil
}

// ServerJob returns a snapshot of the currently running server job, or nil
// if none is running. The Tail slice is copied so a concurrent jobLine
// append can't race the caller reading it.
func (s *Scheduler) ServerJob() *ServerJobView {
	s.job.mu.Lock()
	defer s.job.mu.Unlock()
	if !s.job.active {
		return nil
	}
	v := s.job.view
	v.Tail = append([]string(nil), s.job.view.Tail...)
	v.Current = append([]string(nil), s.job.view.Current...)
	return &v
}

// CancelServerJob cancels the currently running server job, if any. Returns
// false when idle.
func (s *Scheduler) CancelServerJob() bool {
	s.job.mu.Lock()
	c := s.job.cancel
	s.job.mu.Unlock()
	if c == nil {
		return false
	}
	c()
	return true
}

func New(cfg *config.Store, resticBin string, store *state.Store, log *slog.Logger) *Scheduler {
	return &Scheduler{cfg: cfg, resticBin: resticBin, store: store, log: log,
		hot: hot.New(resticBin, cfg, lockWait, log)}
}

// Hot returns the hot storage (shared repo plus per-client repos), so the API
// resolves hosts and snapshots through the same lookup tables.
func (s *Scheduler) Hot() *hot.Set { return s.hot }

// lockWait is how long server-side restic commands wait for a repository lock
// held by a client backup before giving up.
const lockWait = "10m"

// offsiteC builds a restic client for one offsite storage from the CURRENT
// config, so changing the repo/endpoint/credentials in Settings takes effect
// on the next operation without a restart. restic.New just captures strings,
// so this is cheap.
func (s *Scheduler) offsiteC(o config.Offsite) *restic.Client {
	return restic.New(s.resticBin, o.Repo).WithRetryLock(lockWait).
		WithLockPatience(restic.JobLockPatience).WithLabel(o.Label).
		WithGroupByHost(s.cfg.Load().ServerFolderNames())
}

// offsiteFor lists the storage ids host is mirrored to: the config routing
// plus whatever the client itself asked for.
func (s *Scheduler) offsiteFor(host string) []string {
	return s.cfg.Load().OffsiteFor(host, s.store.ClientInfoFor(host).OffsiteWish)
}

// SetNotifier wires the alert sink after construction. This breaks the
// construction cycle between the scheduler and the API server (which is itself
// the Notifier). Call before Run.
func (s *Scheduler) SetNotifier(n Notifier) { s.note = n }

// Running reports the name of the in-flight job, or "" when idle.
func (s *Scheduler) Running() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// Run starts the scheduling loop until ctx is cancelled. It ticks once a minute
// and fires jobs whose configured time matches the current minute.
func (s *Scheduler) Run(ctx context.Context) {
	go s.unlockAll(ctx) // locks left by a job killed by the restart
	s.sizing.Store(true)
	s.measureMissing()
	// Refresh freshness immediately so the dashboard isn't empty on boot.
	s.RefreshClients(ctx)
	go s.RefreshFolders(ctx) // remote listing: never blocks the loop
	s.maybeSampleSize(ctx)

	t := time.NewTicker(time.Minute)
	defer t.Stop()
	var lastFired string // guards against double-firing within the same minute
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			hhmm := now.Format("15:04")
			stamp := now.Format("2006-01-02 15:04")
			if stamp == lastFired {
				continue
			}
			// Always refresh freshness each tick (cheap: one snapshots call).
			s.RefreshClients(ctx)
			if now.Minute() == 0 {
				go s.RefreshFolders(ctx)
				s.measureMissing() // a storage added since, or one that failed
			}
			s.maybeSampleSize(ctx)

			if s.cfg.Load().Schedule.Mirror == hhmm {
				lastFired = stamp
				s.runScheduled(ctx, "mirror", now)
			}
			if s.cfg.Load().Schedule.Check == hhmm && weekdayOK(s.cfg.Load().Schedule.CheckWeekday, now) {
				lastFired = stamp
				s.runScheduled(ctx, "check", now)
			}
			if s.cfg.Load().Schedule.Verify == hhmm && weekdayOK(s.cfg.Load().Schedule.VerifyWeekday, now) {
				lastFired = stamp
				s.runScheduled(ctx, "verify", now)
			}
			// Folder sets due this minute go on the waiting list in config
			// order and then run one after another; each waits for the job
			// lock instead of being skipped. A set still waiting is not queued
			// again.
			if due := dueServerFolders(s.cfg.Load(), hhmm); len(due) > 0 {
				lastFired = stamp
				s.startQueued(ctx, due, now.Truncate(time.Minute))
			}
		}
	}
}

// weekdayOK: a job limited to weekday (nil = every day) may run at now.
func weekdayOK(weekday *int, now time.Time) bool {
	return weekday == nil || int(now.Weekday()) == *weekday
}

// Mirror applies retention to the hot repo (only when retention.apply_to_hot is
// set), then for each offsite storage copies the hosts routed to it and applies
// retention/prune there. Hot goes first so the copy cannot re-upload
// snapshots that retention is about to drop.
func (s *Scheduler) Mirror(ctx context.Context) {
	if !s.acquire("mirror") {
		return
	}
	defer s.release()
	s.mirror(ctx)
}

// mirror does the work of Mirror with the job lock held.
func (s *Scheduler) mirror(ctx context.Context) {
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.beginJob("mirror", cancel)
	defer s.endJob()

	// Clear locks left behind by a crashed backup or job. `restic unlock` only
	// removes stale locks (owner process gone, or not refreshed for 30 minutes),
	// so a backup that is running right now keeps its lock.
	cfg := s.cfg.Load()
	keys := s.hot.Keys()
	for _, k := range keys {
		if err := s.hot.Repo(k).Unlock(jctx); err != nil {
			s.log.Warn("unlock", "repo", hot.Label(k), "err", err)
		}
	}
	if cfg.Retention.ApplyToHot {
		for _, k := range keys {
			if !s.prune(jctx, s.hot.Repo(k), "prune-hot", config.Offsite{}, hot.Label(k)) {
				return // cancelled
			}
		}
		s.phaseJob("mirror")
	}

	if len(cfg.Offsite) == 0 {
		now := time.Now()
		s.record(state.JobResult{Job: "mirror", StartedAt: now, EndedAt: now, OK: true,
			Message: "no offsite storage configured"})
		return
	}
	hooks := restic.StreamHooks{OnProgress: s.jobProgress, OnActivity: s.jobLine}
	clash := map[string]bool{} // hot hosts named like a folder set, alerted once per run
	for _, o := range cfg.Offsite {
		s.phaseJobAt("mirror", o.Label)
		if !s.mirrorTo(jctx, ctx, keys, o, hooks, clash) {
			return // cancelled
		}
	}
}

// mirrorTo copies the hosts routed to o from every hot repository into o and
// applies retention there. It reports false only when the user cancelled. A
// host list that cannot be read fails the storage rather than falling back to
// copying everything: a host must never reach a storage it is not routed to.
// A hot host that carries the name of a folder set is never copied: in the
// offsite repository its snapshots would pass for the set's own, be expired
// with them and be compared with them. It is alerted instead (once per run;
// clash remembers the names already told).
func (s *Scheduler) mirrorTo(jctx, ctx context.Context, keys []string, o config.Offsite, hooks restic.StreamHooks, clash map[string]bool) bool {
	start := time.Now()
	var outB strings.Builder
	var err error
	copied := 0
	var before *restic.Stats // the storage's stored size before its first copy, for BytesAdded
	beforeRead := false
	for _, k := range keys {
		var all, hosts []string
		if all, err = s.hot.Repo(k).Hostnames(jctx); err != nil {
			break
		}
		for _, h := range all {
			if _, isSet := s.cfg.Load().ServerFolder(h); isSet {
				if !clash[h] {
					clash[h] = true
					s.log.Error("mirror: a client uses the name of a folder set, not copied", "host", h)
					s.alert("a client is using a folder set's name", fmt.Sprintf(
						"%s: a client backs up under this name, which is also a folder set of this server. Its snapshots are NOT mirrored offsite until the client or the folder set is renamed.", h))
				}
				continue
			}
			if slices.Contains(s.offsiteFor(h), o.ID) {
				hosts = append(hosts, h)
			}
		}
		if len(hosts) == 0 {
			continue
		}
		if !beforeRead {
			beforeRead = true
			if st, e := s.offsiteC(o).Stats(jctx); e == nil {
				before = st
			}
		}
		var out string
		out, err = s.offsiteC(o).CopyFrom(jctx, s.hot.RepoConfig(k), hosts, hooks)
		outB.WriteString(out)
		copied++
		if err != nil {
			break
		}
	}
	res := state.JobResult{Job: "mirror", Target: o.ID, StartedAt: start, EndedAt: time.Now(), Output: outB.String()}
	switch {
	case err != nil && jctx.Err() == context.Canceled:
		res.Message = "cancelled"
		s.log.Info("mirror cancelled", "storage", o.Label)
		s.record(res)
		return false // skip prune; a user-initiated cancel is not a failure
	case err != nil:
		res.Message = err.Error()
		s.log.Error("mirror failed", "storage", o.Label, "err", err)
		s.record(res)
		s.alert("mirror to "+o.Label+" failed", err.Error())
		return true
	case copied == 0:
		res.OK = true
		res.Message = "nothing to mirror to " + o.Label
		res.BytesAdded = new(uint64) // nothing copied: nothing added
		s.record(res)
		// A storage that holds only server folder sets still needs retention.
		if len(s.cfg.Load().ServerFoldersOn(o.ID)) == 0 {
			return true
		}
		return s.pruneOffsite(jctx, o)
	}
	res.OK = true
	res.Message = "copied to " + o.Label
	if st, e := s.offsiteC(o).Stats(ctx); e == nil {
		res.Message += " · now " + humanBytes(st.TotalSize)
		if before != nil {
			var added uint64
			if st.TotalSize > before.TotalSize {
				added = st.TotalSize - before.TotalSize
			}
			res.BytesAdded = &added
		}
	}
	s.record(res)
	s.log.Info("mirror ok", "storage", o.Label)
	return s.pruneOffsite(jctx, o)
}

// pruneOffsite clears stale locks on o and applies retention there. It
// reports false only when the user cancelled.
func (s *Scheduler) pruneOffsite(ctx context.Context, o config.Offsite) bool {
	if err := s.offsiteC(o).Unlock(ctx); err != nil {
		s.log.Warn("unlock offsite repo", "storage", o.Label, "err", err)
	}
	return s.prune(ctx, s.offsiteC(o), "prune", o, o.Label)
}

// prune applies retention to one repo as job (history name) and reports
// whether the caller should carry on: false only when the user cancelled.
func (s *Scheduler) prune(ctx context.Context, cl *restic.Client, job string, target config.Offsite, where string) bool {
	s.phaseJobAt(job, where)
	start := time.Now()
	out, err := cl.ForgetPrune(ctx, s.cfg.Load().Retention, restic.StreamHooks{OnActivity: s.jobLine})
	res := state.JobResult{Job: job, Target: target.ID, StartedAt: start, EndedAt: time.Now(), Output: out}
	if err != nil {
		if ctx.Err() == context.Canceled {
			res.OK = false
			res.Message = "cancelled"
			s.record(res)
			return false
		}
		res.OK = false
		res.Message = err.Error()
		s.log.Error(job+" failed", "err", err)
		s.record(res)
		s.alert("retention on "+where+" failed", err.Error())
		return true
	}
	res.OK = true
	res.Message = "retention applied to " + where
	if freed := parseFreed(out); freed != "" {
		res.Message += " · freed " + freed
	}
	s.record(res)
	return true
}

// parseFreed pulls restic prune's "to delete: N blobs / X" freed amount.
func parseFreed(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "to delete:") {
			if i := strings.LastIndex(line, "/"); i >= 0 {
				return strings.TrimSpace(line[i+1:])
			}
		}
	}
	return ""
}

// humanBytes formats a byte count for job messages.
func humanBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

// Check verifies the integrity of every offsite storage with a sampled data read.
func (s *Scheduler) Check(ctx context.Context) {
	if !s.acquire("check") {
		return
	}
	defer s.release()
	s.check(ctx)
}

// check does the work of Check with the job lock held.
func (s *Scheduler) check(ctx context.Context) {
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.beginJob("check", cancel)
	defer s.endJob()

	hooks := restic.StreamHooks{OnProgress: s.jobProgress, OnActivity: s.jobLine}
	for _, o := range s.cfg.Load().Offsite {
		s.phaseJobAt("check", o.Label)
		start := time.Now()
		// Clear a stale lock first (see Mirror): the check needs the repository,
		// and a lock left by a crashed job would fail it every time.
		if err := s.offsiteC(o).Unlock(jctx); err != nil {
			s.log.Warn("unlock offsite repo", "storage", o.Label, "err", err)
		}
		out, err := s.offsiteC(o).Check(jctx, "5%", hooks)
		res := state.JobResult{Job: "check", Target: o.ID, StartedAt: start, EndedAt: time.Now(), Output: out}
		if err != nil {
			if jctx.Err() == context.Canceled {
				res.Message = "cancelled"
				s.log.Info("check cancelled")
				s.record(res)
				return
			}
			res.Message = err.Error()
			s.log.Error("check failed", "storage", o.Label, "err", err)
			s.record(res)
			s.alert("integrity check of "+o.Label+" failed", err.Error())
			continue
		}
		res.OK = true
		res.Message = o.Label + " integrity verified"
		s.record(res)
		s.log.Info("check ok", "storage", o.Label)
	}
}

// RefreshClients rebuilds the freshness of every host of a hot repository (rows
// of server folder sets are kept, see RefreshFolders),
// fires staleness alerts for hosts past their stale window, and flags a host
// whose newest backup lost a large share of its files (see checkAnomaly).
func (s *Scheduler) RefreshClients(ctx context.Context) {
	snaps, err := s.hot.Snapshots(ctx)
	if err != nil {
		s.log.Warn("refresh clients: snapshots failed", "err", err)
		return
	}
	// Newest and second-newest snapshot per host.
	newest, second := map[string]restic.Snapshot{}, map[string]restic.Snapshot{}
	for _, sn := range snaps {
		switch n, ok := newest[sn.Hostname]; {
		case !ok || sn.Time.After(n.Time):
			if ok {
				second[sn.Hostname] = n
			}
			newest[sn.Hostname] = sn
		default:
			if p, ok := second[sn.Hostname]; !ok || sn.Time.After(p.Time) {
				second[sn.Hostname] = sn
			}
		}
	}

	cfg := s.cfg.Load()
	prev := s.store.Snapshot()
	latest := map[string]state.Client{}
	for host, sn := range newest {
		var size uint64
		if sn.Summary != nil {
			size = sn.Summary.TotalBytesProcessed
		}
		c := state.Client{
			Hostname:     host,
			LastSnapshot: sn.Time,
			SnapshotID:   sn.ShortID,
			Paths:        sn.Paths,
			Size:         size,
			HotOnly:      len(s.offsiteFor(host)) == 0,
			OwnRepo:      s.hot.KeyForHost(ctx, host) != hot.Shared,
			Anomaly:      prev.Clients[host].Anomaly,
		}
		if stale := cfg.Schedule.StaleFor(host); stale > 0 && time.Since(c.LastSnapshot) > stale {
			c.Stale = true
			// Only alert on the transition into staleness to avoid spamming.
			if cfg.Alert.OnStale && !prev.Clients[host].Stale {
				s.alert("client backup is stale",
					host+" has not backed up since "+c.LastSnapshot.Format(time.RFC3339))
			}
		}
		// Check each new snapshot once: only when the host was already known and
		// its newest snapshot moved forward.
		if p, known := prev.Clients[host]; known && p.SnapshotID != sn.ShortID && sn.Time.After(p.LastSnapshot) {
			if before, ok := second[host]; ok {
				if a := s.checkAnomaly(ctx, host, before, sn, nil); a != nil {
					c.Anomaly = a
				}
			}
		}
		// Does the newest backup cover everything the dashboard requires of this
		// client? Only backups taken after the requirement was saved count.
		if cl, ok := cfg.Clients[host]; ok && cl.Managed != nil && sn.Time.After(cl.ManagedAt) {
			c.MissingPaths = cl.Managed.MissingFrom(sn.Paths)
			if len(c.MissingPaths) > 0 && len(prev.Clients[host].MissingPaths) == 0 {
				s.alert("a client is not backing up a required path", fmt.Sprintf(
					"%s: its latest backup (%s) does not include %s, which the server requires. The client may have remote management turned off or its settings changed.",
					host, sn.ShortID, strings.Join(c.MissingPaths, ", ")))
			}
		}
		if c.Anomaly != nil && !c.Anomaly.Held {
			s.hold(ctx, c.Anomaly, nil)
		}
		latest[host] = c
	}
	// Server folder sets live in the offsite storages, not in a hot repo:
	// RefreshFolders builds their rows. Here they are only kept, with their
	// staleness brought up to date (alerting on the transition), and rows of
	// sets that left the config are dropped.
	sets := cfg.ServerFolderNames()
	for _, name := range sets {
		c, ok := prev.Clients[name]
		if ok && c.Storage != "" && !c.Stale && cfg.Alert.OnStale && isStale(cfg, name, c.LastSnapshot) {
			s.alert("client backup is stale",
				name+" has not backed up since "+c.LastSnapshot.Format(time.RFC3339))
		}
	}
	s.store.UpdateClients(func(m map[string]state.Client) {
		for h, c := range m {
			if c.Storage == "" || !slices.Contains(sets, h) {
				delete(m, h) // hot rows are rebuilt just below
				continue
			}
			c.Stale = isStale(cfg, h, c.LastSnapshot)
			m[h] = c
		}
		for h, c := range latest {
			m[h] = c
		}
	})
}

// checkAnomaly compares a host's two newest snapshots and, when the file count
// fell past the configured thresholds, alerts and returns the anomaly record.
func (s *Scheduler) checkAnomaly(ctx context.Context, host string, before, after restic.Snapshot, repo *restic.Client) *state.Anomaly {
	an := s.cfg.Load().Anomaly.For(host)
	if an.Files <= 0 && an.Percent <= 0 {
		return nil
	}
	fb, bb, fa, ba, err := s.snapshotCounts(ctx, before, after, repo)
	if err != nil {
		// Never fail silently here: an unchecked backup is an unprotected one.
		s.log.Warn("mass-deletion check skipped: cannot size snapshots", "host", host, "err", err)
		return nil
	}
	if !an.Triggered(fb, fa) {
		return nil
	}
	a := &state.Anomaly{
		At: after.Time, PrevID: before.ShortID, NewID: after.ShortID,
		FilesBefore: fb, FilesAfter: fa, BytesBefore: bb, BytesAfter: ba,
	}
	var lost uint64
	if a.BytesBefore > a.BytesAfter {
		lost = a.BytesBefore - a.BytesAfter
	}
	s.log.Warn("backup shrank sharply", "host", host, "files_before", fb, "files_after", fa)
	s.alert("files vanished from a backup", fmt.Sprintf(
		"%s: %d files / %s fewer than the previous backup (%d -> %d files). The previous snapshot %s is being held so retention cannot remove it; review and restore from it on the dashboard.",
		host, fb-fa, humanBytes(lost), fb, fa, before.ShortID))
	return a
}

// snapshotCounts returns the file count and logical size of two snapshots,
// measured the same way for both. Clients on restic 0.17+ embed a summary in
// each snapshot, which is free to read. Older clients (e.g. a distro-packaged
// restic) do not, so the server walks both snapshots with its own restic.
// That walk counts directories as well as files, which is why both snapshots
// are always measured the same way.
// ponytail: two tree walks per new snapshot for pre-0.17 clients; cache the
// previous count in state if that shows up on a large host.
func (s *Scheduler) snapshotCounts(ctx context.Context, before, after restic.Snapshot, repo *restic.Client) (fb int, bb uint64, fa int, ba uint64, err error) {
	if before.Summary != nil && after.Summary != nil {
		return before.Summary.TotalFilesProcessed, before.Summary.TotalBytesProcessed,
			after.Summary.TotalFilesProcessed, after.Summary.TotalBytesProcessed, nil
	}
	// repo nil: a client's snapshot, found in the hot repositories.
	if repo == nil {
		if repo, err = s.hot.ForSnapshot(ctx, before.ID); err != nil {
			return 0, 0, 0, 0, err
		}
	}
	sb, err := repo.SnapshotStats(ctx, before.ID)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	sa, err := repo.SnapshotStats(ctx, after.ID)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	return int(sb.TotalFileCount), sb.TotalSize, int(sa.TotalFileCount), sa.TotalSize, nil
}

var urlCredentials = regexp.MustCompile(`(://)[^\s/@:]*:[^\s/@]*@`)

// redactURLCredentials replaces user:password@ in any URL of s with ***@, so
// a repository password in an error text is never stored or shown.
func redactURLCredentials(s string) string {
	return urlCredentials.ReplaceAllString(s, "${1}***@")
}

// hold tags the anomaly's previous snapshot so retention keeps it. Tagging
// needs an exclusive lock and rewrites the snapshot under a new ID; on failure
// (e.g. a backup is running, or a stale lock) Held stays false, HoldError says
// why, and the next refresh retries.
func (s *Scheduler) hold(ctx context.Context, a *state.Anomaly, repo *restic.Client) {
	// repo nil: a client's snapshot, found in the hot repositories.
	if repo == nil {
		var err error
		if repo, err = s.hot.ForSnapshot(ctx, a.PrevID); err != nil {
			a.HoldError = redactURLCredentials(err.Error())
			s.log.Warn("could not hold snapshot yet, will retry", "snapshot", a.PrevID, "err", err)
			return
		}
	}
	if err := repo.Tag(ctx, a.PrevID, []string{restic.TagHold}, nil); err != nil {
		a.HoldError = redactURLCredentials(err.Error())
		s.log.Warn("could not hold snapshot yet, will retry", "snapshot", a.PrevID, "err", err)
		return
	}
	a.Held, a.HoldError = true, ""
	snaps, err := repo.Snapshots(ctx)
	if err != nil {
		return
	}
	for _, sn := range snaps {
		if strings.HasPrefix(sn.Original, a.PrevID) {
			a.PrevID = sn.ShortID
		}
	}
}

// maybeSampleSize records a repo-size sample at most once per 24h, from the
// size cache (see measure). Hot is required; offsite storages without a
// figure are left out.
func (s *Scheduler) maybeSampleSize(ctx context.Context) {
	if !forecast.DueForSample(s.store.LastSizeSampleAt(), time.Now(), 24*time.Hour) {
		return
	}
	sizes := s.store.SizesSnapshot()
	if sizes[HotKey].MeasuredAt.IsZero() {
		return // not measured yet
	}
	sample := state.SizeSample{At: time.Now(), HotStored: int64(sizes[HotKey].Stored)}
	for _, o := range s.cfg.Load().Offsite {
		z := sizes[o.ID]
		if z.MeasuredAt.IsZero() {
			continue
		}
		if sample.Offsite == nil {
			sample.Offsite = map[string]int64{}
		}
		sample.Offsite[o.ID] = int64(z.Stored)
	}
	s.store.AppendSizeSample(sample)
	s.log.Info("recorded size sample", "hot", sample.HotStored, "offsite", sample.Offsite)
}

func (s *Scheduler) acquire(job string) bool {
	_, ok := s.tryAcquire(job)
	return ok
}

// tryAcquire takes the job lock for job, or returns the job that holds it.
func (s *Scheduler) tryAcquire(job string) (running string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running != "" {
		s.log.Warn("skip job, another running", "want", job, "running", s.running)
		return s.running, false
	}
	s.running = job
	return job, true
}

// ErrBusy: another job holds the job lock. The error text names it.
var ErrBusy = errors.New("a job is already running")

// A prep checks a request with the job lock held and returns its work.
type (
	prep func(context.Context) (work, error)
	work func(context.Context) error
)

// admit takes the job lock for job and runs prep with it held, so what prep
// checked cannot change before the work runs. With wait the work runs here
// and its error is returned. Otherwise it runs in a new goroutine that keeps
// the lock until it ends, and nil means it has started. The lock is released
// on every path: when prep refuses or panics, and when the work ends or
// panics (a panic in the background is recorded as a failed job).
func (s *Scheduler) admit(ctx context.Context, job string, wait bool, p prep) error {
	if running, ok := s.tryAcquire(job); !ok {
		return fmt.Errorf("%w: %s", ErrBusy, running)
	}
	handed := false
	defer func() {
		if !handed {
			s.release()
		}
	}()
	w, err := p(ctx)
	if err != nil {
		return err
	}
	if wait {
		return w(ctx)
	}
	handed = true
	go func() {
		start := time.Now()
		defer s.release()
		defer func() {
			if r := recover(); r != nil {
				msg := fmt.Sprintf("%s stopped by an internal error: %v", job, r)
				s.log.Error(msg)
				s.record(state.JobResult{Job: job, StartedAt: start, EndedAt: time.Now(), Message: msg})
				s.alert(job+" failed", msg)
			}
		}()
		if err := w(context.Background()); err != nil {
			s.log.Error(job+" failed", "err", err)
		}
	}()
	return nil
}

// scheduledLabels names the timed jobs on the waiting list.
var scheduledLabels = map[string]string{"mirror": "Machines go offsite", "check": "Integrity check", "verify": "Test restore"}

// runScheduled runs job ("mirror", "check" or "verify") at its time due. Like
// a folder set it waits its turn on the waiting list while another job runs,
// recording nothing. Only when it is still waiting at its next time is that
// occurrence recorded as failed (for each storage for the copy and the check,
// as their runs are) and alerted; the entry keeps waiting. Started by hand
// the API answers 409 instead.
func (s *Scheduler) runScheduled(ctx context.Context, job string, due time.Time) {
	if !s.enqueue(job, scheduledLabels[job], due.Truncate(time.Minute)) {
		s.missed(job)
		return
	}
	go func() {
		if !s.acquireWait(ctx, job) {
			return
		}
		defer s.release()
		switch job {
		case "mirror":
			s.mirror(ctx)
		case "check":
			s.check(ctx)
		case "verify":
			s.verify(ctx)
		}
	}()
}

// missed records that job, still waiting, did not run at its last time.
func (s *Scheduler) missed(job string) {
	s.mu.Lock()
	running := s.running
	var since time.Time
	if i := slices.IndexFunc(s.waiting, func(w Waiting) bool { return w.Job == job }); i >= 0 {
		since = s.waiting[i].Since
	}
	s.mu.Unlock()
	if running == "" {
		running = "the jobs before it"
	}
	now := time.Now()
	msg := "did not run: waited since " + since.Format("15:04") + " for " + running + " to finish"
	targets := []string{""}
	if job == "verify" {
		targets = append([]string{HotKey}, s.cfg.Load().OffsiteIDs()...)
	} else if len(s.cfg.Load().Offsite) > 0 {
		targets = s.cfg.Load().OffsiteIDs()
	}
	for _, t := range targets {
		s.store.RecordJob(state.JobResult{Job: job, Target: t, StartedAt: now, EndedAt: now, Message: msg}) // ran nothing: nothing to measure
	}
	title := map[string]string{"mirror": "mirror failed", "check": "integrity check failed", "verify": "restore verification FAILED"}[job]
	go s.alert(title, msg) // an alert can block for a long time; not the tick loop
}

func (s *Scheduler) release() {
	s.mu.Lock()
	s.running = ""
	s.mu.Unlock()
}

func (s *Scheduler) alert(title, body string) {
	if s.note == nil {
		return
	}
	s.note.Notify(context.Background(), title, body)
}
