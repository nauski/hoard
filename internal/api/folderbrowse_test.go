package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
)

// browseServer returns a server whose hot repository holds one snapshot of the
// client "desk", and whose offsite storage "a" (a local repository) holds two
// snapshots of the folder set "nas": the first with a.txt ("alpha"), the
// second with a.txt and b.txt. It also returns the offsite repository, the
// backed-up directory and the short ids of the two nas snapshots, oldest first.
func browseServer(t *testing.T) (*Server, *restic.Client, string, []string) {
	t.Helper()
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	ctx := context.Background()
	hotRepo := config.Repo{Repository: t.TempDir(), Password: "test"}
	boxRepo := config.Repo{Repository: t.TempDir(), Password: "test"}
	hotC, box := restic.New("restic", hotRepo), restic.New("restic", boxRepo)
	for _, c := range []*restic.Client{hotC, box} {
		if err := c.EnsureInit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "alpha")
	if _, _, err := hotC.Backup(ctx, []string{dir}, nil, "desk", nil, restic.BackupHooks{}); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, extra := range []string{"", "b.txt"} {
		if extra != "" {
			write(extra, "beta")
		}
		res, _, err := box.Backup(ctx, []string{dir}, nil, "nas", nil, restic.BackupHooks{})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.SnapshotID[:8])
	}
	srv, _, _ := offsiteServer(t, &config.Config{
		Hot: hotRepo, SourceRoot: "/",
		Offsite:       []config.Offsite{{ID: "a", Label: "Alpha", Repo: boxRepo}},
		ServerFolders: []config.ServerFolders{{Name: "nas", Paths: []string{dir}, Storages: []string{"a"}}},
	})
	return srv, box, dir, ids
}

func TestSnapshotsOfAFolderSetComeFromItsStorage(t *testing.T) {
	srv, _, _, ids := browseServer(t)
	var snaps []restic.Snapshot
	w := getReq(srv.handleSnapshots, "/api/snapshots?host=nas")
	if err := json.Unmarshal(w.Body.Bytes(), &snaps); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(snaps) != 2 || snaps[0].Hostname != "nas" || snaps[1].Hostname != "nas" {
		t.Fatalf("snapshots of nas = %+v, want its two versions %v", snaps, ids)
	}
	for _, q := range []string{"", "?host=desk"} { // clients: the hot snapshots, as before
		snaps = nil
		w = getReq(srv.handleSnapshots, "/api/snapshots"+q)
		if err := json.Unmarshal(w.Body.Bytes(), &snaps); err != nil || len(snaps) != 1 || snaps[0].Hostname != "desk" {
			t.Fatalf("%q: %s", q, w.Body)
		}
	}
}

func TestLsDownloadDiffFindOfAFolderSet(t *testing.T) {
	srv, _, dir, ids := browseServer(t)
	old, cur := ids[0], ids[1]

	w := getReq(srv.handleLs, "/api/ls?host=nas&id="+cur+"&path="+dir)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"b.txt"`) {
		t.Fatalf("ls: %d %s", w.Code, w.Body)
	}
	// Without the host the id is looked up in the hot repository and not found.
	if w := getReq(srv.handleLs, "/api/ls?id="+cur+"&path="+dir); w.Code != http.StatusBadGateway {
		t.Fatalf("ls without host: %d %s", w.Code, w.Body)
	}

	w = getReq(srv.handleDownload, "/api/download?host=nas&id="+cur+"&path="+filepath.Join(dir, "a.txt"))
	if w.Body.String() != "alpha" {
		t.Fatalf("download = %q, want alpha", w.Body)
	}

	w = getReq(srv.handleDiff, "/api/diff?host=nas&a="+old+"&b="+cur)
	var d restic.DiffStat
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || w.Code != 200 || d.Added != 1 {
		t.Fatalf("diff: %d %s", w.Code, w.Body)
	}

	w = getReq(srv.handleFind, "/api/find?host=nas&q=b.txt")
	var found []restic.Found
	if err := json.Unmarshal(w.Body.Bytes(), &found); err != nil || w.Code != 200 || len(found) != 1 || found[0].Versions != 1 {
		t.Fatalf("find: %d %s", w.Code, w.Body)
	}
}

func TestDeleteVersionOfAFolderSet(t *testing.T) {
	srv, box, _, ids := browseServer(t)
	ctx := context.Background()
	if w := post(t, srv.handleDeleteVersion, "/api/delete-version", `{"id":"`+ids[0]+`","host":"nas"}`); w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		snaps, err := box.Snapshots(ctx)
		if err == nil && len(snaps) == 1 && strings.HasPrefix(snaps[0].ID, ids[1]) && srv.sched.Running() == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the version was not deleted from the storage: %+v (err %v)", snaps, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	hotSnaps, err := srv.hot().Snapshots(ctx)
	if err != nil || len(hotSnaps) != 1 {
		t.Fatalf("hot snapshots = %d, %v; the client's snapshot must be untouched", len(hotSnaps), err)
	}
}

func TestUntagOfAFolderSetSnapshot(t *testing.T) {
	srv, box, _, ids := browseServer(t)
	ctx := context.Background()
	if err := box.Tag(ctx, ids[1], []string{restic.TagHold}, nil); err != nil {
		t.Fatal(err)
	}
	snaps, _ := box.Snapshots(ctx)
	var held string
	for _, sn := range snaps {
		if len(sn.Tags) > 0 {
			held = sn.ShortID
		}
	}
	if w := post(t, srv.handleUntag, "/api/untag", `{"id":"`+held+`","tag":"hold","host":"nas"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	snaps, _ = box.Snapshots(ctx)
	for _, sn := range snaps {
		if len(sn.Tags) > 0 {
			t.Fatalf("snapshot %s still tagged %v", sn.ShortID, sn.Tags)
		}
	}
}
