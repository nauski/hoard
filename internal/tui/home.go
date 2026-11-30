package tui

import (
	"context"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/nauski/hoard/internal/agentapi"
)

type homeTab struct {
	everyLine bool // show unchanged files too
}

func (h *homeTab) key(m *Model, k string) tea.Cmd {
	if m.st == nil {
		return nil
	}
	live := m.st.Live
	switch k {
	case "b":
		if live.Running {
			m.errLine = "A " + kindWord(live.Kind) + " is running, so a new backup cannot start. You can start one when it has finished."
			return nil
		}
		m.note = "Starting the backup…"
		return m.act(15*time.Second, "The agent started the backup. It shows here within a few seconds.", "The backup was not started", "",
			func(ctx context.Context, c *agentapi.Client) error { return c.Backup(ctx) }, nil)
	case "p":
		if !live.Running || live.Kind == "restore" {
			return nil
		}
		action, ok := "pause", "Paused. The backup continues when you resume it."
		if live.Paused {
			action, ok = "resume", "Resumed."
		}
		return m.act(15*time.Second, ok, "Not done", "", func(ctx context.Context, c *agentapi.Client) error { return c.Control(ctx, action) }, nil)
	case "s":
		if !live.Running {
			return nil
		}
		q := "Stop this backup? What was already sent stays on the server; the next backup continues from there."
		if live.Kind == "restore" {
			q = "Stop this restore? It stops where it is; the files already written stay."
		}
		m.askChoice(q, true, choice{"y", "stop it", func(m *Model) tea.Cmd {
			return m.act(15*time.Second, "Stop requested. It ends within a few seconds.", "Not stopped", "",
				func(ctx context.Context, c *agentapi.Client) error { return c.Control(ctx, "cancel") }, nil)
		}}, choice{"n", "keep it running", func(m *Model) tea.Cmd { return nil }})
	case "v":
		h.everyLine = !h.everyLine
	}
	return nil
}

func kindWord(k string) string {
	if k == "restore" {
		return "restore"
	}
	return "backup"
}

func (h *homeTab) hints(m *Model) []string {
	if m.running() {
		out := []string{"s", "stop"}
		if m.st.Live.Kind != "restore" {
			if m.st.Live.Paused {
				out = append([]string{"p", "resume"}, out...)
			} else {
				out = append([]string{"p", "pause"}, out...)
			}
			if h.everyLine {
				out = append(out, "v", "only new and changed")
			} else {
				out = append(out, "v", "every line")
			}
		}
		return out
	}
	return []string{"b", "back up now"}
}

func (h *homeTab) view(m *Model, w, ht int) string {
	st := m.st
	text, state := agentapi.Headline(st, m.snaps, m.snapsErr)
	head := dot(state) + " " + sBold.Render(text) + "\n" + sMuted.Render(wrap(agentapi.Lead(st), w-2))
	hh := lipgloss.Height(head) + 1
	if st.Live.Running {
		return head + "\n\n" + h.runView(m, w, ht-hh-1)
	}
	var parts []string
	parts = append(parts, h.lastView(m, w))
	if ps := agentapi.Problems(st, m.snaps, m.snapsErr); len(ps) > 0 {
		var b strings.Builder
		for i, p := range ps {
			if i > 0 {
				b.WriteString("\n")
			}
			b.WriteString(sBad.Render("● ") + wrap(p.Text, w-8) + "\n" + sMuted.Render("  Next step: ") + wrap(p.Next, w-19) + "\n")
		}
		parts = append(parts, lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cBad).Padding(0, 1).Width(w-2).Render(sTitle.Render("Needs you")+"\n"+strings.TrimRight(b.String(), "\n")))
	}
	used := st.Used()
	var b strings.Builder
	req := map[string]bool{}
	if mg := st.Managed(); mg != nil {
		for _, p := range mg.Paths {
			req[p] = true
		}
	}
	for _, p := range used.Paths {
		b.WriteString("  " + agentapi.Show(p))
		if req[p] {
			b.WriteString(sMuted.Render("  chosen on the server"))
		}
		b.WriteString("\n")
	}
	if len(used.Paths) == 0 {
		b.WriteString(sMuted.Render("  No folders are chosen. Add them on the Folders tab.\n"))
	}
	b.WriteString(sMuted.Render("  " + agentapi.Plural(len(used.Excludes), "skip rule", "skip rules") + " leave files out. Everything outside these folders is not backed up."))
	rest := ht - hh
	for _, p := range parts {
		rest -= lipgloss.Height(p)
	}
	if rest >= 4 {
		parts = append(parts, panel("What is backed up", b.String(), w, min(rest, len(used.Paths)+4), false))
	}
	return head + "\n\n" + strings.Join(parts, "\n")
}

