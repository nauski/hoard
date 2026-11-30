package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// The palette of the web pages (cmd/hoard-agent/web/app.css).
var (
	cLine   = lipgloss.Color("#2a3540")
	cText   = lipgloss.Color("#e6edf3")
	cMuted  = lipgloss.Color("#9fb0c0")
	cAccent = lipgloss.Color("#4fd1c5")
	cAccFg  = lipgloss.Color("#06201d")
	cOK     = lipgloss.Color("#5bd68a")
	cWarn   = lipgloss.Color("#f2b84b")
	cBad    = lipgloss.Color("#f0716a")
	cSelBg  = lipgloss.Color("#1e2730")
)

var (
	sText   = lipgloss.NewStyle().Foreground(cText)
	sBold   = lipgloss.NewStyle().Foreground(cText).Bold(true)
	sMuted  = lipgloss.NewStyle().Foreground(cMuted)
	sAccent = lipgloss.NewStyle().Foreground(cAccent)
	sOK     = lipgloss.NewStyle().Foreground(cOK)
	sWarn   = lipgloss.NewStyle().Foreground(cWarn)
	sBad    = lipgloss.NewStyle().Foreground(cBad)
	sTitle  = lipgloss.NewStyle().Foreground(cAccent).Bold(true)
	sSel    = lipgloss.NewStyle().Background(cSelBg).Foreground(cText).Bold(true)
	sTabOn  = lipgloss.NewStyle().Background(cAccent).Foreground(cAccFg).Bold(true).Padding(0, 1)
	sTabOff = lipgloss.NewStyle().Foreground(cMuted).Padding(0, 1)
	sBrand  = lipgloss.NewStyle().Foreground(cAccent).Bold(true).Padding(0, 1)
	sKey    = lipgloss.NewStyle().Foreground(cAccent).Bold(true)
	sHint   = lipgloss.NewStyle().Foreground(cMuted)
)

var dotStyle = map[string]lipgloss.Style{"ok": sOK, "warn": sWarn, "bad": sBad, "run": sAccent, "idle": sMuted}

func dot(state string) string { return dotStyle[state].Render("●") }

// panel draws content in a rounded box of exactly w x h cells.
func panel(title, content string, w, h int, focused bool) string {
	border := cLine
	if focused {
		border = cAccent
	}
	body := content
	if title != "" {
		body = sTitle.Render(title) + "\n" + content
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).
		Padding(0, 1).Width(w - 2).Height(h - 2).MaxHeight(h).
		Render(clip(body, w-4, h-2))
}

// dangerBox is a question about something that cannot be undone.
func dangerBox(content string, w int, danger bool) string {
	border := cWarn
	if danger {
		border = cBad
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).
		Padding(1, 2).Width(w).Render(content)
}

// clip cuts every line to w cells and the text to h lines.
func clip(s string, w, h int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, w, "…")
	}
	return strings.Join(lines, "\n")
}

// wrap breaks plain text to width w.
func wrap(s string, w int) string { return lipgloss.NewStyle().Width(w).Render(s) }

// bar is a progress bar of w cells; pct < 0 when not known.
func bar(pct float64, w int, paused bool) string {
	if pct < 0 {
		return sMuted.Render(strings.Repeat("░", w))
	}
	n := int(pct * float64(w))
	n = max(0, min(w, n))
	fill := sAccent
	if paused {
		fill = sWarn
	}
	return fill.Render(strings.Repeat("█", n)) + lipgloss.NewStyle().Foreground(cLine).Render(strings.Repeat("░", w-n))
}

// keyHints renders "key label" pairs for the bottom line.
func keyHints(pairs ...string) string {
	var out []string
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, sKey.Render(pairs[i])+" "+sHint.Render(pairs[i+1]))
	}
	return strings.Join(out, sHint.Render("  ·  "))
}

// list keeps a cursor and the first visible row of a scrolled list.
type list struct{ cur, top int }

func (l *list) move(d, n int) {
	l.cur = max(0, min(n-1, l.cur+d))
}

// window returns the rows [from, to) to draw in h lines, keeping the cursor visible.
func (l *list) window(n, h int) (int, int) {
	if l.cur >= n {
		l.cur = max(0, n-1)
	}
	if l.cur < l.top {
		l.top = l.cur
	}
	if l.cur >= l.top+h {
		l.top = l.cur - h + 1
	}
	l.top = max(0, min(l.top, n-h))
	return l.top, min(n, l.top+h)
}

// row draws one list row, highlighted when selected.
func row(s string, w int, selected bool) string {
	s = ansi.Truncate(s, w, "…")
	if selected {
		return sSel.Width(w).Render(ansi.Strip(s))
	}
	return s
}
