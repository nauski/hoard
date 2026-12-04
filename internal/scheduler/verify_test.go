package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/restic"
	"github.com/nauski/hoard/internal/state"
)

// newVerifyScheduler builds a scheduler whose HOT repo is a real local restic
// repo seeded with one snapshot. Skips if restic is absent.
func newVerifyScheduler(t *testing.T) *Scheduler {
	t.Helper()
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	repoDir := t.TempDir()
	fixtures := t.TempDir()
	if err := os.WriteFile(filepath.Join(fixtures, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := func(a ...string) {
		cmd := exec.Command("restic", a...)
		cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repoDir, "RESTIC_PASSWORD=test")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restic %v: %v\n%s", a, err, out)
		}
	}
	env("init")
	env("backup", "--host", "vhost", fixtures)

	cfg := config.NewStore(&config.Config{
		Hot: config.Repo{Repository: repoDir, Password: "test"},
	}, "")
	st, _ := state.Load("")
	st.SetClients(map[string]state.Client{
		"vhost": {Hostname: "vhost", SnapshotID: "latest"},
	})
	return New(cfg, "restic", st, slog.New(slog.NewTextHandler(os.Stderr, nil)))
}

func TestVerifyOK(t *testing.T) {
	s := newVerifyScheduler(t)
	s.Verify(context.Background())
	v := s.store.Snapshot().LastVerify
	if v == nil || !v.OK {
		t.Fatalf("expected successful verify, got %+v", v)
	}
}

func TestVerifyNoClients(t *testing.T) {
	s := newVerifyScheduler(t)
	s.store.SetClients(map[string]state.Client{}) // no clients
	s.Verify(context.Background())
	v := s.store.Snapshot().LastVerify
	// Neutral skip: either nil or OK with a "no eligible" note — never a false failure.
	if v != nil && !v.OK && v.Err != "" {
		t.Fatalf("no-clients verify must not be a hard failure, got %+v", v)
	}
}

