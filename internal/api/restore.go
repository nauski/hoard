package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
)

const serverRestoreHost = "server-restore"

// handleRestore restores from the hot repo to a NAS path, async, with progress
// streamed to the "Running backups" panel via the liveStore.
func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID        string `json:"id"`
		Host      string `json:"host"`
		Path      string `json:"path"`
		Target    string `json:"target"`
		Overwrite string `json:"overwrite"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing snapshot id"})
		return
	}
	// Folder-set snapshots live offsite only; from the dashboard they can be
	// browsed and single files downloaded, not restored.
	if s.refuseFolderSet(w, req.Host) {
		return
	}
	msg := badTarget(req.Target)
	if msg == "" {
		msg = ownTarget(s.cfg.Load(), req.Target)
	}
	if msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	if req.Path != "" {
		if _, err := restic.ExcludeLiteral(req.Path); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the path to restore must be an absolute, plain path (without ., .. or //)"})
			return
		}
	}
	if req.Overwrite == "" {
		req.Overwrite = "always"
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.restoreMu.Lock()
	if s.restoreCancel != nil {
		s.restoreMu.Unlock()
		cancel()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a restore is already running"})
		return
	}
	s.restoreGen++
	gen := s.restoreGen
	s.restoreCancel = cancel
	s.restoreMu.Unlock()

	started := time.Now()
	var activity []string
	push := func(running bool, p *restic.RestoreProgress) {
		live := map[string]any{"running": running, "kind": "restore", "started_at": started}
		if p != nil {
			live["progress"] = map[string]any{
				"percent_done": p.PercentDone, "files_done": p.FilesRestored, "total_files": p.TotalFiles,
				"bytes_done": p.BytesRestored, "total_bytes": p.TotalBytes, "seconds_elapsed": p.SecondsElapsed,
			}
		}
		if len(activity) > 0 {
			live["activity"] = activity
		}
		raw, _ := json.Marshal(live)
		s.live.report(serverRestoreHost, raw, time.Now())
	}
	hooks := restic.RestoreHooks{
		OnProgress: func(p restic.RestoreProgress) { push(true, &p) },
		OnActivity: func(action, item string) {
			activity = append(activity, action+"  "+item)
			if len(activity) > 300 {
				activity = activity[len(activity)-300:]
			}
		},
	}
	free := func() {
		cancel()
		s.restoreMu.Lock()
		if s.restoreGen == gen {
			s.restoreCancel = nil
		}
		s.restoreMu.Unlock()
	}
	around := func(run func()) {
		defer func() {
			s.live.report(serverRestoreHost, mustJSON(map[string]any{"running": false, "kind": "restore"}), time.Now())
			free()
		}()
		push(true, nil)
		run()
	}
	if err := s.sched.StartRestore(ctx, req.Host, req.ID, req.Path, req.Target, req.Overwrite, hooks, around); err != nil {
		// Not admitted: nothing runs, so nothing else will release the slot.
		free()
		startFailed(w, err)
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]string{"status": "started", "target": req.Target})
}

// badTarget says what is wrong with a restore target, "" when nothing: it must
// be an absolute, clean folder path other than "/" (one trailing slash is
// fine). Whether it can be written to is found out by the restore itself.
func badTarget(t string) string {
	if len(t) > 1 {
		t = strings.TrimSuffix(t, "/")
	}
	switch {
	case t == "":
		return "missing target folder"
	case strings.ContainsAny(t, "\x00\n"):
		return "the target folder holds a NUL or a line break"
	case !path.IsAbs(t):
		return "the target folder must be an absolute path (starting with /)"
	case path.Clean(t) != t:
		return "the target folder must be a plain path, without ., .. or //"
	case t == "/":
		return "the target folder cannot be / (restoring there would overwrite the whole server)"
	}
	return ""
}

// ownTarget says why target (already checked by badTarget) must not be
// restored into, "" when it may: it is, or lies inside, the copy on this
// server (the hot repository and the folder of the per-machine ones), a
// storage whose address is a folder on this server, or the source root
// (unless it is /); or it is the folder of the state file itself (only that
// folder: in the container it is the one writable mount, so restores go into
// a folder below it). Paths are compared cleaned and again with the symlinks of their
// longest existing part resolved.
func ownTarget(c *config.Config, target string) string {
	type own struct{ dir, why string }
	var owns []own
	const overwrite = "; restoring there could overwrite them. Choose a new folder elsewhere."
	if d := localDir(c.Hot.Repository); d != "" {
		why := "the copy on this server, where this server keeps the backups of the machines" + overwrite
		owns = append(owns, own{d, why}, own{filepath.Join(filepath.Dir(d), "repos"), why})
	}
	for _, o := range c.Offsite {
		if d := localDir(o.Repository); d != "" {
			owns = append(owns, own{d, "the storage " + o.Label + ", where its backups are kept" + overwrite})
		}
	}
	// A source root of / (allowed on a bare-metal install) would refuse every
	// target; / itself is refused by badTarget.
	if c.SourceRoot != "" && filepath.Clean(c.SourceRoot) != "/" {
		owns = append(owns, own{c.SourceRoot, "the folders this server backs up; restoring there could overwrite the files being backed up. Choose a new folder elsewhere."})
	}
	t := []string{filepath.Clean(target), resolved(target)}
	for _, o := range owns {
		for _, d := range []string{filepath.Clean(o.dir), resolved(o.dir)} {
			for _, p := range t {
				if p == d || d == "/" || strings.HasPrefix(p, d+"/") {
					return "the target folder lies inside " + o.dir + ", " + o.why
				}
			}
		}
	}
	if c.StatePath != "" {
		d := filepath.Dir(c.StatePath)
		for _, p := range t {
			if p == filepath.Clean(d) || p == resolved(d) {
				return "the target folder is " + d + ", hoard's own data folder; restoring there could overwrite hoard's files. Choose a new folder inside or outside it."
			}
		}
	}
	return ""
}

// localDir is the folder of a restic repository address that is a path on
// this server ("/srv/r" or "local:/srv/r"), "" for any other address.
func localDir(repo string) string {
	repo = strings.TrimPrefix(repo, "local:")
	if !filepath.IsAbs(repo) {
		return ""
	}
	return repo
}

// resolved is p with the symlinks of its longest existing part resolved.
func resolved(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(p, rest)
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

func mustJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
