package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"strings"
	"time"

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
	if msg := badTarget(req.Target); msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	if s.sched.Running() != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a job is already running: " + s.sched.Running()})
		return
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

	go func() {
		defer cancel()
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
		push(true, nil)
		if _, err := s.sched.Restore(ctx, req.ID, req.Path, req.Target, req.Overwrite, hooks); err != nil {
			s.log.Error("restore failed", "err", err)
		}
		s.live.report(serverRestoreHost, mustJSON(map[string]any{"running": false, "kind": "restore"}), time.Now())
		s.restoreMu.Lock()
		if s.restoreGen == gen {
			s.restoreCancel = nil
		}
		s.restoreMu.Unlock()
	}()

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

func mustJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
