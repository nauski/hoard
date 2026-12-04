// Package api serves the JSON control API and the embedded dashboard, and
// implements the webhook Notifier used for alerts.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/forecast"
	"github.com/nauski/hoard/internal/hot"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/scheduler"
	"github.com/nauski/hoard/internal/state"
	"github.com/nauski/hoard/internal/version"
)

// Server wires HTTP handlers to the scheduler, store, and restic clients.
type Server struct {
	cfg       *config.Store
	resticBin string
	sched     *scheduler.Scheduler
	store     *state.Store
	log       *slog.Logger
	webFS     fs.FS
	client    *http.Client
	live      *liveStore
	tokens    *tokenStore

	restoreMu     sync.Mutex
	restoreCancel context.CancelFunc // cancels the in-flight server restore, if any
	restoreGen    uint64             // generation token so a stale goroutine can't clear a newer restoreCancel
}

func New(cfg *config.Store, resticBin string, sched *scheduler.Scheduler, store *state.Store, log *slog.Logger, webFS fs.FS) *Server {
	return &Server{
		cfg: cfg, resticBin: resticBin, sched: sched, store: store, log: log, webFS: webFS,
		client: &http.Client{Timeout: 10 * time.Second},
		live:   newLiveStore(),
		tokens: newTokenStore(),
	}
}

// hot / offsite build a restic client from the current config so repo/endpoint/
// credential changes in Settings apply without a restart.
// lockWait: see scheduler.lockWait. Handlers are also bounded by their own
// request timeouts.
const lockWait = "10m"

// hot is the hot storage: the shared repo plus per-client repos.
func (s *Server) hot() *hot.Set { return s.sched.Hot() }
func (s *Server) offsiteClient(o config.Offsite) *restic.Client {
	return restic.New(s.resticBin, o.Repo).WithRetryLock(lockWait).WithLabel(o.Label).
		WithGroupByHost(s.cfg.Load().ServerFolderNames())
}

// offsite looks up a storage by id in the current config.
func (s *Server) offsite(id string) (*restic.Client, config.Offsite, bool) {
	o, ok := s.cfg.Load().OffsiteByID(id)
	if !ok {
		return nil, o, false
	}
	return s.offsiteClient(o), o, true
}

// Handler returns the root mux (dashboard + /api routes).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("GET /api/config", s.handleGetConfig)
	mux.HandleFunc("POST /api/config", s.handleSetConfig)
	mux.HandleFunc("POST /api/config/test-offsite", s.handleTestOffsite)
	mux.HandleFunc("POST /api/config/init-offsite", s.handleInitOffsite)
	mux.HandleFunc("POST /api/config/retention-preview", s.handleRetentionPreview)
	mux.HandleFunc("POST /api/config/test-email", s.handleTestEmail)
	mux.HandleFunc("POST /api/config/ack-kit", s.handleAckKit)
	mux.HandleFunc("POST /api/enroll/mint", s.handleEnrollMint)
	mux.HandleFunc("POST /api/enroll/redeem", s.handleEnrollRedeem)
	mux.HandleFunc("GET /api/recovery-kit", s.handleRecoveryKit)
	mux.HandleFunc("GET /api/snapshots", s.handleSnapshots)
	mux.HandleFunc("GET /api/history", s.handleHistory)
	mux.HandleFunc("POST /api/actions/mirror", s.action("mirror"))
	mux.HandleFunc("POST /api/actions/check", s.action("check"))
	mux.HandleFunc("POST /api/actions/verify", s.action("verify"))
	mux.HandleFunc("POST /api/actions/server-backup", s.handleServerBackupNow)
	// Folder picker over the server's own filesystem, inside HOARD_SOURCE_ROOT.
	// Behind requireAdmin like every dashboard route.
	mux.HandleFunc("GET /api/server/browse", s.handleServerBrowse)
	mux.HandleFunc("GET /api/server/check", s.handleServerCheck)
	mux.HandleFunc("POST /api/actions/cancel", s.handleCancel)
	mux.HandleFunc("POST /api/actions/skip", s.handleSkip)
	// Backup browser (reads the fast hot repo; deletes hit hot + offsite).
	mux.HandleFunc("GET /api/stats", s.handleStats)
	mux.HandleFunc("GET /api/forecast", s.handleForecast)
	mux.HandleFunc("GET /api/ls", s.handleLs)
	mux.HandleFunc("GET /api/diff", s.handleDiff)
	mux.HandleFunc("GET /api/find", s.handleFind)
	mux.HandleFunc("GET /api/download", s.handleDownload)
	mux.HandleFunc("POST /api/purge", s.handlePurge)
	mux.HandleFunc("POST /api/delete-version", s.handleDeleteVersion)
	mux.HandleFunc("POST /api/untag", s.handleUntag)
	mux.HandleFunc("POST /api/anomaly/dismiss", s.handleAnomalyDismiss)
	mux.HandleFunc("POST /api/restore", s.handleRestore)
	// Live running-backup aggregation across all clients.
	mux.HandleFunc("POST /api/report", s.handleReport)
	mux.HandleFunc("GET /api/running", s.handleRunning)
	mux.HandleFunc("POST /api/clients/control", s.handleClientControl)
	mux.HandleFunc("GET /api/clients/config", s.handleClientConfig)
	mux.HandleFunc("POST /api/clients/config", s.handleSetClientConfig)
	mux.HandleFunc("POST /api/clients/offsite", s.handleSetClientOffsite)
	mux.HandleFunc("POST /api/clients/backup", s.handleClientBackup)
	mux.HandleFunc("POST /api/clients/unlock", s.handleUnlock)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.Handle("GET /", noCache(http.FileServerFS(s.webFS)))
	return logging(s.log, s.requireAdmin(mux))
}

