// Package state tracks the outcome of recurring jobs and per-client freshness,
// persisting to a JSON file so history survives restarts. It is the source of
// truth the dashboard and staleness alerting read from.
package state

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

// JobResult records one execution of a named job (mirror/check/prune).
type JobResult struct {
	Job       string    `json:"job"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	OK        bool      `json:"ok"`
	Message   string    `json:"message"`
	Output    string    `json:"output,omitempty"`
	Target    string    `json:"target,omitempty"` // offsite storage id; "" for hot/server jobs
	// BytesAdded is the data this run added to its storage, when known: set
	// by the mirror (growth of the storage) and by a server backup (restic's
	// data added). Nil when not known.
	BytesAdded *uint64 `json:"bytes_added,omitempty"`
}

// JobKey is the LastByJob key: job, or job@target for a per-storage job.
func JobKey(job, target string) string {
	if target == "" {
		return job
	}
	return job + "@" + target
}

// SizeSample records a repo-size measurement at a point in time.
type SizeSample struct {
	At         time.Time        `json:"at"`
	HotStored  int64            `json:"hot_stored"`
	ColdStored int64            `json:"cold_stored"`
	Offsite    map[string]int64 `json:"offsite,omitempty"`
}

// Size is the cached size of one storage ("hot" or an offsite storage id),
// measured in the background so pages never wait for restic.
type Size struct {
	Stored     uint64    `json:"total_size"`             // raw-data: what the storage holds
	Logical    uint64    `json:"logical_size,omitempty"` // restore-size: the files it restores to
	Snapshots  int       `json:"snapshots_count"`
	MeasuredAt time.Time `json:"measured_at"` // zero: never measured
	Measuring  bool      `json:"measuring"`
}

// Outcome is the result of a client's most recent backup run (report-derived).
// Kept separate from Client (which is rebuilt from snapshots each tick) so the
// freshness refresh can't clobber it. ConsecutiveFailures is maintained server-side.
type Outcome struct {
	OK                  bool      `json:"ok"`
	Message             string    `json:"message"`
	ConsecutiveFailures int       `json:"consecutive_failures"`
	At                  time.Time `json:"at"`
}

// VerifyResult records the most recent test restore. Since 0.44 it is the
// run's summary (Client and File stay empty); VerifyItems has the details.
type VerifyResult struct {
	Time    time.Time `json:"time"`
	OK      bool      `json:"ok"`
	Client  string    `json:"client"`
	File    string    `json:"file"`
	Bytes   uint64    `json:"bytes"`
	Err     string    `json:"err,omitempty"`
	Summary string    `json:"summary,omitempty"`
}

// VerifyItem is the test restore of one source on one storage: Storage is
// the storage id ("hot" for this server's copy), Version the version tested.
// Matched counts the files that equal the live original (folder sets only).
// Note says why nothing was tested ("no backup here yet").
type VerifyItem struct {
	Storage string `json:"storage"`
	Source  string `json:"source"`
	Version string `json:"version,omitempty"`
	Files   int    `json:"files"`
	Bytes   uint64 `json:"bytes"`
	Matched int    `json:"matched"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Note    string `json:"note,omitempty"`
}

// Client is the freshness view of one host that pushes to the hot repo.
type Client struct {
	Hostname     string    `json:"hostname"`
	LastSnapshot time.Time `json:"last_snapshot"`
	SnapshotID   string    `json:"snapshot_id"`
	Paths        []string  `json:"paths"`
	Stale        bool      `json:"stale"`
	HotOnly      bool      `json:"hot_only,omitempty"` // excluded from the offsite mirror
	OwnRepo      bool      `json:"own_repo,omitempty"` // has its own repository and login
	// Busy is set only in the status API: the client is reporting a running
	// backup or restore right now. Never stored.
	Busy bool `json:"busy,omitempty"`
	// From the client's last check-in; set only in the status API.
	AgentVersion string     `json:"agent_version,omitempty"`
	Managed      bool       `json:"managed,omitempty"`
	SeenAt       *time.Time `json:"seen_at,omitempty"`
	// ManagementOff: the dashboard has settings for this client, but the
	// client says it does not accept them. Status API only.
	ManagementOff bool `json:"management_off,omitempty"`
	// MissingPaths are server-required paths that the client's newest backup
	// does not cover.
	MissingPaths []string `json:"missing_paths,omitempty"`
	// Anomaly is set when the latest backup lost a large share of its files; it
	// stays until dismissed on the dashboard.
	Anomaly *Anomaly `json:"anomaly,omitempty"`
	Size    uint64   `json:"size"` // latest snapshot's logical size
	// Storage is set only for a server folder set: the id of the offsite
	// storage this row was read from. Empty for clients of a hot repository.
	Storage string `json:"storage,omitempty"`
}

