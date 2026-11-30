package agentapi

import (
	"context"
	"github.com/nauski/hoard/internal/agent"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const id64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestRequests(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = strings.TrimSpace(r.Method + " " + r.URL.RequestURI() + " " + strings.TrimSpace(string(b)))
		switch r.URL.Path {
		case "/api/status":
			_, _ = io.WriteString(w, `{"version":"0.39","config":{"paths":["/home/me"],"remote_management":true,"managed":{"schedule":"02:00"}},"live":{"running":true,"kind":"backup"}}`)
		case "/api/backup":
			w.WriteHeader(409)
			_, _ = io.WriteString(w, `{"error":"a backup is already running"}`)
		case "/api/ls":
			_, _ = io.WriteString(w, `[]`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()
	c, ctx := New(srv.URL), context.Background()

	st, err := c.Status(ctx)
	if err != nil || st.Version != "0.39" || !st.Live.Running || st.Used().Paths[0] != "/home/me" || ManagedSchedule(st) == "" {
		t.Fatalf("status: %+v %v", st, err)
	}
	if err := c.Backup(ctx); StatusOf(err) != 409 || err.Error() != "a backup is already running" {
		t.Fatalf("backup: %v", err)
	}

	cases := []struct {
		name string
		call func() error
		want string // "" = nothing may be sent
	}{
		{"purge one", func() error { return c.PurgeFromBackup(ctx, "/home/me/a b", id64) }, `POST /api/purge {"path":"/home/me/a b","version":"` + id64 + `"}`},
		{"purge all", func() error { return c.PurgeFromAll(ctx, "/home/me/x") }, `POST /api/purge {"path":"/home/me/x"}`},
		{"purge one, short id", func() error { return c.PurgeFromBackup(ctx, "/home/me/x", "01234567") }, ""},
		{"purge one, no id", func() error { return c.PurgeFromBackup(ctx, "/home/me/x", "") }, ""},
		{"purge relative", func() error { return c.PurgeFromAll(ctx, "x") }, ""},
		{"delete backup", func() error { return c.DeleteBackup(ctx, id64) }, `POST /api/delete-version {"id":"` + id64 + `"}`},
		{"delete short id", func() error { return c.DeleteBackup(ctx, "0123") }, ""},
		{"restore inplace", func() error { return c.Restore(ctx, RestoreRequest{ID: id64, Path: "/etc", Mode: "inplace"}) }, `POST /api/restore {"id":"` + id64 + `","path":"/etc","mode":"inplace"}`},
		{"config patch", func() error { _, err := c.SetConfig(ctx, map[string]any{"schedule": ""}); return err }, `POST /api/config {"schedule":""}`},
		{"ls", func() error { _, err := c.Ls(ctx, id64, "/a b"); return err }, `GET /api/ls?id=` + id64 + `&path=%2Fa+b `},
	}
	for _, tc := range cases {
		got = ""
		err := tc.call()
		if tc.want == "" {
			if err == nil || got != "" {
				t.Errorf("%s: sent %q, err %v; want nothing sent", tc.name, got, err)
			}
			continue
		}
		if err != nil || got != strings.TrimSpace(tc.want) {
			t.Errorf("%s: got %q (%v), want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	_, err := New(srv.URL).Status(context.Background())
	if !Unreachable(err) {
		t.Fatalf("want unreachable, got %v", err)
	}
}

func TestBesideAndWords(t *testing.T) {
	now := time.Date(2026, 11, 30, 21, 5, 0, 0, time.Local)
	r, to := Beside(id64, "/home/me/a.txt", false, now)
	if r.ID != id64+":/home/me" || r.Path != "/a.txt" || to != "/home/me/a.txt.restored-20261130-210500" || r.Target != to {
		t.Errorf("file: %+v %s", r, to)
	}
	r, _ = Beside(id64, "/home/me/d", true, now)
	if r.ID != id64+":/home/me/d" || r.Path != "" {
		t.Errorf("dir: %+v", r)
	}
	if m := Mask("rest:http://u:secret@nas:8000/hot"); strings.Contains(m, "secret") {
		t.Errorf("mask: %s", m)
	}
	if s := Show("a\x1b[31mb‮"); strings.ContainsAny(s, "\x1b‮") {
		t.Errorf("show: %q", s)
	}
}

func TestLeadOffsite(t *testing.T) {
	two := []agent.OffsiteStorage{{ID: "a", Label: "Hetzner Box"}, {ID: "b", Label: "IDrive e2"}}
	for _, c := range []struct {
		name   string
		stores []agent.OffsiteStorage
		srv    []string
		mine   []string
		want   string
	}{
		{"one", two, []string{"a"}, nil, "A copy also goes offsite to Hetzner Box."},
		{"two, union, unknown id ignored", two, []string{"b"}, []string{"a", "zz"}, "A copy also goes offsite to Hetzner Box and IDrive e2."},
		{"none chosen", two, nil, nil, "No offsite copy is set for this machine."},
		{"not known", nil, []string{"a"}, []string{"a"}, ""},
	} {
		s := &Status{OffsiteStorages: c.stores, OffsiteServer: c.srv}
		s.Config.Offsite = c.mine
		if got := offsiteWords(s); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
