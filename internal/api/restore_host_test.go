package api

import (
	"fmt"
	"testing"
)

// A restore names the machine it restores: an id of another machine's backup
// is refused before anything runs, a backup of the named machine is restored
// (also by a prefix), and without a host the id must still name exactly one
// backup.
func TestRestoreRespectsTheHost(t *testing.T) {
	f := machineServer(t)
	target := t.TempDir()
	wantStatus(t, "foreign", post(t, f.srv.handleRestore, "/api/restore", `{"id":"`+f.laptopID+`","host":"desk","target":"`+target+`"}`), 400, `this backup does not belong to desk`)
	wantStatus(t, "foreign prefix", post(t, f.srv.handleRestore, "/api/restore", `{"id":"`+f.laptopID[:12]+`","host":"desk","target":"`+target+`"}`), 400, `this backup does not belong to desk`)
	wantStatus(t, "unknown", post(t, f.srv.handleRestore, "/api/restore", `{"id":"deadbeef","target":"`+target+`"}`), 400, `deadbeef`)
	wantStatus(t, "latest", post(t, f.srv.handleRestore, "/api/restore", `{"id":"latest","host":"desk","target":"`+target+`"}`), 400, `this backup does not belong to desk`)
	if f.srv.sched.Running() != "" || hasFile(target, "a.txt") {
		t.Fatal("a refused restore ran")
	}
	f.srv.restoreMu.Lock()
	kept := f.srv.restoreCancel != nil
	f.srv.restoreMu.Unlock()
	if kept {
		t.Fatal("a refused restore kept the restore slot")
	}

	for name, body := range map[string]string{
		"own prefix": `{"id":"` + f.laptopID[:12] + `","host":"laptop","target":"%s"}`,
		"no host":    `{"id":"` + f.deskNew + `","target":"%s"}`,
	} {
		dir := t.TempDir()
		wantStatus(t, name, post(t, f.srv.handleRestore, "/api/restore", fmt.Sprintf(body, dir)), 202, `"started"`)
		f.waitIdle(t)
		if !hasFile(dir, "c.txt") {
			t.Fatalf("%s: c.txt not restored", name)
		}
	}
}