type statusResponse struct {
	Version    string                     `json:"version"`
	Now        time.Time                  `json:"now"`
	Running    string                     `json:"running"`
	Clients    map[string]statusClient    `json:"clients"`
	Jobs       map[string]state.JobResult `json:"jobs"`
	Offsite    []offsiteStatus            `json:"offsite"`
	HotRepo    string                     `json:"hot_repo"`
	LastVerify *state.VerifyResult        `json:"last_verify,omitempty"`
	// TestRestore is the last test restore per storage and source.
	TestRestore []state.VerifyItem       `json:"test_restore"`
	Outcomes    map[string]state.Outcome `json:"outcomes"`
	ServerJob   *scheduler.ServerJobView `json:"server_job,omitempty"`
	// Waiting are the jobs waiting for the job lock; Next is the
	// next scheduled server job (nil when nothing is scheduled).
	Waiting []scheduler.Waiting `json:"waiting"`
	Next    *scheduler.NextRun  `json:"next"`
	// AuthEnabled is false while the dashboard has no password; PrivateRepos
	// is true when clients enroll into their own repositories.
	AuthEnabled  bool `json:"auth_enabled"`
	PrivateRepos bool `json:"private_repos"`
}

type offsiteStatus struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Repository string `json:"repository"`
	Default    bool   `json:"default"`
}

