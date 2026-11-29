package api

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func hasFile(dir, name string) bool {
	found := false
	filepath.Walk(dir, func(p string, info os.FileInfo, _ error) error {
		if info != nil && info.Name() == name {
			found = true
		}
		return nil
	})
	return found
}

// A restore asked for while a job holds the lock answers 409 and writes
// nothing; once the job ends the next restore is admitted and lands its files.
func TestRestoreWhileBusyIsRefused(t *testing.T) {
	gate := slowPrune(t)
	f := machineServer(t)
	wantStatus(t, "job", post(t, f.srv.handleDeleteVersion, "/api/delete-version", `{"host":"laptop","id":"`+f.laptopID+`"}`), 202, `"started"`)
	target := t.TempDir()
	body := `{"id":"` + f.deskNew + `","target":"` + target + `"}`
	wantStatus(t, "busy", post(t, f.srv.handleRestore, "/api/restore", body), 409, `{"error":"a job is already running: delete-version"}`)
	time.Sleep(500 * time.Millisecond)
	if hasFile(target, "a.txt") {
		t.Fatal("a refused restore wrote into the target")
	}
	f.srv.restoreMu.Lock()
	kept := f.srv.restoreCancel != nil
	f.srv.restoreMu.Unlock()
	if kept {
		t.Fatal("a refused restore kept the restore slot")
	}
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}
	f.waitIdle(t)
	wantStatus(t, "after", post(t, f.srv.handleRestore, "/api/restore", body), 202, `"started"`)
	if f.srv.sched.Running() != "restore" {
		t.Fatalf("202 answered but running = %q", f.srv.sched.Running())
	}
	f.waitIdle(t)
	if !hasFile(target, "a.txt") {
		t.Fatal("the admitted restore did not write a.txt")
	}
	if r := f.srv.store.Snapshot().LastByJob["restore"]; !r.OK {
		t.Fatalf("job = %+v", r)
	}
}

// An admitted restore that fails (unknown backup) frees the lock and the
// restore slot, and records the failure.
func TestAdmittedRestoreThatFailsReleasesAndRecords(t *testing.T) {
	srv, target := newRestoreServer(t)
	wantStatus(t, "start", post(t, srv.handleRestore, "/api/restore", `{"id":"deadbeef","target":"`+target+`"}`), 202, `"started"`)
	deadline := time.Now().Add(20 * time.Second)
	for {
		srv.restoreMu.Lock()
		slot := srv.restoreCancel != nil
		srv.restoreMu.Unlock()
		if srv.sched.Running() == "" && !slot && srv.store.Snapshot().LastByJob["restore"].Message != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not released/recorded: running %q slot %v", srv.sched.Running(), slot)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if r := srv.store.Snapshot().LastByJob["restore"]; r.OK {
		t.Fatalf("recorded %+v", r)
	}
	wantStatus(t, "again", post(t, srv.handleRestore, "/api/restore", `{"id":"latest","target":"`+target+`"}`), 202, `"started"`)
}
