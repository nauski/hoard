package tui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/nauski/hoard/internal/agent"
	"github.com/nauski/hoard/internal/agentapi"
	"github.com/nauski/hoard/internal/restic"
)

const id64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// recorder fakes the agent and records every POST.
type recorder struct {
	mu    sync.Mutex
	posts []string
	cfg   string // the answer to GET /api/config
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	if q.Method == "POST" {
		b, _ := io.ReadAll(q.Body)
		r.mu.Lock()
		r.posts = append(r.posts, q.URL.Path+" "+strings.TrimSpace(string(b)))
		r.mu.Unlock()
	}
	if q.Method == "GET" && q.URL.Path == "/api/config" && r.cfg != "" {
		_, _ = io.WriteString(w, r.cfg)
		return
	}
	_, _ = io.WriteString(w, `{}`)
}

func (r *recorder) sent() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.posts...)
}

func setup(t *testing.T) (*Model, *recorder) {
	rec := &recorder{}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	m := New(agentapi.New(srv.URL))
	m.st = &agentapi.Status{Version: "0.39"}
	m.snaps = []restic.Snapshot{{ID: id64, ShortID: id64[:8], Time: time.Now()}}
	return m, rec
}

func press(m *Model, keys ...string) tea.Cmd {
	var cmd tea.Cmd
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "space":
			msg = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}
		case "ctrl+s":
			msg = tea.KeyMsg{Type: tea.KeyCtrlS}
		case "ctrl+u":
			msg = tea.KeyMsg{Type: tea.KeyCtrlU}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		_, cmd = m.Update(msg)
	}
	return cmd
}

// run executes a command (and the commands of a batch) once, without feeding
// the results back: what was sent is what counts.
func run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if b, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range b {
			run(c)
		}
	}
}

func openFile(m *Model) {
	m.tab = tabRestore
	m.rest.level, m.rest.open, m.rest.dir = 1, id64, "/home/me"
	m.rest.entries = []restic.LsEntry{{Name: "a b.txt", Path: "/home/me/a b.txt", Type: "file"}}
}

func TestDeleteNeedsTheWordAndSendsTheStrictRequest(t *testing.T) {
	cases := []struct {
		name  string
		setup func(m *Model)
		keys  []string
		want  string
	}{
		{"path from one backup", openFile, []string{"D", "o"}, `/api/purge {"path":"/home/me/a b.txt","version":"` + id64 + `"}`},
		{"path from all backups", openFile, []string{"D", "a"}, `/api/purge {"path":"/home/me/a b.txt"}`},
		{"whole backup", func(m *Model) { m.tab = tabRestore }, []string{"D"}, `/api/delete-version {"id":"` + id64 + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, rec := setup(t)
			tc.setup(m)
			run(press(m, tc.keys...))
			if m.ask == nil || m.ask.word != "DELETE" || !strings.Contains(m.ask.text, "cannot be undone") {
				t.Fatalf("no DELETE question: %+v", m.ask)
			}
			for _, wrong := range []string{"", "delete", "DELET", "DELETE "} {
				run(press(m, "ctrl+u", wrong, "enter"))
				if len(rec.sent()) != 0 || m.ask == nil {
					t.Fatalf("typed %q: sent %v", wrong, rec.sent())
				}
			}
			run(press(m, "ctrl+u", "DELETE", "enter"))
			if got := rec.sent(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("sent %v, want %s", got, tc.want)
			}
		})
	}

	// esc at the question sends nothing
	m, rec := setup(t)
	openFile(m)
	run(press(m, "D", "o", "DELETE", "esc", "enter"))
	if len(rec.sent()) != 0 {
		t.Fatalf("sent after esc: %v", rec.sent())
	}
}

func TestInPlaceRestoreNeedsOverwrite(t *testing.T) {
	m, rec := setup(t)
	openFile(m)
	run(press(m, "r", "o"))
	if m.ask == nil || m.ask.word != "OVERWRITE" || !strings.Contains(m.ask.text, "OVERWRITES") {
		t.Fatalf("no OVERWRITE question: %+v", m.ask)
	}
	run(press(m, "overwrite", "enter"))
	if len(rec.sent()) != 0 {
		t.Fatalf("sent without the word: %v", rec.sent())
	}
	run(press(m, "ctrl+u", "OVERWRITE", "enter"))
	want := `/api/restore {"id":"` + id64 + `","path":"/home/me/a b.txt","mode":"inplace"}`
	if got := rec.sent(); len(got) != 1 || got[0] != want {
		t.Fatalf("sent %v, want %s", got, want)
	}
}