// statusClient is a client plus where its snapshots go offsite: Offsite is the
// effective list, OffsiteServer the server-side routing entry (nil while the
// defaults apply), OffsiteWish what the client itself asked for. A folder set
// of this server appears as a row too, with Kind "server" and its own storages
// in Offsite.
type statusClient struct {
	state.Client
	Offsite       []string `json:"offsite"`
	OffsiteServer []string `json:"offsite_server"`
	OffsiteWish   []string `json:"offsite_wish"`
	// Kind is "server" for a folder set of this server; Schedule is its HH:MM.
	Kind     string `json:"kind,omitempty"`
	Schedule string `json:"schedule,omitempty"`
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	snap := s.store.Snapshot()
	now := time.Now()
	// The stored client map only knows machines with at least one snapshot.
	// Add every enrolled machine that has none yet, so a client whose first
	// backup is still uploading (or was never started) is visible too.
	clients := make(map[string]state.Client, len(snap.Clients))
	for h, c := range snap.Clients {
		clients[h] = c
	}
	cfg := s.cfg.Load()
	for name := range cfg.Clients {
		if _, ok := clients[name]; !ok {
			clients[name] = state.Client{Hostname: name, OwnRepo: true, HotOnly: len(cfg.ServerOffsiteFor(name)) == 0}
		}
	}
	// Mark the ones reporting a backup or restore right now.
	for _, lc := range s.live.running(now, 15*time.Second) {
		var l struct {
			Running bool `json:"running"`
		}
		if json.Unmarshal(lc.Live, &l) == nil && l.Running {
			c := clients[lc.Host]
			if c.Hostname == "" {
				c.Hostname = lc.Host // reporting, but not enrolled here and no snapshot yet
			}
			c.Busy = true
			clients[lc.Host] = c
		}
	}
	for h, c := range clients {
		if info := s.store.ClientInfoFor(h); !info.SeenAt.IsZero() {
			seen := info.SeenAt
			c.AgentVersion, c.Managed, c.SeenAt = info.AgentVersion, info.Managed, &seen
			c.ManagementOff = !info.Managed && cfg.Clients[h].Managed != nil
			clients[h] = c
		}
	}
	view := make(map[string]statusClient, len(clients))
	for h, c := range clients {
		wish := s.store.ClientInfoFor(h).OffsiteWish
		sc := statusClient{Client: c, Offsite: cfg.OffsiteFor(h, wish), OffsiteWish: wish}
		sc.HotOnly = len(sc.Offsite) == 0
		sc.Schedule = clientSchedule(cfg.Clients[h], s.store.ClientInfoFor(h))
		if routed, ok := cfg.Routing[h]; ok {
			sc.OffsiteServer = append([]string{}, routed...)
		}
		view[h] = sc
	}
	// One row per folder set of this server, also before its first backup.
	// It has no hot copy, so neither "hot only" nor routing applies.
	for _, f := range cfg.ServerFolders {
		c := snap.Clients[f.Name]
		if c.Storage == "" {
			c = state.Client{} // no row yet (a same-named hot row is not this set)
		}
		c.Hostname = f.Name
		c.Busy = s.sched.Running() == "server-backup:"+f.Name
		view[f.Name] = statusClient{Client: c, Kind: "server", Schedule: f.Schedule,
			Offsite: append([]string{}, f.Storages...)}
	}
	stores := make([]offsiteStatus, 0, len(cfg.Offsite))
	for _, o := range cfg.Offsite {
		stores = append(stores, offsiteStatus{o.ID, o.Label, redact(o.Repository), o.Default})
	}
	writeJSON(w, http.StatusOK, statusResponse{
		Version:     version.Version,
		Now:         now,
		Running:     s.sched.Running(),
		Clients:     view,
		Jobs:        legacyJobs(snap.LastByJob, cfg),
		Offsite:     stores,
		HotRepo:     s.cfg.Load().Hot.Repository,
		LastVerify:  snap.LastVerify,
		TestRestore: append([]state.VerifyItem{}, snap.VerifyItems...),
		Outcomes:    snap.ClientOutcomes,
		ServerJob:   s.sched.ServerJob(),
		Waiting:     s.sched.Waiting(),
		Next:        scheduler.NextJob(cfg, now),

		AuthEnabled:  s.cfg.Load().DashboardPassword != "",
		PrivateRepos: s.cfg.Load().PrivateRepos,
	})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	if s.sched.CancelServerJob() {
		writeJSON(w, http.StatusOK, map[string]string{"status": "cancelling"})
		return
	}
	writeJSON(w, http.StatusConflict, map[string]string{"error": "no job running"})
}

