package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nauski/hoard/internal/config"
)

// A restore target that is, or lies inside, hoard's own data is refused with
// a sentence naming what is there; also when reached through a symlink. The
// folder of the state file is refused itself only: in the container it is
// the one writable mount (/data), so restores go into a folder below it.
func TestRestoreRefusesHoardsOwnData(t *testing.T) {
	base := t.TempDir()
	mk := func(p string) string {
		p = filepath.Join(base, p)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	data, hot, box, src, free := mk("data"), mk("data/hot"), mk("box"), mk("src"), mk("restore")
	link := filepath.Join(base, "link")
	if err := os.Symlink(box, link); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{
		Hot:        config.Repo{Repository: hot},
		StatePath:  filepath.Join(data, "state", "hoard-state.json"),
		SourceRoot: src,
		Offsite: []config.Offsite{
			{Label: "Box", Repo: config.Repo{Repository: "local:" + box}},
			{Label: "Cloud", Repo: config.Repo{Repository: "s3:https://e2/" + free}},
		},
	}
	for target, want := range map[string]string{
		filepath.Join(data, "state"):         "hoard's own data folder",
		filepath.Join(data, "state", "x/y"):  "",
		hot:                                  "the copy on this server",
		filepath.Join(hot, "data"):           "the copy on this server",
		filepath.Join(data, "repos", "desk"): "the copy on this server",
		box:                                  "the storage Box",
		filepath.Join(link, "new", "dir"):    "the storage Box",
		src:                                  "the folders this server backs up",
		filepath.Join(src, "a"):              "the folders this server backs up",
		filepath.Join(free, "ok"):            "",
		free:                                 "",
		filepath.Join(base, "dat"):           "",
	} {
		got := ownTarget(c, target)
		if (want == "") != (got == "") || !strings.Contains(got, want) || (got != "" && !strings.HasPrefix(got, "the target folder")) {
			t.Errorf("%s: %q, want %q", target, got, want)
		}
	}
	c.SourceRoot = "/"
	if got := ownTarget(c, filepath.Join(free, "ok")); got != "" {
		t.Errorf("a source root of / refuses %q", got)
	}
}

// The handler refuses such a target before anything runs.
func TestRestoreIntoTheHotRepositoryIsRefused(t *testing.T) {
	srv, _ := newRestoreServer(t)
	hot := srv.cfg.Load().Hot.Repository
	w := post(t, srv.handleRestore, "/api/restore", `{"id":"`+onlyID(t, srv)+`","target":"`+filepath.Join(hot, "x")+`"}`)
	wantStatus(t, "hot", w, 400, "the copy on this server")
	if srv.sched.Running() != "" {
		t.Fatal("a refused restore took the job lock")
	}
	wantStatus(t, "bad path", post(t, srv.handleRestore, "/api/restore", `{"id":"`+onlyID(t, srv)+`","path":"a/../b","target":"`+t.TempDir()+`"}`), 400, "path")
}
