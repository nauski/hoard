package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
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

// webSources returns every html, css and js file below web/, by path relative to web/.
func webSources(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := fs.WalkDir(webFiles, "web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if ext := filepath.Ext(p); ext == ".html" || ext == ".css" || ext == ".js" {
			raw, err := webFiles.ReadFile(p)
			if err != nil {
				return err
			}
			files[strings.TrimPrefix(p, "web/")] = string(raw)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// hits lists "file:line: text" for every match of re (its first group when it
// has one) in every file that allow does not exempt.
func hits(files map[string]string, re *regexp.Regexp, allow func(file, line string) bool) []string {
	var out []string
	for name, text := range files {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			start, end := m[0], m[1]
			if len(m) >= 4 && m[2] >= 0 {
				start, end = m[2], m[3]
			}
			ls := strings.LastIndex(text[:start], "\n") + 1
			le := strings.Index(text[start:], "\n")
			if le < 0 {
				le = len(text)
			} else {
				le += start
			}
			line := strings.TrimSpace(text[ls:le])
			if allow != nil && allow(name, line) {
				continue
			}
			out = append(out, name+":"+strconv.Itoa(strings.Count(text[:start], "\n")+1)+": "+text[start:end]+"   | "+line)
		}
	}
	sort.Strings(out)
	return out
}

func TestDashboardEscapesAndMakesNoExternalRequests(t *testing.T) {
	files := webSources(t)
	const q = "[\"'`]"
	setHTMLLine := func(file, line string) bool { return file == "js/core.js" && line == "el.innerHTML = r.s;" }
	rules := []struct {
		name  string
		re    string
		allow func(file, line string) bool
	}{
		{"markup-writing-api", `(?i)innerHTML|outerHTML|insertAdjacentHTML|document\.write|setHTMLUnsafe|createContextualFragment|DOMParser|srcdoc`, setHTMLLine},
		// an on...= attribute inside a tag, or at the start of a quoted piece of markup
		{"inline-handler-attribute", `(?i)(?:<[a-z][^>]*?|` + q + `)\s(on[a-z]+\s*=)[^=>]`, nil},
		{"inline-handler-property", `(?i)(\.on[a-z]+\s*=)[^=>]|(\[\s*` + q + `on[a-z]+` + q + `\s*\]\s*=)[^=>]`, nil},
		{"inline-handler-setAttribute", `(?i)setAttribute\(\s*` + q + `on`, nil},
		{"code-from-string", `\beval\s*\(|\bnew\s+Function\b|\bFunction\s*\(|\bset(?:Timeout|Interval)\(\s*` + q, nil},
		{"other-network-apis", `XMLHttpRequest|WebSocket|EventSource|sendBeacon|importScripts|\bimport\s*\(|@import`, nil},
		{"absolute-url", `(?i)\b(?:https?|wss?|ftp)://|` + q + `//[a-z0-9]|\(\s*//[a-z0-9]`, nil},
	}
	for _, r := range rules {
		t.Run(r.name, func(t *testing.T) {
			for _, h := range hits(files, regexp.MustCompile(r.re), r.allow) {
				t.Errorf("%s: %s", r.name, h)
			}
		})
	}
	t.Run("one-inner-html-in-setHTML", func(t *testing.T) {
		n := strings.Count(files["js/core.js"], "innerHTML")
		if n != 1 || strings.Count(files["js/core.js"], "\n  el.innerHTML = r.s;\n") != 1 {
			t.Errorf("js/core.js: innerHTML must appear exactly once, as the line `el.innerHTML = r.s;` in setHTML (found %d)", n)
		}
	})
	t.Run("one-fetch-call-site", func(t *testing.T) {
		all := hits(files, regexp.MustCompile(`\bfetch\s*\(`), nil)
		if len(all) != 1 || !strings.HasPrefix(all[0], "js/core.js:") {
			t.Errorf("fetch( must appear exactly once, in js/core.js; found %d: %v", len(all), all)
		}
	})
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