func TestFolderChangesAreNotSentBeforeSave(t *testing.T) {
	m, rec := setup(t)
	dir := t.TempDir()
	m.tab = tabFolders
	m.fold.fromConfig(&agent.Config{Paths: []string{"/home/me"}, Excludes: []string{"*.tmp"}})
	rec.cfg = `{"paths":["/home/me"],"excludes":["*.tmp"],"schedule":"21:00"}`
	m.fold.nodes["/"] = &node{entries: []agent.BrowseEntry{{Name: "srv", Path: "/srv", IsDir: true}}}
	m.fold.tree.cur = 1 // /srv

	run(press(m, "space"))           // back up /srv
	run(press(m, "a", dir, "enter")) // type a folder
	run(press(m, "e", "**/cache", "enter"))
	run(press(m, "2", "1")) // try to leave: it asks
	if m.ask == nil || m.tab != tabFolders {
		t.Fatalf("leaving with unsaved changes did not ask (tab %d)", m.tab)
	}
	run(press(m, "esc"))
	if len(rec.sent()) != 0 || !m.fold.dirty {
		t.Fatalf("sent before ctrl-s: %v", rec.sent())
	}
	run(press(m, "ctrl+s"))
	want := `/api/config {"excludes":["*.tmp","**/cache"],"paths":["/home/me","/srv","` + dir + `"]}`
	if got := rec.sent(); len(got) != 1 || got[0] != want {
		t.Fatalf("sent %v, want %s", got, want)
	}
}

func TestSaveRefusedWhenChangedElsewhere(t *testing.T) {
	for _, tab := range []int{tabFolders, tabSettings} {
		m, rec := setup(t)
		m.tab = tab
		cfg := &agent.Config{Paths: []string{"/home/me"}, Schedule: "21:00"}
		m.fold.fromConfig(cfg)
		m.set.fromConfig(cfg)
		// meanwhile the command line added a folder and changed the time
		rec.cfg = `{"paths":["/home/me","/srv"],"schedule":"02:00"}`
		if tab == tabFolders {
			m.fold.nodes["/"] = &node{entries: []agent.BrowseEntry{{Name: "opt", Path: "/opt", IsDir: true}}}
			m.fold.tree.cur = 1
			run(press(m, "space"))
		} else {
			run(press(m, "enter", "ctrl+u", "22:00", "enter"))
		}
		if !m.dirty() {
			t.Fatalf("tab %d: no change made", tab)
		}
		var msgs []tea.Msg
		if cmd := press(m, "ctrl+s"); cmd != nil {
			msgs = append(msgs, cmd())
		}
		if got := rec.sent(); len(got) != 0 {
			t.Fatalf("tab %d: sent %v over a change made elsewhere", tab, got)
		}
		if len(msgs) != 1 {
			t.Fatalf("tab %d: no answer", tab)
		}
		m.Update(msgs[0])
		if !strings.Contains(m.errLine, "changed somewhere else") || !strings.Contains(m.errLine, "Press R") {
			t.Fatalf("tab %d: said %q", tab, m.errLine)
		}
	}
}

func TestRestoreTargetNeverTheOriginals(t *testing.T) {
	for _, typed := range []string{"/", "/.", "/./", "/home/..", "//", "/home/me", "/home", "/home/me/x/../"} {
		if got, bad := restoreTarget(typed, []string{"/home/me/x"}); bad == "" {
			t.Errorf("%q accepted as %q", typed, got)
		}
	}
	if got, bad := restoreTarget("/tmp/r/./", []string{"/home/me/x"}); bad != "" || got != "/tmp/r" {
		t.Errorf("/tmp/r/./: %q %q", got, bad)
	}

	// the request carries the cleaned folder
	m, rec := setup(t)
	openFile(m)
	run(press(m, "r", "f", "/home/.."))
	run(press(m, "enter"))
	if len(rec.sent()) != 0 {
		t.Fatalf("restored into /home/..: %v", rec.sent())
	}
	run(press(m, "r", "f", "/tmp/r//", "enter"))
	want := `/api/restore {"id":"` + id64 + `","path":"/home/me/a b.txt","target":"/tmp/r","mode":"folder"}`
	if got := rec.sent(); len(got) != 1 || got[0] != want {
		t.Fatalf("sent %v, want %s", got, want)
	}
}