// Anomaly records a suspected mass deletion between two snapshots of a host.
type Anomaly struct {
	At          time.Time `json:"at"`
	PrevID      string    `json:"prev_id"` // last snapshot before the drop (the one to restore from)
	NewID       string    `json:"new_id"`
	FilesBefore int       `json:"files_before"`
	FilesAfter  int       `json:"files_after"`
	BytesBefore uint64    `json:"bytes_before"`
	BytesAfter  uint64    `json:"bytes_after"`
	// Held is true once PrevID carries the hold tag (retention cannot drop it).
	Held bool `json:"held"`
	// HoldError is why the last attempt to keep PrevID failed (for example a
	// stale lock in its repository). Empty once it is held.
	HoldError string `json:"hold_error,omitempty"`
	// Storage is set only for a server folder set: the id of the offsite
	// storage whose repository holds PrevID and NewID. A set stored on several
	// storages is checked on each; the hold, the review and the release act
	// on this one. Empty for clients (hot repository).
	Storage string `json:"storage,omitempty"`
}

// ClientInfo is what a client last told the server about itself in a check-in.
type ClientInfo struct {
	SeenAt         time.Time       `json:"seen_at"`
	AgentVersion   string          `json:"agent_version,omitempty"`
	Managed        bool            `json:"managed"`         // the client accepts settings from the server
	AppliedVersion int             `json:"applied_version"` // last settings push it applied
	Settings       json.RawMessage `json:"settings,omitempty"`
	// IgnoredExcludes are the client's own exclude patterns it is not applying
	// because they could reach a server-required path.
	IgnoredExcludes []string `json:"ignored_excludes,omitempty"`
	// OffsiteWish are extra offsite storage ids the client asks for.
	OffsiteWish []string `json:"offsite_wish,omitempty"`
}

// Store is the persisted, concurrency-safe application state.
type Store struct {
	mu      sync.Mutex
	path    string
	History []JobResult       `json:"history"`
	Clients map[string]Client `json:"clients"`
	// LastByJob is the most recent result per job name, for quick dashboard reads.
	LastByJob      map[string]JobResult  `json:"last_by_job"`
	ClientOutcomes map[string]Outcome    `json:"client_outcomes"`
	ClientInfo     map[string]ClientInfo `json:"client_info,omitempty"`
	LastVerify     *VerifyResult         `json:"last_verify,omitempty"`
	VerifyItems    []VerifyItem          `json:"verify_items,omitempty"`
	SizeSamples    []SizeSample          `json:"size_samples,omitempty"`
	Sizes          map[string]Size       `json:"sizes,omitempty"`
}

// Load reads the store from path, or returns an empty one if it doesn't exist.
func Load(path string) (*Store, error) {
	s := &Store{path: path, Clients: map[string]Client{}, LastByJob: map[string]JobResult{}, ClientOutcomes: map[string]Outcome{}}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, s); err != nil {
		return nil, err
	}
	if s.Clients == nil {
		s.Clients = map[string]Client{}
	}
	if s.LastByJob == nil {
		s.LastByJob = map[string]JobResult{}
	}
	if s.ClientOutcomes == nil {
		s.ClientOutcomes = map[string]Outcome{}
	}
	for k, v := range s.Sizes {
		v.Measuring = false // a measurement does not survive a restart
		s.Sizes[k] = v
	}
	s.path = path
	return s, nil
}

// RecordJob appends a result, updates the per-job index, and persists.
func (s *Store) RecordJob(r JobResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.History = append(s.History, r)
	// Cap history to the most recent 200 entries.
	if len(s.History) > 200 {
		s.History = s.History[len(s.History)-200:]
	}
	s.LastByJob[JobKey(r.Job, r.Target)] = r
	s.save()
}

// SetClients replaces the client freshness map and persists.
func (s *Store) SetClients(clients map[string]Client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Clients = clients
	s.save()
}