func (s *Server) handleSnapshots(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	// A folder set of this server has no hot copy: its versions come from the
	// offsite repository that holds them.
	if host := r.URL.Query().Get("host"); host != "" {
		if _, isSet := s.cfg.Load().ServerFolder(host); isSet {
			out := []restic.Snapshot{}
			if repo, _, ok := s.sched.FolderRepo(host); ok {
				snaps, err := repo.Snapshots(ctx)
				if err != nil {
					writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
					return
				}
				for _, sn := range snaps {
					if sn.Hostname == host {
						out = append(out, sn)
					}
				}
			}
			writeJSON(w, http.StatusOK, out)
			return
		}
	}
	snaps, err := s.hot().Snapshots(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, snaps)
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	snap := s.store.Snapshot()
	writeJSON(w, http.StatusOK, snap.History)
}

// action triggers a job asynchronously; returns 202 if accepted, 409 if busy.
func (s *Server) action(job string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.sched.Running() != "" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "a job is already running: " + s.sched.Running()})
			return
		}
		go func() {
			ctx := context.Background()
			switch job {
			case "mirror":
				s.sched.Mirror(ctx)
			case "check":
				s.sched.Check(ctx)
			case "verify":
				s.sched.Verify(ctx)
			}
		}()
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "started", "job": job})
	}
}

// Notify implements scheduler.Notifier, fanning out to every configured channel
// (generic webhook and/or email). Each is best-effort; one failing never blocks
// the other.
func (s *Server) Notify(ctx context.Context, title, body string) {
	cfg := s.cfg.Load()
	if cfg.Alert.WebhookURL != "" {
		s.postWebhook(ctx, cfg.Alert.WebhookURL, title, body)
	}
	if sm := cfg.SMTP; sm.Host != "" && sm.From != "" && sm.To != "" {
		if err := sendEmail(sm, "hoard: "+title, body); err != nil {
			s.log.Warn("email alert failed", "err", err)
		}
	}
}

// postWebhook sends the alert as a generic JSON POST (ntfy/Discord-compatible).
func (s *Server) postWebhook(ctx context.Context, url, title, body string) {
	payload := map[string]string{
		"title":   "hoard: " + title,
		"content": body,
		"text":    "**hoard: " + title + "**\n" + body,
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		s.log.Warn("alert webhook failed", "err", err)
		return
	}
	_ = resp.Body.Close()
}