func (h *homeTab) lastView(m *Model, w int) string {
	st := m.st
	lr := st.LastBackup()
	var lines []string
	switch {
	case lr != nil:
		state, words := "ok", "Finished without problems"
		sm := lr.Summary
		warn := 0
		if sm != nil {
			warn = max(sm.WarningCount, len(lr.Warnings))
		}
		switch {
		case agentapi.Stopped(lr):
			state, words = "warn", "Stopped before it finished"
		case !lr.OK:
			state, words = "bad", "Failed"
		case warn > 0:
			state, words = "warn", "Finished, but "+agentapi.Plural(warn, "file", "files")+" could not be read"
		}
		lines = append(lines, dot(state)+" "+sBold.Render(words))
		facts := []string{"Finished " + agentapi.FmtWhen(lr.EndedAt)}
		if lr.EndedAt.After(lr.StartedAt) {
			facts = append(facts, "took "+agentapi.FmtDur(int(lr.EndedAt.Sub(lr.StartedAt).Seconds())))
		}
		if lr.OK && sm != nil {
			facts = append(facts, agentapi.Plural(sm.TotalFiles, "file", "files"), agentapi.FmtBytes(sm.TotalBytes),
				agentapi.FmtNum(sm.FilesNew)+" new files", agentapi.FmtBytes(sm.DataAddedPacked)+" new data stored")
		}
		lines = append(lines, sText.Render(strings.Join(facts, " · ")))
		if !lr.OK && !agentapi.Stopped(lr) {
			msg := agentapi.ResticMessage(lr.Message)
			if msg == "" {
				msg = lr.Message
			}
			lines = append(lines, sBad.Render(wrap(agentapi.WhyFailed(lr.Message)+" The error it reported: "+agentapi.Show(msg), w-4)))
		}
		if agentapi.Stopped(lr) {
			lines = append(lines, sMuted.Render(wrap("You stopped this backup. What was already sent stays on the server; the next backup continues from there.", w-4)))
		}
	case len(m.snaps) > 0:
		s := m.snaps[0]
		line := "Made " + agentapi.FmtWhen(s.Time)
		if s.Summary != nil {
			line += " · " + agentapi.Plural(s.Summary.TotalFilesProcessed, "file", "files") + " · " + agentapi.FmtBytes(s.Summary.TotalBytesProcessed)
		}
		lines = append(lines, dot("ok")+" "+sBold.Render("Finished"), line,
			sMuted.Render(wrap("This is the newest backup on the server. This agent has not run one since it started, so there is no more detail.", w-4)))
	case m.snaps != nil:
		lines = append(lines, sMuted.Render("There is no backup of this machine on the server yet. Press b to make the first one."))
	case m.snapsErr != "":
		lines = append(lines, sMuted.Render(wrap("The list of backups could not be read, so the last backup is not known.", w-4)))
	default:
		lines = append(lines, sMuted.Render("Loading…"))
	}
	if lr := st.LastRun; lr.Kind == "restore" {
		word := "Finished"
		if !lr.OK {
			word = "Failed"
		}
		lines = append(lines, "", sTitle.Render("Last restore"), wrap(word+" "+agentapi.FmtWhen(lr.EndedAt)+": "+agentapi.Show(lr.Message), w-4))
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cLine).Padding(0, 1).Width(w - 2).
		Render(sTitle.Render("Last backup") + "\n" + strings.Join(lines, "\n"))
}

