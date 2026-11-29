package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/scheduler"
	"github.com/nauski/hoard/internal/state"
)

// unlockServer returns a server whose restic is a stand-in that logs
// "<RESTIC_REPOSITORY> <args>" per call, lists one snapshot of host desk in
// the hot repository /h and fails unlock on $FAIL_REPO. Folder set nas is on
// storages a (r:a) and b (r:b).
func unlockServer(t *testing.T) (*Server, func() string) {
	t.Helper()
	dir := t.TempDir()
	logf := filepath.Join(dir, "log")
	script := `#!/bin/sh
echo "$RESTIC_REPOSITORY $*" >> ` + logf + `
case " $* " in
*" snapshots "*) if [ "$RESTIC_REPOSITORY" = /h ]; then echo '[{"id":"d1","short_id":"d1","hostname":"desk","time":"2026-01-01T00:00:00Z"}]'; else echo '[]'; fi ;;
*" unlock "*) [ "$RESTIC_REPOSITORY" = "$FAIL_REPO" ] && { echo boom >&2; exit 1; } ;;
esac
exit 0
`
	bin := filepath.Join(dir, "restic")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := twoOffsiteConfig()
	c.Hot = config.Repo{Repository: "/h", Password: "x"}
	c.ServerFolders = []config.ServerFolders{{Name: "nas", Paths: []string{"/x"}, Storages: []string{"a", "b"}}}
	cfg := config.NewStore(c, "")
	st, _ := state.Load("")
	st.SetClients(map[string]state.Client{"desk": {Hostname: "desk"}})
	srv := New(cfg, bin, scheduler.New(cfg, bin, st, testLogger()), st, testLogger(), nil)
	return srv, func() string { b, _ := os.ReadFile(logf); return string(b) }
}

// called reports whether the log has a call of cmd in repo.
func called(log, repo, cmd string) bool {
	for _, l := range strings.Split(log, "\n") {
		if strings.HasPrefix(l, repo+" ") && strings.Contains(l, " "+cmd) {
			return true
		}
	}
	return false
}

func TestUnlockAMachineUnlocksItsRepositoryOnThisServer(t *testing.T) {
	srv, log := unlockServer(t)
	w := post(t, srv.handleUnlock, "/api/clients/unlock", `{"host":"desk"}`)
	if w.Code != 200 || !called(log(), "/h", "unlock") || !strings.Contains(w.Body.String(), "this server") {
		t.Fatalf("%d %s\nlog:\n%s", w.Code, w.Body, log())
	}
}

func TestUnlockAFolderSetUnlocksEachOfItsStorages(t *testing.T) {
	srv, log := unlockServer(t)
	w := post(t, srv.handleUnlock, "/api/clients/unlock", `{"host":"nas"}`)
	if w.Code != 200 || !called(log(), "r:a", "unlock") || !called(log(), "r:b", "unlock") || called(log(), "/h", "unlock") {
		t.Fatalf("%d %s\nlog:\n%s", w.Code, w.Body, log())
	}
}

func TestUnlockNamesTheStorageThatFailed(t *testing.T) {
	srv, _ := unlockServer(t)
	t.Setenv("FAIL_REPO", "r:b")
	w := post(t, srv.handleUnlock, "/api/clients/unlock", `{"host":"nas"}`)
	if w.Code != 502 || !strings.Contains(w.Body.String(), "Beta") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestUnlockRefusesAnUnknownHost(t *testing.T) {
	srv, log := unlockServer(t)
	if w := post(t, srv.handleUnlock, "/api/clients/unlock", `{"host":"ghost"}`); w.Code != 404 {
		t.Fatalf("unknown host: %d %s", w.Code, w.Body)
	}
	if w := post(t, srv.handleUnlock, "/api/clients/unlock", `{}`); w.Code != 400 {
		t.Fatalf("no host: %d %s", w.Code, w.Body)
	}
	if called(log(), "/h", "unlock") {
		t.Fatal("unlocked although the host is unknown")
	}
}
