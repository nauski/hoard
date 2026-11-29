// Package webcheck holds the page-safety checks that both web front ends
// (cmd/hoardd/web and cmd/hoard-agent/web) are tested with. The pages are plain
// files without a JS test harness; these checks guard what a code review cannot
// see at a glance: every script is loaded and parses, markup is only built
// through html“ and set through setHTML, there are no inline handlers, native
// dialogs or external requests, every page is registered and in the menu, and
// no internal term reaches the text a person reads.
//
// Each check takes the page's files as an fs.FS rooted at its web folder
// (index.html, app.css, js/*.js) and reports through the caller's *testing.T.
package webcheck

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

func text(t *testing.T, web fs.FS, name string) string {
	t.Helper()
	raw, err := fs.ReadFile(web, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Scripts lists the .js files in js/.
func Scripts(t *testing.T, web fs.FS) []string {
	t.Helper()
	entries, err := fs.ReadDir(web, "js")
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
		t.Fatal("no scripts in js")
	}
	return names
}

// LoadsEveryScript: index.html loads every script, core.js first, and app.css.
func LoadsEveryScript(t *testing.T, web fs.FS) {
	t.Helper()
	page := text(t, web, "index.html")
	for _, n := range Scripts(t, web) {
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

// ScriptsParse runs node --check on every script (skipped without node).
func ScriptsParse(t *testing.T, web fs.FS) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	dir := t.TempDir()
	for _, n := range Scripts(t, web) {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte(text(t, web, "js/"+n)), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(node, "--check", p).CombinedOutput(); err != nil {
			t.Errorf("node --check js/%s: %v\n%s", n, err, out)
		}
	}
}

// Sources returns every html, css, js and svg file below the web folder, by path relative to it.
func Sources(t *testing.T, web fs.FS) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := fs.WalkDir(web, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if ext := filepath.Ext(p); ext == ".html" || ext == ".css" || ext == ".js" || ext == ".svg" {
			raw, err := fs.ReadFile(web, p)
			if err != nil {
				return err
			}
			files[p] = string(raw)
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
func Hits(files map[string]string, re *regexp.Regexp, allow func(file, line string) bool) []string {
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

// DomEvents are the DOM event names an on<event> handler can be set for.
const DomEvents = `click|dblclick|change|input|submit|reset|keydown|keyup|keypress|focus|blur|focusin|focusout|load|unload|beforeunload|error|abort|scroll|resize|wheel|contextmenu|copy|cut|paste|drag[a-z]*|drop|pointer[a-z]*|mouse[a-z]*|touch[a-z]*|animation[a-z]*|transition[a-z]*|toggle|message|hashchange|popstate|visibilitychange`

var (
	blockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	lineComment  = regexp.MustCompile("(?m)(^|[^:\\\"'`])//.*$")
)

// stripComments blanks comments out of JS or CSS text but keeps every newline,
// so line numbers stay right.
func StripComments(s string) string {
	s = blockComment.ReplaceAllStringFunc(s, func(m string) string { return strings.Repeat("\n", strings.Count(m, "\n")) })
	return lineComment.ReplaceAllString(s, "$1")
}

// AbsoluteURL is the one absolute URL that may appear: the namespace attribute an SVG file needs, in favicon.svg only
// (it names a vocabulary, nothing is fetched). A line of that file with any other URL still fails.
const (
	AbsoluteURL = `(?i)\b(?:https?|wss?|ftp)://|["'` + "`" + `]//[a-z0-9]|\(\s*//[a-z0-9]`
	SvgNS       = `xmlns="http:/` + `/www.w3.org/2000/svg"`
)

func SvgNamespaceOnly(file, line string) bool {
	return file == "favicon.svg" && !regexp.MustCompile(AbsoluteURL).MatchString(strings.Replace(line, SvgNS, "", 1))
}

// Safety runs one subtest per rule: escaping, no inline handlers, no native
// dialogs, no code from strings, no external requests, one markup-writing call
// site and one fetch call site (both in js/core.js).
func Safety(t *testing.T, web fs.FS) {
	files := Sources(t, web)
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
		{"inline-handler-attribute", `(?i)<[a-z][^;{}<>\n]*?[\s"'/](on(?:` + DomEvents + `)\s*=)(?:[^=]|$)`, nil},
		{"inline-handler-property", `(?i)(\.on(?:` + DomEvents + `)\s*=)(?:[^=]|$)|(\[\s*` + q + `on(?:` + DomEvents + `)` + q + `\s*\]\s*=)(?:[^=]|$)`, nil},
		{"inline-handler-setAttribute", `(?i)setAttribute\(\s*` + q + `on`, nil},
		{"code-from-string", `\beval\s*\(|\bnew\s+Function\b|\bFunction\s*\(|\bset(?:Timeout|Interval)\(\s*` + q, nil},
		{"other-network-apis", `XMLHttpRequest|WebSocket|EventSource|sendBeacon|importScripts|\bimport\s*\(|@import`, nil},
		{"absolute-url", AbsoluteURL, SvgNamespaceOnly},
	}
	for _, r := range rules {
		t.Run(r.name, func(t *testing.T) {
			for _, h := range Hits(files, regexp.MustCompile(r.re), r.allow) {
				t.Errorf("%s: %s", r.name, h)
			}
		})
	}
	t.Run("no-native-dialogs", func(t *testing.T) {
		// window.confirm, alert and prompt block automated browsers; askConfirm in core.js replaces them
		code := map[string]string{}
		for n, text := range files {
			code[n] = StripComments(text)
		}
		for _, h := range Hits(code, regexp.MustCompile(`(?:^|[^.\w$]|\b(?:window|globalThis|self)\.)((?:confirm|alert|prompt)\s*\()`), nil) {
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
			code[n] = StripComments(text)
		}
		all := Hits(code, regexp.MustCompile(`(?m)(?:^|[^.\w$]|\b(?:window|globalThis|self)\.)(fetch\s*\()`), nil)
		if len(all) != 1 || !strings.HasPrefix(all[0], "js/core.js:") {
			t.Errorf("fetch( must appear exactly once, in js/core.js; found %d: %v", len(all), all)
		}
	})
}

// RoutesRegistered: some script registers each of the routes.
func RoutesRegistered(t *testing.T, web fs.FS, want []string) {
	all := ""
	for _, n := range Scripts(t, web) {
		all += text(t, web, "js/"+n)
	}
	for _, r := range want {
		if !strings.Contains(all, `route("`+r+`",`) {
			t.Errorf("no page registers the route %s", r)
		}
	}
}

// EveryRouteIsInTheMenu: every page can be reached: each registered route belongs to a section that has
// an entry in the menu (its first path segment is that entry's data-nav, which
// is also what the menu marks as current), and every menu entry opens a
// registered route. Pages below a section (a machine, a storage, a job's log,
// the add steps) are reached from that section's page.
func EveryRouteIsInTheMenu(t *testing.T, web fs.FS) {
	all := ""
	for _, n := range Scripts(t, web) {
		all += text(t, web, "js/"+n)
	}
	var routes []string
	for _, m := range regexp.MustCompile(`\broute\("([^"]+)",`).FindAllStringSubmatch(all, -1) {
		routes = append(routes, m[1])
	}
	if len(routes) == 0 {
		t.Fatal("no routes found")
	}
	menu := map[string]string{} // data-nav -> href path
	for _, m := range regexp.MustCompile(`<a href="#(/[^"?]*)" data-nav="([^"]*)"`).FindAllStringSubmatch(text(t, web, "index.html"), -1) {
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

// Word is a banned term with the pattern that finds it.
type Word struct {
	Name string
	Re   *regexp.Regexp
}

// BannedWords are the internal terms that must not be visible.
var BannedWords = []Word{
	{"hot", regexp.MustCompile(`(?i)\bhot\b`)},
	{"cold", regexp.MustCompile(`(?i)\bcold\b`)},
	{"own repo / shared repo", regexp.MustCompile(`(?i)\b(own|shared) repo(sitory)?\b`)},
	{"mirror", regexp.MustCompile(`(?i)\bmirror(s|ed|ing)?\b`)},
	{"anomaly", regexp.MustCompile(`(?i)\banomal`)},
	{"mass deletion", regexp.MustCompile(`(?i)mass[- ]deletion`)},
	{"vanished", regexp.MustCompile(`(?i)\bvanish`)},
	{"held / hold", regexp.MustCompile(`(?i)\b(held|hold|holds|holding)\b`)},
	{"pin / pinned", regexp.MustCompile(`(?i)\bpin(ned)?\b`)},
	{"stale", regexp.MustCompile(`(?i)\bstale\b`)},
	{"snapshot", regexp.MustCompile(`(?i)\bsnapshots?\b`)},
	{"prune", regexp.MustCompile(`(?i)\bprun(e|ed|es|ing)\b`)},
	{"retention", regexp.MustCompile(`(?i)\bretention\b`)},
	{"forget", regexp.MustCompile(`(?i)\bforget\b`)},
	{"verify", regexp.MustCompile(`(?i)\bverif(y|ies|ied|ying|ication)\b`)},
	{"fire drill", regexp.MustCompile(`(?i)fire[- ]?drill`)},
	{"restore check", regexp.MustCompile(`(?i)restore check`)},
	{"check (alone)", regexp.MustCompile(`(?i)\b(the|a|last|next|weekly|nightly|daily|this)\s+check([^-\w]|$)`)},
	{"purge", regexp.MustCompile(`(?i)\bpurg(e|ed|es|ing)\b`)},
	{"routing", regexp.MustCompile(`(?i)\brouting\b`)},
	{"managed", regexp.MustCompile(`(?i)\bmanaged\b`)},
	{"packs", regexp.MustCompile(`(?i)\bpacks?\b`)},
	{"tag", regexp.MustCompile(`(?i)\btags?\b`)},
	{"local staging", regexp.MustCompile(`(?i)local staging`)},
}

// jsStrings returns the string literals and template literals of a script as
// (line, text) pairs. A template's ${...} parts are replaced by \x01 and the
// strings inside them are returned on their own. Comments and regular
// expression literals are skipped.
type lit struct {
	line int
	tpl  bool
	text string
}

func jsStrings(src string) []lit {
	var out []lit
	line := 1
	var code func(i int, inBrace bool) int
	var template func(i int) int
	// regex literal: a "/" where an expression can start
	regexOK := func(i int) bool {
		j := i - 1
		for j >= 0 && (src[j] == ' ' || src[j] == '\t' || src[j] == '\n') {
			j--
		}
		if j < 0 {
			return true
		}
		if strings.ContainsRune("(,=:[!&|?{};+-*%<>~^", rune(src[j])) {
			return true
		}
		k := j
		for k >= 0 && (src[k] >= 'a' && src[k] <= 'z') {
			k--
		}
		switch src[k+1 : j+1] {
		case "return", "typeof", "case", "in", "of", "else", "do", "void", "delete", "throw", "new":
			return true
		}
		return false
	}
	template = func(i int) int { // i is just after the opening backtick
		var b strings.Builder
		start := line
		for i < len(src) {
			c := src[i]
			switch {
			case c == '\\' && i+1 < len(src):
				if src[i+1] == '\n' {
					line++
				}
				b.WriteByte(' ')
				i += 2
			case c == '`':
				out = append(out, lit{start, true, b.String()})
				return i + 1
			case c == '$' && i+1 < len(src) && src[i+1] == '{':
				b.WriteByte(1)
				i = code(i+2, true)
			default:
				if c == '\n' {
					line++
				}
				b.WriteByte(c)
				i++
			}
		}
		return i
	}
	code = func(i int, inBrace bool) int {
		depth := 0
		for i < len(src) {
			c := src[i]
			switch {
			case c == '\n':
				line++
				i++
			case c == '/' && i+1 < len(src) && src[i+1] == '/':
				for i < len(src) && src[i] != '\n' {
					i++
				}
			case c == '/' && i+1 < len(src) && src[i+1] == '*':
				i += 2
				for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
					if src[i] == '\n' {
						line++
					}
					i++
				}
				i += 2
			case c == '/' && regexOK(i):
				i++
				class := false
				for i < len(src) && src[i] != '\n' && (src[i] != '/' || class) {
					switch src[i] {
					case '\\':
						i++
					case '[':
						class = true
					case ']':
						class = false
					}
					i++
				}
				i++
			case c == '"' || c == '\'':
				q, start := c, line
				i++
				var b strings.Builder
				for i < len(src) && src[i] != q && src[i] != '\n' {
					if src[i] == '\\' && i+1 < len(src) {
						i++
					}
					b.WriteByte(src[i])
					i++
				}
				i++
				out = append(out, lit{start, false, b.String()})
			case c == '`':
				i = template(i + 1)
			case c == '{':
				depth++
				i++
			case c == '}':
				if inBrace && depth == 0 {
					return i + 1
				}
				depth--
				i++
			default:
				i++
			}
		}
		return i
	}
	code(0, false)
	return out
}

var (
	tagRe       = regexp.MustCompile(`(?s)<[a-zA-Z/!][^<>]*>`)
	visibleAttr = regexp.MustCompile(`(?i)\b(?:placeholder|title|aria-label|alt)="([^"]*)"`)
	techSpan    = regexp.MustCompile(`(?is)<(code|[a-z]+\s[^<>]*class="[^"]*\bmono\b[^"]*")[^<>]*>.*?</[a-z]+>`)
	scriptBlock = regexp.MustCompile(`(?is)<(script|style)\b.*?</(script|style)>|<!--.*?-->`)
)

// markupText is what a person reads of a piece of markup: its text and its
// visible attributes, without technical (code / mono) spans.
func markupText(m string) []string {
	m = techSpan.ReplaceAllString(m, " ")
	var out []string
	for _, a := range visibleAttr.FindAllStringSubmatch(m, -1) {
		out = append(out, a[1])
	}
	out = append(out, tagRe.ReplaceAllString(m, " "))
	return out
}

// plainStrings lists the visible strings of one file as "line: text".
func plainStrings(name, text string) [][2]string {
	var out [][2]string
	add := func(line int, s string) {
		s = strings.TrimSpace(strings.ReplaceAll(s, "\x01", " "))
		if s != "" {
			out = append(out, [2]string{strconv.Itoa(line), s})
		}
	}
	switch {
	case strings.HasSuffix(name, ".html"):
		for _, s := range markupText(scriptBlock.ReplaceAllString(text, " ")) {
			add(1, s)
		}
	case strings.HasSuffix(name, ".css"):
		for i, l := range strings.Split(text, "\n") {
			if m := regexp.MustCompile(`content:\s*"([^"]*)"`).FindStringSubmatch(l); m != nil {
				add(i+1, m[1])
			}
		}
	case strings.HasSuffix(name, ".js"):
		oneWord := regexp.MustCompile(`^\S+$`)
		for _, l := range jsStrings(text) {
			if l.tpl {
				for _, s := range markupText(l.text) {
					add(l.line, s)
				}
				continue
			}
			if oneWord.MatchString(l.text) && !(l.text[0] >= 'A' && l.text[0] <= 'Z') {
				continue // an identifier, field name, route, selector or event name
			}
			add(l.line, l.text)
		}
	}
	return out
}

// bannedIn reports the banned terms in s that are not an allowed fragment.
func bannedIn(words []Word, allowed map[string][]string, file, s string) []string {
	var found []string
	for _, w := range words {
		for _, loc := range w.Re.FindAllStringIndex(s, -1) {
			ok := false
			for _, frag := range allowed[file+"|"+w.Name] {
				i := strings.Index(s, frag)
				for i >= 0 {
					if loc[0] >= i && loc[1] <= i+len(frag) {
						ok = true
					}
					j := strings.Index(s[i+1:], frag)
					if j < 0 {
						break
					}
					i += 1 + j
				}
			}
			if !ok {
				found = append(found, w.Name)
				break
			}
		}
	}
	return found
}

// PlainWords: no banned term is visible in any file. allowed lists the visible
// uses that stay, with the reason: the key is file + "|" + term, the value the
// exact fragment that is allowed to match. extra adds terms for one page.
func PlainWords(t *testing.T, web fs.FS, allowed map[string][]string, extra ...Word) {
	words := append(append([]Word{}, BannedWords...), extra...)
	var bad []string
	for name, text := range Sources(t, web) {
		for _, p := range plainStrings(name, text) {
			for _, term := range bannedIn(words, allowed, name, p[1]) {
				bad = append(bad, name+":"+p[0]+": the term \""+term+"\" is visible in: "+strings.Join(strings.Fields(p[1]), " "))
			}
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Error(b)
	}
}
