package webcheck

import (
	"regexp"
	"strings"
	"testing"
)

// The namespace attribute an SVG file needs is the one URL that may appear, in favicon.svg only.
func TestSVGNamespaceIsTheOnlyAllowedURL(t *testing.T) {
	re := regexp.MustCompile(AbsoluteURL)
	ns := "<svg " + SvgNS + " " + `viewBox="0 0 1 1"></svg>`
	if got := Hits(map[string]string{"favicon.svg": ns}, re, SvgNamespaceOnly); len(got) != 0 {
		t.Errorf("the namespace attribute must be allowed in favicon.svg: %v", got)
	}
	for name, text := range map[string]string{
		"favicon.svg": "<svg " + SvgNS + ` x="` + "http:/" + `/example.org/a"></svg>`,
		"other.svg":   ns,
		"js/core.js":  ns,
	} {
		if got := Hits(map[string]string{name: text}, re, SvgNamespaceOnly); len(got) == 0 {
			t.Errorf("%s: another URL, or the namespace elsewhere, must still fail", name)
		}
	}
}

// The plain-words rule must not trip on identifiers, field names or comments, and must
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
	if v := visible(js); len(bannedIn(BannedWords, nil, "x.js", v)) != 0 {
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
		got := bannedIn(BannedWords, nil, "x.js", visible(c.src))
		if len(got) != 1 || got[0] != c.term {
			t.Errorf("%s: found %v, want [%s]", c.src, got, c.term)
		}
	}
}