// UpdateClients edits the client freshness map in place under the lock and
// persists. Two refreshers share the map (hot clients, server folder sets);
// each changes only its own rows through this.
func (s *Store) UpdateClients(fn func(map[string]Client)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Clients == nil {
		s.Clients = map[string]Client{}
	}
	fn(s.Clients)
	s.save()
}

// SetClientInfo records a client's latest check-in and persists it, so the
// dashboard can show a timer-driven client's settings between its runs.
func (s *Store) SetClientInfo(host string, info ClientInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ClientInfo == nil {
		s.ClientInfo = map[string]ClientInfo{}
	}
	s.ClientInfo[host] = info
	s.save()
}

// ClientInfoFor returns host's last check-in (zero value if none).
func (s *Store) ClientInfoFor(host string) ClientInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ClientInfo[host]
}

// ClearAnomaly dismisses host's anomaly and persists.
func (s *Store) ClearAnomaly(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.Clients[host]; ok {
		c.Anomaly = nil
		s.Clients[host] = c
		s.save()
	}
}

// SetOutcome records a client's latest run outcome and persists.
func (s *Store) SetOutcome(host string, o Outcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ClientOutcomes[host] = o
	s.save()
}

// OutcomeFor returns the stored outcome for host (zero value if none).
func (s *Store) OutcomeFor(host string) Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ClientOutcomes[host]
}

// SetVerify records the latest test restore (summary and details) and persists.
func (s *Store) SetVerify(r VerifyResult, items []VerifyItem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.LastVerify = &r
	s.VerifyItems = items
	s.save()
}

// AppendSizeSample records a repo-size sample, caps the series at 400 newest,
// and persists.
func (s *Store) AppendSizeSample(sample SizeSample) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.SizeSamples = append(s.SizeSamples, sample)
	if len(s.SizeSamples) > 400 {
		s.SizeSamples = s.SizeSamples[len(s.SizeSamples)-400:]
	}
	s.save()
}

// SizeSamplesSnapshot returns a copy of the size series under lock.
func (s *Store) SizeSamplesSnapshot() []SizeSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SizeSample, len(s.SizeSamples))
	copy(out, s.SizeSamples)
	return out
}

// LastSizeSampleAt returns the timestamp of the newest sample (zero if none).
func (s *Store) LastSizeSampleAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.SizeSamples) == 0 {
		return time.Time{}
	}
	return s.SizeSamples[len(s.SizeSamples)-1].At
}

// UpdateSize edits the cached size of key under the lock and persists.
func (s *Store) UpdateSize(key string, fn func(*Size)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Sizes == nil {
		s.Sizes = map[string]Size{}
	}
	v := s.Sizes[key]
	fn(&v)
	s.Sizes[key] = v
	s.save()
}

// SizesSnapshot returns a copy of the cached sizes.
func (s *Store) SizesSnapshot() map[string]Size {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]Size, len(s.Sizes))
	for k, v := range s.Sizes {
		out[k] = v
	}
	return out
}

// View is a lock-free, read-only copy of the store for handlers to consume.
type View struct {
	History        []JobResult          `json:"history"`
	Clients        map[string]Client    `json:"clients"`
	LastByJob      map[string]JobResult `json:"last_by_job"`
	ClientOutcomes map[string]Outcome   `json:"client_outcomes"`
	LastVerify     *VerifyResult        `json:"last_verify,omitempty"`
	VerifyItems    []VerifyItem         `json:"verify_items,omitempty"`
}

// Snapshot returns a deep-ish copy safe for read-only handlers.
func (s *Store) Snapshot() View {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := View{
		History:        append([]JobResult(nil), s.History...),
		Clients:        make(map[string]Client, len(s.Clients)),
		LastByJob:      make(map[string]JobResult, len(s.LastByJob)),
		ClientOutcomes: make(map[string]Outcome, len(s.ClientOutcomes)),
		VerifyItems:    append([]VerifyItem(nil), s.VerifyItems...),
	}
	for k, v := range s.Clients {
		cp.Clients[k] = v
	}
	for k, v := range s.LastByJob {
		cp.LastByJob[k] = v
	}
	for k, v := range s.ClientOutcomes {
		cp.ClientOutcomes[k] = v
	}
	if s.LastVerify != nil {
		v := *s.LastVerify
		cp.LastVerify = &v
	}
	return cp
}

// save writes atomically (temp file + rename). Caller must hold the lock.
func (s *Store) save() {
	if s.path == "" {
		return
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, s.path)
}
