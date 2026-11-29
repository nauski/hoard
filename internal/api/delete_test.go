package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nauski/hoard/internal/restic"
)

// machineFixture is browseServer plus, in the hot repository, a second
// snapshot of "desk" and one of "laptop", both after c.txt was added: the
// server, the hot and offsite repositories, the backed-up directory and the
// full snapshot ids of each host, oldest first.
type machineFixture struct {
	srv                *Server
	hot, box           *restic.Client
	dir                string
	desk, laptop, nas  []string
	deskOld, deskNew   string
	laptopID, nasNewID string
}

func machineServer(t *testing.T) machineFixture {
	t.Helper()
	srv, box, dir, _ := browseServer(t)
	ctx := context.Background()
	hotC := restic.New("restic", srv.cfg.Load().Hot)
	if err := os.WriteFile(filepath.Join(dir, "c.txt"), []byte("gamma"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"desk", "laptop"} {
		if _, _, err := hotC.Backup(ctx, []string{dir}, nil, h, nil, restic.BackupHooks{}); err != nil {
			t.Fatal(err)
		}
	}
	f := machineFixture{srv: srv, hot: hotC, box: box, dir: dir}
	f.desk, f.laptop, f.nas = idsOf(t, hotC, "desk"), idsOf(t, hotC, "laptop"), idsOf(t, box, "nas")
	f.deskOld, f.deskNew, f.laptopID, f.nasNewID = f.desk[0], f.desk[1], f.laptop[0], f.nas[1]
	return f
}

// idsOf lists host's full snapshot ids in repo, oldest first.
func idsOf(t *testing.T, repo *restic.Client, host string) []string {
	t.Helper()
	snaps, err := repo.Snapshots(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, sn := range snaps {
		if sn.Hostname == host {
			ids = append(ids, sn.ID)
		}
	}
	return ids
}

// everything is every snapshot id of both repositories with the tags it
// has: a rewrite, a forget and an untag all change it.
func (f machineFixture) everything(t *testing.T) []string {
	t.Helper()
	var all []string
	for _, repo := range []*restic.Client{f.hot, f.box} {
		snaps, err := repo.Snapshots(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, sn := range snaps {
			all = append(all, sn.Hostname+" "+sn.ID+" "+strings.Join(sn.Tags, ","))
		}
	}
	slices.Sort(all)
	return all
}

func (f machineFixture) waitIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for f.srv.sched.Running() != "" {
		if time.Now().After(deadline) {
			t.Fatalf("still running %s", f.srv.sched.Running())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// files lists the names of the files in snapshot id of repo.
func files(t *testing.T, repo *restic.Client, id string) []string {
	t.Helper()
	fs, err := repo.ListFiles(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range fs {
		names = append(names, e.Name)
	}
	slices.Sort(names)
	return names
}

func wantStatus(t *testing.T, name string, w *httptest.ResponseRecorder, code int, text string) {
	t.Helper()
	if w.Code != code || !strings.Contains(w.Body.String(), text) {
		t.Errorf("%s: %d %s, want %d with %q", name, w.Code, strings.TrimSpace(w.Body.String()), code, text)
	}
}

func TestPurgeMustSayWhichVersions(t *testing.T) {
	f := machineServer(t)
	before := f.everything(t)
	a := filepath.Join(f.dir, "a.txt")
	for name, body := range map[string]string{
		"neither":          `{"host":"desk","path":"` + a + `"}`,
		"empty version":    `{"host":"desk","path":"` + a + `","version":""}`,
		"all false":        `{"host":"desk","path":"` + a + `","all":false}`,
		"both":             `{"host":"desk","path":"` + a + `","all":true,"version":"` + f.deskNew + `"}`,
		"both, folder set": `{"host":"nas","path":"` + a + `","all":true,"version":"` + f.nasNewID + `"}`,
	} {
		wantStatus(t, name, post(t, f.srv.handlePurge, "/api/purge", body), 400, `"all\": true`)
	}
	for name, body := range map[string]string{
		"missing host":    `{"path":"` + a + `","all":true}`,
		"missing host v":  `{"path":"` + a + `","version":"` + f.deskNew + `"}`,
		"relative path":   `{"host":"desk","path":"a.txt","all":true}`,
		"root":            `{"host":"desk","path":"/","all":true}`,
		"empty path":      `{"host":"desk","path":"","all":true}`,
		"newline in path": `{"host":"desk","path":"/a\nb","version":"` + f.deskNew + `"}`,
		"NUL in path":     `{"host":"desk","path":"/a\u0000b","version":"` + f.deskNew + `"}`,
		"not JSON":        `{"host":`,
	} {
		if w := post(t, f.srv.handlePurge, "/api/purge", body); w.Code != 400 {
			t.Errorf("%s: %d %s, want 400", name, w.Code, w.Body)
		}
	}
	if f.srv.sched.Running() != "" {
		t.Fatal("a refused request took the job lock")
	}
	if after := f.everything(t); !slices.Equal(before, after) {
		t.Fatalf("a refused purge changed the repositories:\n%v\n%v", before, after)
	}
}

func TestPurgeOneVersionOfAMachine(t *testing.T) {
	f := machineServer(t)
	w := post(t, f.srv.handlePurge, "/api/purge", `{"host":"desk","path":"`+filepath.Join(f.dir, "c.txt")+`","version":"`+f.deskNew[:8]+`"}`)
	wantStatus(t, "purge", w, 202, `"started"`)
	f.waitIdle(t)
	desk := idsOf(t, f.hot, "desk")
	if len(desk) != 2 || desk[0] != f.deskOld || desk[1] == f.deskNew {
		t.Fatalf("desk = %v, want the old one untouched and the new one rewritten", desk)
	}
	if got := files(t, f.hot, desk[1]); !slices.Equal(got, []string{"a.txt", "b.txt"}) {
		t.Fatalf("rewritten version holds %v", got)
	}
	if got := idsOf(t, f.hot, "laptop"); !slices.Equal(got, f.laptop) {
		t.Fatalf("laptop changed: %v", got)
	}
	if r := f.srv.store.Snapshot().LastByJob["purge"]; !r.OK {
		t.Fatalf("job = %+v", r)
	}
}

func TestPurgeAllVersionsOfAMachine(t *testing.T) {
	f := machineServer(t)
	w := post(t, f.srv.handlePurge, "/api/purge", `{"host":"desk","path":"`+filepath.Join(f.dir, "a.txt")+`","all":true}`)
	wantStatus(t, "purge", w, 202, `"started"`)
	f.waitIdle(t)
	for _, id := range idsOf(t, f.hot, "desk") {
		if got := files(t, f.hot, id); slices.Contains(got, "a.txt") {
			t.Fatalf("desk %s still holds a.txt: %v", id[:8], got)
		}
	}
	if got := idsOf(t, f.hot, "laptop"); !slices.Equal(got, f.laptop) {
		t.Fatalf("laptop changed: %v", got)
	}
	if got := idsOf(t, f.box, "nas"); !slices.Equal(got, f.nas) {
		t.Fatalf("nas changed: %v", got)
	}
}

// Every id that is not a backup of the named host is refused before anything
// runs: machine to machine, machine to folder set, folder set to machine.
func TestDeletesRefuseAnotherHostsVersion(t *testing.T) {
	f := machineServer(t)
	ctx := context.Background()
	for _, id := range []string{f.laptopID, f.deskNew} {
		if err := f.hot.Tag(ctx, id, []string{restic.TagHold}, nil); err != nil {
			t.Fatal(err)
		}
	}
	f.laptopID, f.deskNew = idsOf(t, f.hot, "laptop")[0], idsOf(t, f.hot, "desk")[1]
	before := f.everything(t)
	a := filepath.Join(f.dir, "a.txt")
	for _, c := range []struct{ name, host, id, text string }{
		{"machine to machine", "desk", f.laptopID, "this backup does not belong to desk"},
		{"machine to machine, short id", "desk", f.laptopID[:8], "this backup does not belong to desk"},
		{"machine to folder set", "desk", f.nasNewID, "this backup does not belong to desk"},
		{"folder set to machine", "nas", f.deskNew, "this backup does not belong to nas"},
		{"unknown host", "nobody", f.deskNew, "this backup does not belong to nobody"},
		{"missing host", "", f.deskNew, "missing host"},
		{"missing id", "desk", "", ""},
	} {
		wantStatus(t, c.name+": delete-version", post(t, f.srv.handleDeleteVersion, "/api/delete-version",
			`{"host":"`+c.host+`","id":"`+c.id+`"}`), 400, c.text)
		wantStatus(t, c.name+": purge", post(t, f.srv.handlePurge, "/api/purge",
			`{"host":"`+c.host+`","version":"`+c.id+`","path":"`+a+`"}`), 400, c.text)
		wantStatus(t, c.name+": untag", post(t, f.srv.handleUntag, "/api/untag",
			`{"host":"`+c.host+`","id":"`+c.id+`","tag":"hold"}`), 400, c.text)
	}
	f.waitIdle(t)
	if after := f.everything(t); !slices.Equal(before, after) {
		t.Fatalf("a refused request changed the repositories:\n%v\n%v", before, after)
	}
}

func TestDeleteVersionOfAMachineByItsHost(t *testing.T) {
	f := machineServer(t)
	w := post(t, f.srv.handleDeleteVersion, "/api/delete-version", `{"host":"desk","id":"`+f.deskOld[:8]+`"}`)
	wantStatus(t, "delete", w, 202, `"started"`)
	f.waitIdle(t)
	if got := idsOf(t, f.hot, "desk"); !slices.Equal(got, []string{f.deskNew}) {
		t.Fatalf("desk = %v, want only %s", got, f.deskNew[:8])
	}
	if got := idsOf(t, f.hot, "laptop"); !slices.Equal(got, f.laptop) {
		t.Fatalf("laptop changed: %v", got)
	}
}

// An id prefix shared by two snapshots is refused. Snapshot ids are random,
// so the test backs up until two of them share their first character.
func TestDeletesRefuseAnAmbiguousPrefix(t *testing.T) {
	f := machineServer(t)
	ctx := context.Background()
	var prefix string
	for prefix == "" {
		seen := map[byte]bool{}
		for _, id := range idsOf(t, f.hot, "desk") {
			if seen[id[0]] {
				prefix = id[:1]
			}
			seen[id[0]] = true
		}
		if prefix == "" {
			if _, _, err := f.hot.Backup(ctx, []string{f.dir}, nil, "desk", []string{"x"}, restic.BackupHooks{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	before := f.everything(t)
	wantStatus(t, "delete-version", post(t, f.srv.handleDeleteVersion, "/api/delete-version", `{"host":"desk","id":"`+prefix+`"}`), 400, "use a longer id")
	wantStatus(t, "purge", post(t, f.srv.handlePurge, "/api/purge", `{"host":"desk","version":"`+prefix+`","path":"`+filepath.Join(f.dir, "a.txt")+`"}`), 400, "use a longer id")
	wantStatus(t, "untag", post(t, f.srv.handleUntag, "/api/untag", `{"host":"desk","id":"`+prefix+`","tag":"hold"}`), 400, "use a longer id")
	f.waitIdle(t)
	if after := f.everything(t); !slices.Equal(before, after) {
		t.Fatalf("an ambiguous id changed the repositories:\n%v\n%v", before, after)
	}
}

// slowPrune puts a restic in front of PATH that waits in prune while gate
// exists, so a job can be held running.
func slowPrune(t *testing.T) (gate string) {
	t.Helper()
	real, err := exec.LookPath("restic")
	if err != nil {
		t.Skip("restic not on PATH")
	}
	dir := t.TempDir()
	gate = filepath.Join(dir, "gate")
	script := "#!/bin/sh\ncase \" $* \" in *\" prune \"*) while [ -e " + gate + " ]; do sleep 0.1; done ;; esac\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "restic"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return gate
}

// While a job runs, purge and delete-version answer 409 naming it and do
// nothing at all; once it ends the next request is admitted.
func TestDeletesWhileBusyAreRefused(t *testing.T) {
	gate := slowPrune(t)
	f := machineServer(t)
	w := post(t, f.srv.handleDeleteVersion, "/api/delete-version", `{"host":"laptop","id":"`+f.laptopID+`"}`)
	wantStatus(t, "first", w, 202, `"started"`)
	if f.srv.sched.Running() != "delete-version" {
		t.Fatalf("202 answered but running = %q", f.srv.sched.Running())
	}
	a := filepath.Join(f.dir, "a.txt")
	for name, call := range map[string]struct {
		h    http.HandlerFunc
		body string
	}{
		"delete-version":       {f.srv.handleDeleteVersion, `{"host":"desk","id":"` + f.deskOld + `"}`},
		"purge one version":    {f.srv.handlePurge, `{"host":"desk","version":"` + f.deskOld + `","path":"` + a + `"}`},
		"purge all versions":   {f.srv.handlePurge, `{"host":"desk","all":true,"path":"` + a + `"}`},
		"folder set delete":    {f.srv.handleDeleteVersion, `{"host":"nas","id":"` + f.nasNewID + `"}`},
		"folder set purge":     {f.srv.handlePurge, `{"host":"nas","version":"` + f.nasNewID + `","path":"` + a + `"}`},
		"folder set purge all": {f.srv.handlePurge, `{"host":"nas","all":true,"path":"` + a + `"}`},
	} {
		wantStatus(t, name, post(t, call.h, "/api/purge", call.body), 409, "a job is already running: delete-version")
	}
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}
	f.waitIdle(t)
	if got := idsOf(t, f.hot, "laptop"); len(got) != 0 {
		t.Fatalf("the admitted delete did not run: laptop = %v", got)
	}
	if got := idsOf(t, f.hot, "desk"); !slices.Equal(got, f.desk) {
		t.Fatalf("a refused request changed desk: %v, was %v", got, f.desk)
	}
	if got := idsOf(t, f.box, "nas"); !slices.Equal(got, f.nas) {
		t.Fatalf("a refused request changed nas: %v, was %v", got, f.nas)
	}
	for _, sn := range f.desk {
		if !slices.Contains(files(t, f.hot, sn), "a.txt") {
			t.Fatalf("a refused purge removed a.txt from %s", sn[:8])
		}
	}
	if r := f.srv.store.Snapshot().LastByJob["delete-version"]; !r.OK {
		t.Fatalf("job = %+v", r)
	}
	wantStatus(t, "after", post(t, f.srv.handleDeleteVersion, "/api/delete-version", `{"host":"desk","id":"`+f.deskOld+`"}`), 202, `"started"`)
	f.waitIdle(t)
	if got := idsOf(t, f.hot, "desk"); !slices.Equal(got, []string{f.deskNew}) {
		t.Fatalf("desk = %v after the next delete", got)
	}
}

func TestRestoreRefusesABadTarget(t *testing.T) {
	srv, _ := newRestoreServer(t)
	for name, target := range map[string]string{
		"missing":   ``,
		"root":      `/`,
		"relative":  `restore/here`,
		"dot dot":   `/data/../etc`,
		"double /":  `/data//x`,
		"dot":       `/data/.`,
		"newline":   `/data/x\ny`,
		"NUL":       `/data/x\u0000y`,
		"only dots": `/..`,
	} {
		w := post(t, srv.handleRestore, "/api/restore", `{"id":"latest","target":"`+target+`"}`)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "target") {
			t.Errorf("%s (%q): %d %s, want 400 about the target", name, target, w.Code, w.Body)
		}
	}
	if srv.sched.Running() != "" {
		t.Fatal("a refused restore took the job lock")
	}
}