func (h *homeTab) runView(m *Model, w, ht int) string {
	live := m.st.Live
	p := live.Progress
	title := "Backing up now: sending what changed to the server"
	if live.Kind == "restore" {
		title = "Restoring files now: writing the files you asked for"
	}
	if live.Paused {
		title += " (paused)"
	}
	pct := -1.0
	var stats []string
	if p != nil {
		pct = p.PercentDone
		if p.SecondsRemaining > 0 {
			stats = append(stats, "about "+agentapi.FmtDur(p.SecondsRemaining)+" left")
		}
		files := agentapi.FmtNum(p.FilesDone)
		if p.TotalFiles > 0 {
			files += " of " + agentapi.FmtNum(p.TotalFiles)
		}
		stats = append(stats, files+" files read")
		b := agentapi.FmtBytes(p.BytesDone)
		if p.TotalBytes > 0 {
			b += " of " + agentapi.FmtBytes(p.TotalBytes)
		}
		stats = append(stats, b+" read")
		if p.SecondsElapsed >= 5 && p.BytesDone > 0 {
			stats = append(stats, agentapi.FmtBytes(p.BytesDone/uint64(p.SecondsElapsed))+"/s")
		}
		stats = append(stats, agentapi.Plural(p.ErrorCount, "file", "files")+" it could not read")
		if p.SecondsElapsed > 0 {
			stats = append(stats, "running for "+agentapi.FmtDur(p.SecondsElapsed))
		}
	}
	pctWord := "—"
	if pct >= 0 {
		pctWord = strconv.Itoa(int(pct*100+0.5)) + "%"
	}
	prog := sTitle.Render(title) + "\n" + bar(pct, w-12, live.Paused) + " " + sBold.Render(pctWord) + "\n" + sText.Render(wrap(strings.Join(stats, " · "), w-4))
	progBox := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cAccent).Padding(0, 1).Width(w - 2).Render(prog)

	// the stream of file paths
	sh := ht - lipgloss.Height(progBox)
	if sh < 3 {
		return progBox
	}
	var lines []string
	for _, l := range live.Activity {
		if s, ok := h.streamLine(l, live.Kind == "restore"); ok {
			lines = append(lines, s)
		}
	}
	if p != nil {
		for i, f := range p.CurrentFiles {
			if i == 10 {
				break
			}
			lines = append(lines, sAccent.Render("reading   ")+agentapi.Show(f))
		}
	}
	if len(lines) == 0 {
		lines = []string{sMuted.Render("Waiting for the first files…")}
	}
	if n := sh - 3; len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	label := "What it is reading right now (only new and changed files)"
	if h.everyLine || live.Kind == "restore" {
		label = "What it is reading right now"
	}
	return progBox + "\n" + panel(label, strings.Join(lines, "\n"), w, sh, false)
}

// streamLine colours one activity line; ok is false when it is filtered out.
func (h *homeTab) streamLine(l string, restore bool) (string, bool) {
	for _, a := range []string{"new", "changed", "error", "unchanged", "unmodified"} {
		if !strings.HasPrefix(l, a+" ") {
			continue
		}
		rest := agentapi.Show(strings.TrimLeft(l[len(a):], " "))
		switch a {
		case "new":
			return sOK.Render("new       ") + rest, true
		case "changed":
			return sWarn.Render("changed   ") + rest, true
		case "error":
			return sBad.Render("error     ") + rest, true
		}
		if !h.everyLine && !restore {
			return "", false
		}
		return sMuted.Render(a+strings.Repeat(" ", max(1, 10-len(a)))) + rest, true
	}
	if strings.HasPrefix(l, "—") {
		return sMuted.Render(agentapi.Show(l)), true
	}
	if !h.everyLine && !restore {
		return "", false
	}
	return sMuted.Render(agentapi.Show(l)), true
}
