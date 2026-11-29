package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nauski/hoard/internal/restic"
)

// handleUnlock removes stale locks from the repository of host ({"host"}).
// restic unlock leaves a lock held by a live process alone. A machine's
// repository is its one on this server; a folder set has no copy here, so
// each of its storages is unlocked and its rows are refreshed, which retries
// a hold that failed.
func (s *Server) handleUnlock(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Host string `json:"host"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Host == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing host"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	cfg := s.cfg.Load()
	var repos []*restic.Client
	var where []string
	set, isSet := cfg.ServerFolder(req.Host)
	switch {
	case isSet:
		for _, id := range set.Storages {
			if o, ok := cfg.OffsiteByID(id); ok {
				repos, where = append(repos, s.offsiteClient(o)), append(where, o.Label)
			}
		}
		if len(repos) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "this folder set has no offsite storage"})
			return
		}
	default:
		_, enrolled := cfg.Clients[req.Host]
		_, known := s.store.Snapshot().Clients[req.Host]
		if !enrolled && !known {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no machine or folder set is called " + req.Host})
			return
		}
		repos, where = []*restic.Client{s.hot().ForHost(ctx, req.Host)}, []string{"this server"}
	}
	for i, repo := range repos {
		if err := repo.Unlock(ctx); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": where[i] + ": " + err.Error()})
			return
		}
	}
	if isSet {
		s.sched.RefreshFolders(ctx)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unlocked": where})
}
