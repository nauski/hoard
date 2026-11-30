package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/nauski/hoard/internal/agent"
	"github.com/nauski/hoard/internal/agentapi"
	"github.com/nauski/hoard/internal/config"
)

// fakeAgent keeps a config and applies POST /api/config the way the agent
// does: decoded onto the current one.
type fakeAgent struct {
	cfg   agent.Config
	posts int
}

func (f *fakeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /api/status":
		st := agentapi.Status{Version: "0.39", Config: f.cfg}
		if f.cfg.RemoteManagement {
			eff := f.cfg
			eff.Paths = append(append([]string{}, f.cfg.Managed.Paths...), f.cfg.Paths...)
			eff.Schedule = f.cfg.Managed.Schedule
			st.Effective = &eff
		}
		_ = json.NewEncoder(w).Encode(st)
	case "GET /api/snapshots":
		_, _ = w.Write([]byte(`[]`))
	case "POST /api/config":
		f.posts++
		if err := json.NewDecoder(r.Body).Decode(&f.cfg); err != nil {
			w.WriteHeader(400)
			return
		}
		_ = json.NewEncoder(w).Encode(f.cfg)
	default:
		w.WriteHeader(404)
	}
}

func TestCommands(t *testing.T) {
	dir := t.TempDir()
	managed := agent.Config{Repository: "rest:http://u:secret@nas:8000/hot", Paths: []string{"/home/me"}, Excludes: []string{"*.tmp"},
		RemoteManagement: true, Managed: &config.ManagedSettings{Paths: []string{"/etc"}, Excludes: []string{"**/.cache"}, Schedule: "02:00"}}
	plain := agent.Config{Repository: "rest:http://u:secret@nas:8000/hot", Paths: []string{"/home/me"}}

	cases := []struct {
		name  string
		cfg   agent.Config
		args  []string
		code  int
		out   string // in stdout (or stderr for failures)
		posts int
		check func(t *testing.T, c agent.Config)
	}{
		{name: "status", cfg: plain, args: []string{"status"}, out: "No backup yet"},
		{name: "status hides password", cfg: plain, args: []string{"--json", "status"}, out: `"server": "nas:8000"`},
		{name: "add", cfg: plain, args: []string{"add", dir}, out: "Added " + dir, posts: 1,
			check: func(t *testing.T, c agent.Config) {
				if len(c.Paths) != 2 || c.Paths[1] != dir || c.Repository == "" {
					t.Errorf("paths %v repo %q", c.Paths, c.Repository)
				}
			}},
		{name: "add missing", cfg: plain, args: []string{"add", dir + "/nope"}, code: 1, out: "does not exist"},
		{name: "remove", cfg: plain, args: []string{"remove", "/home/me"}, out: "Its existing backups stay", posts: 1,
			check: func(t *testing.T, c agent.Config) {
				if len(c.Paths) != 0 {
					t.Errorf("paths %v", c.Paths)
				}
			}},
		{name: "remove required", cfg: managed, args: []string{"remove", "/etc"}, code: 1, out: "chosen on the server"},
		{name: "include required", cfg: managed, args: []string{"include", "**/.cache"}, code: 1, out: "set by the server"},
		{name: "schedule set", cfg: plain, args: []string{"schedule", "21:30"}, out: "daily at 21:30", posts: 1,
			check: func(t *testing.T, c agent.Config) {
				if c.Schedule != "21:30" {
					t.Errorf("schedule %q", c.Schedule)
				}
			}},
		{name: "schedule managed", cfg: managed, args: []string{"schedule", "21:30"}, code: 1, out: "The server sets this machine's schedule to 02:00"},
		{name: "folders json", cfg: managed, args: []string{"folders", "--json"}, out: `"required_paths": [`},
		{name: "stop without tty", cfg: plain, args: []string{"stop", "--yes"}, code: 1, out: "Nothing is running"},
		{name: "usage", cfg: plain, args: []string{"frobnicate"}, code: 2, out: "no command frobnicate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fa := &fakeAgent{cfg: tc.cfg}
			srv := httptest.NewServer(fa)
			defer srv.Close()
			o, args, err := ParseGlobal(append([]string{"--agent", srv.URL}, tc.args...))
			if err != nil {
				t.Fatal(err)
			}
			var out, errb bytes.Buffer
			code := Run(context.Background(), o, args, strings.NewReader(""), &out, &errb)
			all := out.String() + errb.String()
			if code != tc.code || !strings.Contains(all, tc.out) {
				t.Fatalf("exit %d, want %d; output:\n%s\nwant it to contain %q", code, tc.code, all, tc.out)
			}
			if strings.Contains(all, "secret") {
				t.Errorf("password printed:\n%s", all)
			}
			if fa.posts != tc.posts {
				t.Errorf("%d config saves, want %d", fa.posts, tc.posts)
			}
			if o.JSON && !json.Valid(out.Bytes()) {
				t.Errorf("--json output is not one JSON document:\n%s", out.String())
			}
			if tc.check != nil {
				tc.check(t, fa.cfg)
			}
		})
	}
}

func TestAgentDown(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	for _, args := range [][]string{{"status"}, {"--json", "folders"}} {
		o, rest, _ := ParseGlobal(append([]string{"--agent", srv.URL}, args...))
		var out, errb bytes.Buffer
		code := Run(context.Background(), o, rest, os.Stdin, &out, &errb)
		all := out.String() + errb.String()
		if code != ExitUnreachable || !strings.Contains(all, "systemctl --user start hoard-agent") {
			t.Errorf("%v: exit %d, output %q", args, code, all)
		}
		if o.JSON && !json.Valid(out.Bytes()) {
			t.Errorf("%v: not JSON: %q", args, out.String())
		}
	}
}