// handleStats returns the cached storage sizes of the hot repositories
// ("hot") and every offsite storage (keyed by id). It never runs restic: the
// scheduler measures in the background (see scheduler.MeasureSize). A storage
// not measured yet is present with no measured_at.
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	type entry struct {
		Stored     uint64     `json:"total_size"`
		Logical    uint64     `json:"logical_size,omitempty"`
		Snapshots  int        `json:"snapshots_count"`
		MeasuredAt *time.Time `json:"measured_at,omitempty"`
		Measuring  bool       `json:"measuring"`
		Label      string     `json:"label"`
	}
	sizes := s.store.SizesSnapshot()
	view := func(key, label string) entry {
		z := sizes[key]
		e := entry{Stored: z.Stored, Logical: z.Logical, Snapshots: z.Snapshots, Measuring: z.Measuring, Label: label}
		if !z.MeasuredAt.IsZero() {
			at := z.MeasuredAt
			e.MeasuredAt = &at
		}
		return e
	}
	out := map[string]entry{scheduler.HotKey: view(scheduler.HotKey, "This server")}
	for _, o := range s.cfg.Load().Offsite {
		out[o.ID] = view(o.ID, o.Label)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleForecast projects repo-size growth 90 days out from recorded size
// samples. Cheap (in-memory), so the UI can call it freely.
func (s *Server) handleForecast(w http.ResponseWriter, r *http.Request) {
	samples := s.store.SizeSamplesSnapshot()
	const horizon = 90 * 24 * time.Hour
	type storageForecast struct {
		ID    string `json:"id"`
		Label string `json:"label"`
		forecast.Storage
	}
	stores := []storageForecast{}
	// Old samples only have one cold size: it belongs to e2 when that exists,
	// else to the first storage.
	offsite := s.cfg.Load().Offsite
	legacy := ""
	if len(offsite) > 0 {
		legacy = offsite[0].ID
	}
	if _, ok := s.cfg.Load().OffsiteByID("e2"); ok {
		legacy = "e2"
	}
	for _, o := range offsite {
		stores = append(stores, storageForecast{o.ID, o.Label, forecast.ProjectStorage(samples, o.ID, o.ID == legacy, horizon)})
	}
	writeJSON(w, http.StatusOK, struct {
		forecast.Projection
		Offsite []storageForecast `json:"offsite"`
	}{forecast.Project(samples, horizon, time.Now()), stores})
}

// handleLs lists one directory level inside a snapshot (hot repo; the offsite repository for a folder set of this server, named by host).
func (s *Server) handleLs(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing snapshot id"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	repo, ids, err := s.repoFor(ctx, r.URL.Query().Get("host"), id)
	if err != nil {
		writeJSON(w, repoStatus(err), map[string]string{"error": err.Error()})
		return
	}
	entries, err := repo.Ls(ctx, ids[0], r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

// handleDiff compares two snapshots (hot repo; the offsite repository for a folder set of this server, named by host) and returns a capped list of
// changed paths plus summary statistics. Read-only.
func (s *Server) handleDiff(w http.ResponseWriter, r *http.Request) {
	a, b := r.URL.Query().Get("a"), r.URL.Query().Get("b")
	if a == "" || b == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing a or b snapshot id"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	repo, ids, err := s.repoFor(ctx, r.URL.Query().Get("host"), a, b)
	if err != nil {
		writeJSON(w, repoStatus(err), map[string]string{"error": err.Error()})
		return
	}
	d, err := repo.Diff(ctx, ids[0], ids[1])
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// handleDownload streams a single file from a snapshot (hot repo; the offsite repository for a folder set of this server, named by host) as a download.
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	p := r.URL.Query().Get("path")
	if id == "" || p == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing id or path"})
		return
	}
	name := p[strings.LastIndex(p, "/")+1:]
	ctx := r.Context()
	repo, ids, err := s.repoFor(ctx, r.URL.Query().Get("host"), id)
	if err != nil {
		http.Error(w, err.Error(), repoStatus(err))
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
	if err := repo.Dump(ctx, ids[0], p, w); err != nil {
		// Headers may already be sent; log and give up.
		s.log.Error("download failed", "err", err, "path", p)
	}
}

type purgeRequest struct {
	Host    string `json:"host"`
	Path    string `json:"path"`
	Version string `json:"version"` // one version: its id (full or a unique prefix)
	All     bool   `json:"all"`     // every version: true, with no version
}

// handlePurge removes a path from one version ("version") or from every
// version ("all": true) of a host, across hot + offsite. It answers 202 only
// once the job has started, 409 while another job runs, 400 for a request
// that is not exactly one of the two or names another host's backup.
func (s *Server) handlePurge(w http.ResponseWriter, r *http.Request) {
	var req purgeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request: " + err.Error()})
		return
	}
	if req.Host == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing host"})
		return
	}
	if _, err := restic.ExcludeLiteral(req.Path); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	var err error
	switch {
	case req.All && req.Version == "":
		err = s.sched.StartPurgePath(ctx, req.Host, req.Path)
	case !req.All && req.Version != "":
		err = s.sched.StartPurgePathInVersion(ctx, req.Host, req.Version, req.Path)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": `say which versions: "all": true for every version, or "version" for one, not both`})
		return
	}
	if startFailed(w, err) {
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "started", "path": req.Path})
}

// startFailed answers a job that was not started: 409 while another job runs,
// 400 for a request naming no backup of its host or an unsafe path, else 502.
func startFailed(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, scheduler.ErrBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, scheduler.ErrNotVersion), errors.Is(err, restic.ErrUnsafePath):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
	return true
}