// verifyFake builds a scheduler over a restic stand-in: this server's copy
// (/hot) holds machine h1 (version a1); storage box (/box) holds h1's copy
// (c1) and folder set nas (n1), whose original is a live file. A version's
// listing is $DATA/ls.<id>; a restore copies $DATA/files.<id><path> into the
// target. restored is what box gives back for the live file. Returns the
// scheduler, the live file and the scratch folder.
func verifyFake(t *testing.T, restored string) (*Scheduler, string, string) {
	t.Helper()
	data, dir := t.TempDir(), t.TempDir()
	live := filepath.Join(t.TempDir(), "nas", "doc.txt")
	put := func(p, content string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(live, "original")
	info, err := os.Stat(live)
	if err != nil {
		t.Fatal(err)
	}
	node := func(p string, size int64, mtime time.Time) string {
		b, _ := json.Marshal(map[string]any{"message_type": "node", "type": "file", "name": filepath.Base(p), "path": p, "size": size, "mtime": mtime})
		return string(b) + "\n"
	}
	put(filepath.Join(data, "snaps.hot"), `[{"id":"a1","short_id":"a1","hostname":"h1","time":"2026-01-01T00:00:00Z"}]`)
	put(filepath.Join(data, "snaps.box"), `[{"id":"c1","short_id":"c1","hostname":"h1","time":"2026-01-01T00:00:00Z"},{"id":"n1","short_id":"n1","hostname":"nas","time":"2026-01-01T00:00:00Z"}]`)
	for _, id := range []string{"a1", "c1"} {
		put(filepath.Join(data, "ls."+id), node("/etc/h1.conf", 5, time.Now()))
		put(filepath.Join(data, "files."+id, "etc", "h1.conf"), "hello")
	}
	put(filepath.Join(data, "ls.n1"), node(live, info.Size(), info.ModTime()))
	put(filepath.Join(data, "files.n1")+live, restored)

	script := `#!/bin/sh
repo=$(basename "$RESTIC_REPOSITORY")
case " $* " in *" snapshots "*) cat "` + data + `/snaps.$repo"; exit 0 ;; esac
prev=; id=; tgt=
for a in "$@"; do
  case "$prev" in
  ls) cat "` + data + `/ls.$a" ;;
  restore) id=$a ;;
  --target) tgt=$a ;;
  --include) mkdir -p "$tgt$(dirname "$a")"; cp "` + data + `/files.$id$a" "$tgt$a" ;;
  esac
  prev=$a
done
exit 0
`
	bin := filepath.Join(dir, "restic")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.NewStore(&config.Config{
		Hot:           config.Repo{Repository: "/hot", Password: "x"},
		Offsite:       []config.Offsite{{ID: "box", Label: "Box", Default: true, Repo: config.Repo{Repository: "/box", Password: "x"}}},
		ServerFolders: []config.ServerFolders{{Name: "nas", Paths: []string{filepath.Dir(live)}, Storages: []string{"box"}}},
		StatePath:     filepath.Join(dir, "state", "hoard-state.json"),
	}, "")
	st, _ := state.Load("")
	s := New(cfg, bin, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return s, live, s.testRestoreDir()
}

func TestVerifyEveryStorageAndSource(t *testing.T) {
	s, _, scratch := verifyFake(t, "original")
	s.Verify(context.Background())

	snap := s.store.Snapshot()
	for _, k := range []string{"verify@hot", "verify@box"} {
		if !snap.LastByJob[k].OK {
			t.Errorf("%s = %+v, want OK", k, snap.LastByJob[k])
		}
	}
	if m := snap.LastByJob["verify@box"].Message; m != "2 sources, 2 files, 13 B came back intact; 1 matched the original files" {
		t.Errorf("box message = %q", m)
	}
	var got []string
	for _, it := range snap.VerifyItems {
		got = append(got, fmt.Sprintf("%s/%s/%s/%d/%d/%v", it.Storage, it.Source, it.Version, it.Files, it.Matched, it.OK))
	}
	want := []string{"hot/h1/a1/1/0/true", "box/h1/c1/1/0/true", "box/nas/n1/1/1/true"}
	if !slices.Equal(got, want) {
		t.Errorf("items = %v, want %v", got, want)
	}
	if v := snap.LastVerify; v == nil || !v.OK || v.Summary == "" {
		t.Errorf("last_verify = %+v", v)
	}
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Errorf("scratch folder %s still there (%v)", scratch, err)
	}
}

func TestVerifyDifferentFromUnchangedOriginalFails(t *testing.T) {
	s, _, scratch := verifyFake(t, "0riginal") // same size, other content
	note := &recordingNotifier{}
	s.SetNotifier(note)
	s.Verify(context.Background())

	snap := s.store.Snapshot()
	box := snap.LastByJob["verify@box"]
	if box.OK || !strings.Contains(box.Message, "came back different from the original") {
		t.Fatalf("verify@box = %+v, want a failure naming the difference", box)
	}
	if !snap.LastByJob["verify@hot"].OK || snap.LastVerify.OK || note.count() != 1 {
		t.Fatalf("hot = %+v, last_verify = %+v, alerts = %v", snap.LastByJob["verify@hot"], snap.LastVerify, note.calls)
	}
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Errorf("scratch folder %s still there after a failure (%v)", scratch, err)
	}
}

func TestVerifyChangedOriginalIsNotAFailure(t *testing.T) {
	s, live, _ := verifyFake(t, "0riginal")
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(live, later, later); err != nil { // changed since the backup
		t.Fatal(err)
	}
	s.Verify(context.Background())

	box := s.store.Snapshot().LastByJob["verify@box"]
	if !box.OK || strings.Contains(box.Message, "matched") {
		t.Fatalf("verify@box = %+v, want OK without a match", box)
	}
}

func TestReservoirStaysBounded(t *testing.T) {
	var r reservoir
	for i := 0; i < 10*verifyPool; i++ {
		r.add(restic.LsEntry{Path: fmt.Sprintf("/d/f%d", i), Size: uint64(i%1000 + 1)})
	}
	r.add(restic.LsEntry{Path: "/d/empty"})
	r.add(restic.LsEntry{Path: "/d/huge", Size: verifyMaxFileBytes + 1})
	if len(r.files) != verifyPool || r.seen != 10*verifyPool {
		t.Fatalf("kept %d of %d seen, want %d of %d", len(r.files), r.seen, verifyPool, 10*verifyPool)
	}
	late := 0
	for _, f := range r.files {
		var n int
		fmt.Sscanf(f.Path, "/d/f%d", &n)
		if n >= verifyPool {
			late++
		}
	}
	if late < verifyPool/2 { // uniform: ~90% should come after the first pool
		t.Fatalf("only %d of %d kept files came after the first %d", late, verifyPool, verifyPool)
	}
}
