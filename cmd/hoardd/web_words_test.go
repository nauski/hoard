package main

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The plain-words rule: internal terms never reach what a person reads.
//
// What counts as "visible" is decided without a JS parser:
//   - in a script, the text of string literals and of template literals (their
//     markup: text between tags and the placeholder/title/aria-label/alt values),
//     never comments, regular expressions, identifiers or property names;
//   - a string literal without a space counts only when it starts with a capital
//     letter (a one-word label such as "Pause"); lower-case one-word strings are
//     identifiers, field names, routes, selectors and event names;
//   - text inside <code> or an element with class "mono" is technical on purpose
//     (HOARD_SOURCE_ROOT, hoard-agent manage on, an error text) and is skipped;
//   - in index.html the markup outside <script>/<style>; in app.css the strings
//     of "content:".

type word struct {
	name string
	re   *regexp.Regexp
}

var bannedWords = []word{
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

// wordsAllowed lists the visible uses that stay, with the reason. The key is
// file + "|" + term; the value is the exact fragment that is allowed to match.
var wordsAllowed = map[string][]string{
	// The button the spec names for a lock a crashed job left behind; "lock" is
	// the plain word, "stale" says that nothing is running.
	"js/machines.js|stale": {"Clear the stale lock", "stale lock"},
	"js/folders.js|stale":  {"Clear the stale lock", "stale lock"},
	// TODO: reword in restore.js ("that keeps a copy of it") and delete this entry;
	// the file was being edited by someone else when this rule was added.
	"js/restore.js|held / hold": {"that holds a copy of it"},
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
func bannedIn(file, s string) []string {
	var found []string
	for _, w := range bannedWords {
		for _, loc := range w.re.FindAllStringIndex(s, -1) {
			ok := false
			for _, frag := range wordsAllowed[file+"|"+w.name] {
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
				found = append(found, w.name)
				break
			}
		}
	}
	return found
}

func TestDashboardUsesPlainWords(t *testing.T) {
	var bad []string
	for name, text := range webSources(t) {
		for _, p := range plainStrings(name, text) {
			for _, term := range bannedIn(name, p[1]) {
				bad = append(bad, name+":"+p[0]+": the term \""+term+"\" is visible in: "+strings.Join(strings.Fields(p[1]), " "))
			}
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Error(b)
	}
}

// The rule must not trip on identifiers, field names or comments, and must
// catch the same words in a string, in markup text and in an attribute.
func TestPlainWordsCheckerSeesWhatIsVisible(t *testing.T) {
	js := "// the snapshot is held\n" +
		"const a = s.snapshot_id + x.hot + d.held;\n" +
		"const re = /snapshot 'x'/; const ok = \"/api/snapshots\";\n" +
		"const f = \"Back up now\"; /* prune */\n" +
		"const g = html`<p>Backed up. <span class=\"mono\">restic snapshots</span> <code>hold</code></p>`;\n"
	visible := func(src string) string {
		var all []string
		for _, p := range plainStrings("x.js", src) {
			all = append(all, p[1])
		}
		return strings.Join(all, " | ")
	}
	if v := visible(js); len(bannedIn("x.js", v)) != 0 {
		t.Errorf("identifiers, comments or code spans were taken as visible text: %s", v)
	}
	for _, c := range []struct{ src, term string }{
		{"const a = \"A snapshot of the laptop\";", "snapshot"},
		{"const a = html`<p>The backup is held until you decide.</p>`;", "held / hold"},
		{"const a = html`<input placeholder=\"hot repository\">`;", "hot"},
		{"const a = html`<p>${x} mirroring now</p>`;", "mirror"},
		{"const a = html`<p>${html`nested`} the stale rule</p>`;", "stale"},
		{"const a = \"Snapshots\";", "snapshot"},
	} {
		got := bannedIn("x.js", visible(c.src))
		if len(got) != 1 || got[0] != c.term {
			t.Errorf("%s: found %v, want [%s]", c.src, got, c.term)
		}
	}
}
