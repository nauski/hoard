package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/scheduler"
)

// cleanFolders normalises posted folder sets: trimmed names and schedules,
// cleaned paths without duplicates, no empty excludes.
func cleanFolders(in []config.ServerFolders) []config.ServerFolders {
	out := make([]config.ServerFolders, 0, len(in))
	for _, f := range in {
		c := config.ServerFolders{Name: strings.TrimSpace(f.Name), Schedule: strings.TrimSpace(f.Schedule),
			Storages: append([]string{}, f.Storages...)}
		for _, p := range f.Paths {
			if p = strings.TrimSpace(p); p == "" {
				continue
			}
			if p = filepath.Clean(p); !slices.Contains(c.Paths, p) {
				c.Paths = append(c.Paths, p)
			}
		}
		for _, e := range f.Excludes {
			if e = strings.TrimSpace(e); e != "" {
				c.Excludes = append(c.Excludes, e)
			}
		}
		out = append(out, c)
	}
	return out
}

// hotHosts lists the hosts present in a hot repository (rows that are not a
// folder set's): a folder set may not take one of their names.
func (s *Server) hotHosts() []string {
	var hosts []string
	for h, c := range s.store.Snapshot().Clients {
		if c.Storage == "" {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// refuseFolderSet answers 400 and reports true when host is a folder set of
// this server: such a host is not a client and has no agent.
func (s *Server) refuseFolderSet(w http.ResponseWriter, host string) bool {
	if _, ok := s.cfg.Load().ServerFolder(host); !ok {
		return false
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{
		"error": host + " is a folder set of this server, not a client; change it under Settings, This server's folders"})
	return true
}

// handleServerBrowse lists the sub-directories of ?dir= (default: the source
// root) for the folder picker. Directories only: no file names, no sizes.
// Everything outside the source root is refused after resolving symlinks.
func (s *Server) handleServerBrowse(w http.ResponseWriter, r *http.Request) {
	root := s.cfg.Load().SourceRoot
	dir := r.URL.Query().Get("dir")
	if dir == "" {
		dir = root
	}
	resolved, err := config.ResolveInRoot(root, dir)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot read this folder"})
		return
	}
	type sub struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	dir = filepath.Clean(dir)
	dirs := []sub{}
	for _, e := range entries {
		// Real directories only. A link is never offered, wherever it leads:
		// restic would store the link alone, so the set would back up nothing.
		if !e.IsDir() {
			continue
		}
		dirs = append(dirs, sub{e.Name(), filepath.Join(dir, e.Name())})
	}
	writeJSON(w, http.StatusOK, map[string]any{"dir": dir, "dirs": dirs})
}

// handleServerBackupNow starts folder set ?name= now. Same answers as the
// mirror action: 202 when started, 409 while another job runs.
func (s *Server) handleServerBackupNow(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	set, ok := s.cfg.Load().ServerFolder(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown folder set"})
		return
	}
	if len(set.Storages) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "this folder set has no offsite storage ticked"})
		return
	}
	if run := s.sched.Running(); run != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a job is already running: " + run})
		return
	}
	go s.sched.ServerBackup(context.Background(), name)
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "started", "job": "server-backup:" + name})
}

// repoFor picks the repository a browse request reads from and returns the
// snapshot ids to use there. For a folder set (host names one) that is its
// offsite repository, and every id must be a version of that set (the same
// offsite repository also holds the mirrored snapshots of clients); the full
// ids come back. Otherwise the hot repository that holds ids[0] (clients, as
// before) and the ids unchanged.
func (s *Server) repoFor(ctx context.Context, host string, ids ...string) (*restic.Client, []string, error) {
	if _, isSet := s.cfg.Load().ServerFolder(host); !isSet {
		repo, err := s.hot().ForSnapshot(ctx, ids[0])
		return repo, ids, err
	}
	repo, _, ok := s.sched.FolderRepo(host)
	if !ok {
		return nil, nil, errors.New("this folder set has no offsite storage")
	}
	full := make([]string, len(ids))
	for i, id := range ids {
		var err error
		if full[i], err = scheduler.FolderSnapshot(ctx, repo, host, id); err != nil {
			return nil, nil, err
		}
	}
	return repo, full, nil
}

// versionOf is repoFor for a request that changes a backup: host is
// required, and for a machine too the id must name exactly one of its hot
// snapshots; the full id comes back.
func (s *Server) versionOf(ctx context.Context, host, id string) (*restic.Client, []string, error) {
	if _, isSet := s.cfg.Load().ServerFolder(host); isSet {
		return s.repoFor(ctx, host, id)
	}
	repo, full, err := s.sched.MachineSnapshot(ctx, host, id)
	return repo, []string{full}, err
}

// repoStatus is the HTTP status for a repoFor error: 400 when the request
// named a snapshot that is not a version of the folder set, else 502.
func repoStatus(err error) int {
	if errors.Is(err, scheduler.ErrNotVersion) {
		return http.StatusBadRequest
	}
	return http.StatusBadGateway
}

// handleSkip takes a waiting job ({"job":"server-backup:<name>"}, or "mirror",
// "check" or "verify") off the waiting list, so it does not run this time.
func (s *Server) handleSkip(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Job string `json:"job"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Job == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing job"})
		return
	}
	if !s.sched.Skip(req.Job) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "this job is not waiting"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleServerCheck tells the folder picker whether ?path= can be a folder of
// a folder set, with the same errors as saving: an existing directory inside
// the source root that is not itself a symbolic link.
func (s *Server) handleServerCheck(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimSpace(r.URL.Query().Get("path"))
	if p == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing path"})
		return
	}
	clean := filepath.Clean(p)
	if err := config.CheckFolder(s.cfg.Load().SourceRoot, clean); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": clean})
}
