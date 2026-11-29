package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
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
		p := filepath.Join(dir, e.Name())
		if !e.IsDir() {
			// A link counts only when it leads to a directory inside the root.
			if e.Type()&os.ModeSymlink == 0 {
				continue
			}
			if _, err := config.ResolveInRoot(root, p); err != nil {
				continue
			}
		}
		dirs = append(dirs, sub{e.Name(), p})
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

// repoFor picks the repository a browse request reads from: the offsite
// repository of a folder set when host names one, else the hot repository
// that holds snapshot id (clients, as before).
func (s *Server) repoFor(ctx context.Context, host, id string) (*restic.Client, error) {
	if _, isSet := s.cfg.Load().ServerFolder(host); isSet {
		repo, _, ok := s.sched.FolderRepo(host)
		if !ok {
			return nil, errors.New("this folder set has no offsite storage")
		}
		return repo, nil
	}
	return s.hot().ForSnapshot(ctx, id)
}
