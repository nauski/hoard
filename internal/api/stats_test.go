package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/scheduler"
	"github.com/nauski/hoard/internal/state"
)

func TestStatsAnswersFromTheCacheWithoutRestic(t *testing.T) {
	dir := t.TempDir()
	logf := filepath.Join(dir, "log")
	bin := filepath.Join(dir, "restic")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$*\" >> "+logf+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := twoOffsiteConfig()
	c.Hot = config.Repo{Repository: "/h", Password: "x"}
	cfg := config.NewStore(c, "")
	st, _ := state.Load("")
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	st.UpdateSize("a", func(z *state.Size) { z.Stored, z.MeasuredAt = 42, at })
	st.UpdateSize("hot", func(z *state.Size) { z.Measuring = true })
	srv := New(cfg, bin, scheduler.New(cfg, bin, st, testLogger()), st, testLogger(), nil)

	w := getReq(srv.handleStats, "/api/stats")
	var got map[string]struct {
		TotalSize  uint64     `json:"total_size"`
		MeasuredAt *time.Time `json:"measured_at"`
		Measuring  bool       `json:"measuring"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if a := got["a"]; a.TotalSize != 42 || a.MeasuredAt == nil || !a.MeasuredAt.Equal(at) {
		t.Fatalf("a: %+v", a)
	}
	if h := got["hot"]; !h.Measuring || h.MeasuredAt != nil {
		t.Fatalf("hot: %+v", h)
	}
	if b, ok := got["b"]; !ok || b.MeasuredAt != nil || b.Measuring {
		t.Fatalf("b: %+v %v", b, ok)
	}
	if _, err := os.Stat(logf); !os.IsNotExist(err) {
		t.Fatal("restic was run")
	}
}
