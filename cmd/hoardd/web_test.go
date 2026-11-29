package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The dashboard is plain files without a JS test harness. These tests guard
// what the code review cannot see at a glance: every script is loaded and
// parses, markup is only ever built through html`` and set through setHTML,
// there are no inline handlers and no external requests, and every page is
// registered.

func webText(t *testing.T, name string) string {
	t.Helper()
	raw, err := webFiles.ReadFile("web/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func scripts(t *testing.T) []string {
	t.Helper()
	entries, err := webFiles.ReadDir("web/js")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".js") {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		t.Fatal("no scripts in web/js")
	}
	return names
}

func TestDashboardLoadsEveryScript(t *testing.T) {
	page := webText(t, "index.html")
	for _, n := range scripts(t) {
		if !strings.Contains(page, `<script src="js/`+n+`"></script>`) {
			t.Errorf("index.html does not load js/%s", n)
		}
	}
	if i := strings.Index(page, `<script src="js/`); i < 0 || !strings.HasPrefix(page[i:], `<script src="js/core.js"></script>`) {
		t.Error("js/core.js must be the first script")
	}
	if !strings.Contains(page, `<link rel="stylesheet" href="app.css">`) {
		t.Error("index.html does not load app.css")
	}
}

func TestDashboardScriptsParse(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	dir := t.TempDir()
	for _, n := range scripts(t) {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte(webText(t, "js/"+n)), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(node, "--check", p).CombinedOutput(); err != nil {
			t.Errorf("node --check js/%s: %v\n%s", n, err, out)
		}
	}
}

func TestDashboardEscapesAndMakesNoExternalRequests(t *testing.T) {
	files := map[string]string{"index.html": webText(t, "index.html"), "app.css": webText(t, "app.css")}
	for _, n := range scripts(t) {
		files["js/"+n] = webText(t, "js/"+n)
	}
	inline := regexp.MustCompile(`(?i)\son[a-z]+\s*=\s*["']`)
	external := regexp.MustCompile(`(?i)(src|href|action)\s*=\s*["']?(https?:)?//|url\(\s*["']?(https?:)?//|@import|fetch\(\s*["'\x60]https?:`)
	for name, text := range files {
		if inline.MatchString(text) {
			t.Errorf("%s has an inline event handler: %s", name, inline.FindString(text))
		}
		if m := external.FindString(text); m != "" {
			t.Errorf("%s makes an external request: %s", name, m)
		}
		for _, bad := range []string{"insertAdjacentHTML", "outerHTML", "document.write", "eval(", "new Function"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s uses %s", name, bad)
			}
		}
		n := strings.Count(text, "innerHTML")
		if name == "js/core.js" {
			if n != 1 || !strings.Contains(text, "el.innerHTML = r.s;") {
				t.Errorf("core.js: innerHTML must appear exactly once, inside setHTML")
			}
		} else if n != 0 {
			t.Errorf("%s uses innerHTML; use setHTML(el, html`...`)", name)
		}
	}
}

func TestDashboardRegistersEveryRoute(t *testing.T) {
	all := ""
	for _, n := range scripts(t) {
		all += webText(t, "js/"+n)
	}
	for _, r := range []string{"/", "/machines", "/machines/~new", "/machines/:host", "/folders", "/folders/~new",
		"/folders/:name", "/storage", "/storage/new", "/storage/:id", "/activity", "/activity/:key", "/restore",
		"/restore/:host", "/restore/:host/:id", "/settings", "/settings/:section"} {
		if !strings.Contains(all, `route("`+r+`",`) {
			t.Errorf("no page registers the route %s", r)
		}
	}
}
