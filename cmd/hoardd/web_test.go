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
		if ext := filepath.Ext(p); ext == ".html" || ext == ".css" || ext == ".js" || ext == ".svg" {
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

// domEvents are the DOM event names an on<event> handler can be set for.
const domEvents = `click|dblclick|change|input|submit|reset|keydown|keyup|keypress|focus|blur|focusin|focusout|load|unload|beforeunload|error|abort|scroll|resize|wheel|contextmenu|copy|cut|paste|drag[a-z]*|drop|pointer[a-z]*|mouse[a-z]*|touch[a-z]*|animation[a-z]*|transition[a-z]*|toggle|message|hashchange|popstate|visibilitychange`

var (
	blockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	lineComment  = regexp.MustCompile("(?m)(^|[^:\\\"'`])//.*$")
)

// stripComments blanks comments out of JS or CSS text but keeps every newline,
// so line numbers stay right.
func stripComments(s string) string {
	s = blockComment.ReplaceAllStringFunc(s, func(m string) string { return strings.Repeat("\n", strings.Count(m, "\n")) })
	return lineComment.ReplaceAllString(s, "$1")
}

// The one absolute URL that may appear: the namespace attribute an SVG file needs, in favicon.svg only
// (it names a vocabulary, nothing is fetched). A line of that file with any other URL still fails.
const (
	absoluteURL = `(?i)\b(?:https?|wss?|ftp)://|["'` + "`" + `]//[a-z0-9]|\(\s*//[a-z0-9]`
	svgNS       = `xmlns="http:/` + `/www.w3.org/2000/svg"`
)

func svgNamespaceOnly(file, line string) bool {
	return file == "favicon.svg" && !regexp.MustCompile(absoluteURL).MatchString(strings.Replace(line, svgNS, "", 1))
}

func TestSVGNamespaceIsTheOnlyAllowedURL(t *testing.T) {
	re := regexp.MustCompile(absoluteURL)
	ns := "<svg " + svgNS + " " + `viewBox="0 0 1 1"></svg>`
	if got := hits(map[string]string{"favicon.svg": ns}, re, svgNamespaceOnly); len(got) != 0 {
		t.Errorf("the namespace attribute must be allowed in favicon.svg: %v", got)
	}
	for name, text := range map[string]string{
		"favicon.svg": "<svg " + svgNS + ` x="` + "http:/" + `/example.org/a"></svg>`,
		"other.svg":   ns,
		"js/core.js":  ns,
	} {
		if got := hits(map[string]string{name: text}, re, svgNamespaceOnly); len(got) == 0 {
			t.Errorf("%s: another URL, or the namespace elsewhere, must still fail", name)
		}
	}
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
		// an on<event>= attribute inside something that looks like a tag: a "<" and a tag name,
		// then no ; { } > or newline before the handler, which follows a space, a quote or a slash
		{"inline-handler-attribute", `(?i)<[a-z][^;{}<>\n]*?[\s"'/](on(?:` + domEvents + `)\s*=)(?:[^=]|$)`, nil},
		{"inline-handler-property", `(?i)(\.on(?:` + domEvents + `)\s*=)(?:[^=]|$)|(\[\s*` + q + `on(?:` + domEvents + `)` + q + `\s*\]\s*=)(?:[^=]|$)`, nil},
		{"inline-handler-setAttribute", `(?i)setAttribute\(\s*` + q + `on`, nil},
		{"code-from-string", `\beval\s*\(|\bnew\s+Function\b|\bFunction\s*\(|\bset(?:Timeout|Interval)\(\s*` + q, nil},
		{"other-network-apis", `XMLHttpRequest|WebSocket|EventSource|sendBeacon|importScripts|\bimport\s*\(|@import`, nil},
		{"absolute-url", absoluteURL, svgNamespaceOnly},
	}
	for _, r := range rules {
		t.Run(r.name, func(t *testing.T) {
			for _, h := range hits(files, regexp.MustCompile(r.re), r.allow) {
				t.Errorf("%s: %s", r.name, h)
			}
		})
	}
	t.Run("no-native-dialogs", func(t *testing.T) {
		// window.confirm, alert and prompt block automated browsers; askConfirm in core.js replaces them
		code := map[string]string{}
		for n, text := range files {
			code[n] = stripComments(text)
		}
		for _, h := range hits(code, regexp.MustCompile(`(?:^|[^.\w$]|\b(?:window|globalThis|self)\.)((?:confirm|alert|prompt)\s*\()`), nil) {
			t.Errorf("no-native-dialogs: %s", h)
		}
	})
	t.Run("one-inner-html-in-setHTML", func(t *testing.T) {
		n := strings.Count(files["js/core.js"], "innerHTML")
		if n != 1 || strings.Count(files["js/core.js"], "\n  el.innerHTML = r.s;\n") != 1 {
			t.Errorf("js/core.js: innerHTML must appear exactly once, as the line `el.innerHTML = r.s;` in setHTML (found %d)", n)
		}
	})
	t.Run("one-fetch-call-site", func(t *testing.T) {
		// a call, not the word in a comment and not a method such as repo.fetch(x)
		code := map[string]string{}
		for n, text := range files {
			code[n] = stripComments(text)
		}
		all := hits(code, regexp.MustCompile(`(?m)(?:^|[^.\w$]|\b(?:window|globalThis|self)\.)(fetch\s*\()`), nil)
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

// Every page can be reached: each registered route belongs to a section that has
// an entry in the menu (its first path segment is that entry's data-nav, which
// is also what the menu marks as current), and every menu entry opens a
// registered route. Pages below a section (a machine, a storage, a job's log,
// the add steps) are reached from that section's page.
func TestDashboardEveryRouteIsInTheMenu(t *testing.T) {
	all := ""
	for _, n := range scripts(t) {
		all += webText(t, "js/"+n)
	}
	var routes []string
	for _, m := range regexp.MustCompile(`\broute\("([^"]+)",`).FindAllStringSubmatch(all, -1) {
		routes = append(routes, m[1])
	}
	if len(routes) == 0 {
		t.Fatal("no routes found")
	}
	menu := map[string]string{} // data-nav -> href path
	for _, m := range regexp.MustCompile(`<a href="#(/[^"?]*)" data-nav="([^"]*)"`).FindAllStringSubmatch(webText(t, "index.html"), -1) {
		menu[m[2]] = m[1]
	}
	if len(menu) == 0 {
		t.Fatal("no menu entries found in index.html")
	}
	first := func(path string) string {
		if segs := strings.Split(strings.Trim(path, "/"), "/"); segs[0] != "" {
			return segs[0]
		}
		return ""
	}
	for _, r := range routes {
		if _, ok := menu[first(r)]; !ok {
			t.Errorf("route %s has no menu entry (a link with data-nav=%q in index.html)", r, first(r))
		}
	}
	matches := func(pattern, path string) bool {
		p, q := strings.Split(strings.Trim(pattern, "/"), "/"), strings.Split(strings.Trim(path, "/"), "/")
		if len(p) != len(q) {
			return false
		}
		for i := range p {
			if p[i] != q[i] && !strings.HasPrefix(p[i], ":") {
				return false
			}
		}
		return true
	}
	for nav, href := range menu {
		found := false
		for _, r := range routes {
			found = found || matches(r, href)
		}
		if !found {
			t.Errorf("the menu entry %q opens %s, which no page registers", nav, href)
		}
		if first(href) != nav {
			t.Errorf("the menu entry %q opens %s: data-nav must be its first path segment", nav, href)
		}
	}
}
