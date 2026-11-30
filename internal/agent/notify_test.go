package agent

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nauski/hoard/internal/restic"
)

func bptr(b bool) *bool { return &b }

func TestNotifyEnabled(t *testing.T) {
	cases := []struct {
		v    *bool
		want bool
	}{{nil, true}, {bptr(true), true}, {bptr(false), false}}
	for _, c := range cases {
		if got := (Config{NotifyDesktop: c.v}).NotifyEnabled(); got != c.want {
			t.Errorf("NotifyEnabled(%v)=%v want %v", c.v, got, c.want)
		}
	}
}

func TestNotifyDesktopRoundTrip(t *testing.T) {
	raw, _ := json.Marshal(Config{NotifyDesktop: bptr(false)})
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if c.NotifyDesktop == nil || *c.NotifyDesktop != false {
		t.Fatalf("round-trip: %v", c.NotifyDesktop)
	}
	// absent key -> nil -> enabled
	var c2 Config
	json.Unmarshal([]byte(`{"repository":"x"}`), &c2)
	if !c2.NotifyEnabled() {
		t.Fatal("absent notify_desktop must default to enabled")
	}
}

func TestNotifyArgs(t *testing.T) {
	nine := []string{"/h/Documents", "/h/projects", "/h/vault", "/h/notes", "/h/a", "/h/b", "/h/c", "/h/d", "/h/e"}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sum := &restic.BackupResult{TotalFiles: 12345, TotalBytes: 1 << 20, FilesNew: 2, FilesChanged: 3, DataAddedPacked: 2048}
	ok := RunResult{Kind: "backup", OK: true, Message: "snapshot ab", Summary: sum, StartedAt: t0, EndedAt: t0.Add(15 * time.Second)}
	cases := []struct {
		name   string
		rr     RunResult
		paths  []string
		wantOK bool
		title  string
		urg    string
		body   string
	}{
		{"success", ok, nine, true, "hoard: Backed up box", "normal",
			"Documents, projects, vault, notes and 5 more\n12,345 files, 1.0 MiB. 2 new, 3 changed, 2.0 KiB new data stored.\nTook 15 s."},
		{"warnings", func() RunResult { r := ok; r.Warnings = []string{"x"}; r.EndedAt = t0.Add(4 * time.Minute); return r }(),
			[]string{"/a/docs", "/b/docs"}, true, "hoard: Backed up box", "normal",
			"/a/docs, /b/docs\n12,345 files, 1.0 MiB. 2 new, 3 changed, 2.0 KiB new data stored.\nTook 4 min.\n1 files could not be read."},
		{"no-summary", RunResult{Kind: "backup", OK: true, Message: "done"}, []string{"/h/x"}, true, "hoard: Backed up box", "normal", "x\ndone"},
		{"failure", RunResult{Kind: "backup", Message: "repo unreachable"}, nil, true, "hoard: Backup failed", "critical",
			"repo unreachable\nRun \"hoard\" or open the agent's page to see the log."},
		{"cancelled", RunResult{Kind: "backup", Message: "cancelled"}, nil, false, "", "", ""},
		{"restore", RunResult{Kind: "restore", OK: true, Message: "restored"}, nil, false, "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args, ok := notifyArgs(c.rr, "box", c.paths)
			if ok != c.wantOK {
				t.Fatalf("ok=%v want %v", ok, c.wantOK)
			}
			if !ok {
				return
			}
			if !contains(args, c.title) || !contains(args, c.urg) || !contains(args, c.body) {
				t.Errorf("args %q want title %q urgency %q body %q", args, c.title, c.urg, c.body)
			}
		})
	}
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

func TestSendNotifyInvokesBinary(t *testing.T) {
	dir := t.TempDir()
	out := dir + "/args.txt"
	script := dir + "/notify.sh"
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \""+out+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &Agent{log: slog.New(slog.NewTextHandler(io.Discard, nil)), notifyBin: script}
	a.sendNotify(script, []string{"-u", "critical", "hoard: Backup failed", "boom"})
	// sendNotify runs synchronously here; storeRun calls it in a goroutine.
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("script not invoked: %v", err)
	}
	if !strings.Contains(string(data), "Backup failed") || !strings.Contains(string(data), "boom") {
		t.Fatalf("unexpected args: %q", data)
	}
}