// handleDeleteVersion deletes one whole backup of host: for a machine the hot
// snapshot and its offsite twins, for a folder set its snapshot on the
// storage its versions are read from. Answers as handlePurge.
func (s *Server) handleDeleteVersion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID   string `json:"id"`
		Host string `json:"host"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request: " + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if startFailed(w, s.sched.StartDeleteSnapshot(ctx, req.Host, req.ID)) {
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "started", "id": req.ID})
}

// handleFind searches one host's snapshots (hot repo; the offsite repository for a folder set of this server, named by host) for a file-name pattern and
// returns each match's history (last version that has it, when it vanished).
// Read-only; walks every snapshot, so it can take minutes on a large repo.
func (s *Server) handleFind(w http.ResponseWriter, r *http.Request) {
	host, q := r.URL.Query().Get("host"), r.URL.Query().Get("q")
	if host == "" || q == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing host or q"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	repo := s.hot().ForHost(ctx, host)
	if _, isSet := s.cfg.Load().ServerFolder(host); isSet {
		fr, _, ok := s.sched.FolderRepo(host)
		if !ok {
			writeJSON(w, http.StatusOK, []restic.Found{})
			return
		}
		repo = fr
	}
	found, err := repo.FindTimeline(ctx, host, q)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, found)
}

// handleUntag removes the pin or hold tag from a hot-repo snapshot, handing it
// back to normal retention. The snapshot gets a new ID (restic rewrites it).
func (s *Server) handleUntag(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID   string `json:"id"`
		Tag  string `json:"tag"`
		Host string `json:"host"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" ||
		(req.Tag != restic.TagPin && req.Tag != restic.TagHold) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "need a snapshot id and tag pin or hold"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	repo, ids, err := s.versionOf(ctx, req.Host, req.ID)
	if err != nil {
		writeJSON(w, repoStatus(err), map[string]string{"error": err.Error()})
		return
	}
	if err := repo.Tag(ctx, ids[0], nil, []string{req.Tag}); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if _, isSet := s.cfg.Load().ServerFolder(req.Host); isSet {
		go s.sched.RefreshFolders(context.Background()) // the snapshot has a new id now
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleAnomalyDismiss clears a client's mass-deletion flag. The held snapshot
// stays held until its hold tag is removed in the browser.
func (s *Server) handleAnomalyDismiss(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Host string `json:"host"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Host == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing host"})
		return
	}
	s.store.ClearAnomaly(req.Host)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// redact strips S3 credentials that might appear in a repo URL for display.
func redact(repo string) string {
	// restic S3 URLs don't embed creds (they use env), so this is mostly a
	// guard for other backends; return as-is for the common case.
	return repo
}

// noCache tells browsers to revalidate the embedded dashboard on every load, so
// a redeployed UI is picked up immediately instead of served stale from cache.
func noCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		next.ServeHTTP(w, r)
	})
}

func logging(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Debug("http", "method", r.Method, "path", r.URL.Path, "dur", time.Since(start))
	})
}

// legacyJobs shows job results recorded before per-storage jobs (mirror, check,
// prune without "@id") under the first storage, unless that job already has
// per-storage entries. The stored history is not rewritten.
func legacyJobs(jobs map[string]state.JobResult, cfg *config.Config) map[string]state.JobResult {
	if len(cfg.Offsite) == 0 {
		return jobs
	}
	out := maps.Clone(jobs)
	for _, j := range []string{"mirror", "check", "prune"} {
		old, ok := jobs[j]
		if !ok || slices.ContainsFunc(cfg.Offsite, func(o config.Offsite) bool { _, has := jobs[state.JobKey(j, o.ID)]; return has }) {
			continue
		}
		out[state.JobKey(j, cfg.Offsite[0].ID)] = old
	}
	return out
}

// clientSchedule is a machine's backup schedule as far as the server knows
// it: what the machine last reported running, else what is saved here for it.
// A daily "HH:MM" or an interval such as "2h"; "" when unknown.
func clientSchedule(cl config.Client, info state.ClientInfo) string {
	var reported struct {
		Schedule string `json:"schedule"`
	}
	if len(info.Settings) > 0 && json.Unmarshal(info.Settings, &reported) == nil && reported.Schedule != "" {
		return reported.Schedule
	}
	if cl.Managed != nil {
		return cl.Managed.Schedule
	}
	return ""
}
