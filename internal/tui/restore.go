package tui

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/nauski/hoard/internal/agentapi"
	"github.com/nauski/hoard/internal/restic"
)

// restoreTab: the backups, the files of one, and a search across all. It reads
// and DELETES backups, so a delete is built once as a fixed record (the full id
// or the explicit "all", the exact path); the question and the request both
// come from that record, and nothing is called deleted until the list of
// backups shows it.
type restoreTab struct {
	level      int // 0 backups, 1 files of the open backup, 2 search results
	vl, fl, gl list
	open, dir  string // full id of the open backup, folder shown
	entries    []restic.LsEntry
	lsErr      string
	loading    bool
	token      int
	found      []restic.Found
	findQ      string
	finding    bool
	findErr    string
	working    map[string]bool // ids and paths being deleted
}

type (
	lsMsg struct {
		token   int
		entries []restic.LsEntry
		err     error
	}
	findMsg struct {
		found []restic.Found
		err   error
	}
	deleteOp struct {
		version  bool   // the whole backup
		id       string // full id; for a path from one backup, that backup
		all      bool   // a path from every backup
		path     string
		when     string
		isDir    bool
		snapshot string // short id, for the words
	}
	deletedMsg struct {
		op  deleteOp
		err error
	}
	goneMsg struct {
		op    deleteOp
		gone  bool
		snaps []restic.Snapshot
	}
)

var fullID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (m *Model) snap(id string) *restic.Snapshot {
	for i := range m.snaps {
		if m.snaps[i].ID == id {
			return &m.snaps[i]
		}
	}
	return nil
}

func (r *restoreTab) ls(m *Model, dir string) tea.Cmd {
	r.token++
	tok, id := r.token, r.open
	r.dir, r.loading, r.lsErr, r.entries, r.fl = dir, true, "", nil, list{}
	return m.call(2*time.Minute, func(ctx context.Context, c *agentapi.Client) tea.Msg {
		l, err := c.Ls(ctx, id, dir)
		return lsMsg{tok, l, err}
	})
}

// snapsChanged follows the open backup through a rewrite, or closes it when it is gone.
func (r *restoreTab) snapsChanged(m *Model) tea.Cmd {
	if r.open == "" || m.snap(r.open) != nil {
		return nil
	}
	for _, s := range m.snaps {
		if s.Original == r.open {
			r.open = s.ID
			return r.ls(m, r.dir)
		}
	}
	r.open, r.level = "", 0
	m.note = "The open backup is not in the list of backups any more. It may have been deleted; pick one from the list."
	return nil
}

func (r *restoreTab) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case lsMsg:
		if msg.token != r.token {
			return nil
		}
		r.loading = false
		if msg.err != nil {
			r.lsErr = agentapi.FailText(msg.err, "Could not list this folder", "The server may be busy; press R to try again.")
		}
		r.entries = msg.entries
	case findMsg:
		r.finding = false
		r.found, r.findErr = msg.found, ""
		if msg.err != nil {
			r.findErr = agentapi.FailText(msg.err, "The search failed", "The server may be off or busy.")
		}
	case deletedMsg:
		op, err := msg.op, msg.err
		st := agentapi.StatusOf(err)
		if err != nil && (st == 400 || st == 404 || st == 409 || (st == 502 && strings.HasPrefix(err.Error(), "no server URL"))) {
			delete(r.working, op.key())
			m.errLine = agentapi.FailText(err, "Could not delete it", "Nothing was deleted.")
			return nil
		}
		why := ""
		if err != nil {
			why = "The agent reported an error (" + agentapi.Show(err.Error()) + "), so it is not known whether the delete started. "
		}
		m.note = why + "Deleting " + op.what() + "… The list of backups is read again until it is gone."
		return r.follow(m, op)
	case goneMsg:
		delete(r.working, msg.op.key())
		if msg.snaps != nil {
			m.snaps = msg.snaps
		}
		op := msg.op
		switch {
		case !msg.gone:
			m.errLine = "Not confirmed: after 90 seconds " + op.what() + " is still there, or could not be read. The server may still be working, or the delete failed. Look at the server's Activity page, then try again if needed."
		case op.version:
			m.note = "The backup of " + op.when + " is deleted: the server no longer lists it."
		case op.all:
			m.note = "Deleted " + agentapi.Show(op.path) + " from every backup of this machine: none of them still has it."
		default:
			m.note = "Removed " + agentapi.Show(op.path) + " from the backup of " + op.when + ": that backup no longer has it. Other backups are not changed."
		}
		cmd := r.snapsChanged(m)
		if r.level == 1 && r.open != "" && cmd == nil {
			cmd = r.ls(m, r.dir)
		}
		return cmd
	}
	return nil
}

func (op deleteOp) key() string {
	if op.version {
		return op.id
	}
	return op.path
}

func (op deleteOp) what() string {
	if op.version {
		return "the backup of " + op.when
	}
	return agentapi.Show(op.path)
}

// follow reads the backups until the data shows the delete, for up to 90 seconds.
func (r *restoreTab) follow(m *Model, op deleteOp) tea.Cmd {
	return m.call(0, func(ctx context.Context, c *agentapi.Client) tea.Msg {
		var last []restic.Snapshot
		for i := 0; i < 30; i++ {
			time.Sleep(3 * time.Second)
			snaps, err := c.Snapshots(ctx)
			if err != nil {
				continue
			}
			last = snaps
			if gone(ctx, c, snaps, op) {
				return goneMsg{op, true, snaps}
			}
		}
		return goneMsg{op, false, last}
	})
}

// gone is true only when the data shows it: the backup is not listed, or no
// backup it was deleted from still has the path.
func gone(ctx context.Context, c *agentapi.Client, snaps []restic.Snapshot, op deleteOp) bool {
	isOrWas := func(s restic.Snapshot) bool { return s.ID == op.id || s.Original == op.id }
	if op.version {
		for _, s := range snaps {
			if isOrWas(s) {
				return false
			}
		}
		return true
	}
	n := 0
	for _, s := range snaps {
		if !op.all && !isOrWas(s) {
			continue
		}
		n++
		l, err := c.Ls(ctx, s.ID, path.Dir(op.path))
		if err != nil {
			return false
		}
		for _, e := range l {
			if e.Path == op.path {
				return false
			}
		}
	}
	return n > 0
}

func (r *restoreTab) key(m *Model, k string) tea.Cmd {
	switch k {
	case "/":
		m.askInput("Find a file in every backup. Type a file name or a pattern, for example report.pdf or *.jsonl:", r.findQ, "", false, func(m *Model, q string) tea.Cmd {
			if q == "" {
				m.errLine = "Type a file name or a pattern first."
				return nil
			}
			r.findQ, r.finding, r.found, r.findErr, r.level, r.gl = q, true, nil, "", 2, list{}
			return m.call(0, func(ctx context.Context, c *agentapi.Client) tea.Msg {
				f, err := c.Find(ctx, q)
				return findMsg{f, err}
			})
		})
		return nil
	case "R":
		if r.level == 1 && r.open != "" {
			return tea.Batch(m.loadSnaps(), r.ls(m, r.dir))
		}
		return m.loadSnaps()
	}
	switch r.level {
	case 0:
		return r.keyBackups(m, k)
	case 1:
		return r.keyFiles(m, k)
	}
	return r.keyFound(m, k)
}

func moveKey(l *list, k string, n int) bool {
	d := map[string]int{"up": -1, "k": -1, "down": 1, "j": 1, "pgup": -10, "pgdown": 10, "home": -1 << 30, "end": 1 << 30}[k]
	if d == 0 {
		return false
	}
	l.move(d, n)
	return true
}

func (r *restoreTab) keyBackups(m *Model, k string) tea.Cmd {
	if moveKey(&r.vl, k, len(m.snaps)) || r.vl.cur >= len(m.snaps) {
		return nil
	}
	s := m.snaps[r.vl.cur]
	if r.working[s.ID] {
		return nil
	}
	switch k {
	case "enter", "right", "l":
		r.open, r.level = s.ID, 1
		return r.ls(m, "/")
	case "r":
		r.askRestore(m, s, nil)
	case "D":
		op := deleteOp{version: true, id: s.ID, when: agentapi.FmtWhen(s.Time), snapshot: s.ShortID}
		m.askInput("Delete the whole backup of "+op.when+" ("+op.snapshot+") from this server and from every offsite storage? Other backups are not affected. This cannot be undone.\n\nType DELETE to confirm.",
			"", "DELETE", true, func(m *Model, _ string) tea.Cmd { return r.sendDelete(m, op) })
	}
	return nil
}

func (r *restoreTab) keyFiles(m *Model, k string) tea.Cmd {
	s := m.snap(r.open)
	if s == nil {
		r.level = 0
		return nil
	}
	back := func() tea.Cmd {
		if r.dir == "/" {
			r.level, r.open = 0, ""
			return nil
		}
		return r.ls(m, path.Dir(r.dir))
	}
	switch k {
	case "esc":
		r.level, r.open = 0, ""
		return nil
	case "left", "h", "backspace":
		return back()
	}
	if moveKey(&r.fl, k, len(r.entries)) || r.loading || r.fl.cur >= len(r.entries) {
		return nil
	}
	e := r.entries[r.fl.cur]
	if r.working[e.Path] {
		return nil
	}
	switch k {
	case "enter", "right", "l":
		if e.Type == "dir" {
			return r.ls(m, e.Path)
		}
	case "r":
		r.askRestore(m, *s, &e)
	case "D":
		base := deleteOp{id: s.ID, path: e.Path, when: agentapi.FmtWhen(s.Time), isDir: e.Type == "dir", snapshot: s.ShortID}
		what := agentapi.Show(e.Path)
		if base.isDir {
			what = "the folder " + what + " and everything in it"
		}
		confirm := func(op deleteOp, text string) func(m *Model) tea.Cmd {
			return func(m *Model) tea.Cmd {
				m.askInput(text+"\n\nType DELETE to confirm.", "", "DELETE", true, func(m *Model, _ string) tea.Cmd { return r.sendDelete(m, op) })
				return nil
			}
		}
		one, all := base, base
		all.all, all.id = true, ""
		m.askChoice("Delete "+what+" from which backups?", true,
			choice{"o", "this backup only (" + base.when + ")", confirm(one, "Delete "+what+" from the backup of "+base.when+" only? It is removed from that backup on this server and on every offsite storage that keeps a copy of it. It stays in the other backups. This cannot be undone.")},
			choice{"a", "all backups of this machine", confirm(all, "Delete "+what+" from ALL backups of this machine? It is removed from every backup, on this server and on every offsite storage, and the space is freed. This cannot be undone.")})
	}
	return nil
}

func (r *restoreTab) keyFound(m *Model, k string) tea.Cmd {
	if k == "esc" || k == "left" || k == "h" {
		r.level = 0
		if r.open != "" {
			r.level = 1
		}
		return nil
	}
	if moveKey(&r.gl, k, len(r.found)) || r.gl.cur >= len(r.found) {
		return nil
	}
	f := r.found[r.gl.cur]
	switch k {
	case "enter", "right", "l":
		for _, s := range m.snaps {
			if s.ID == f.LastID || strings.HasPrefix(s.ID, f.LastID) {
				r.open, r.level = s.ID, 1
				return r.ls(m, path.Dir(f.Path))
			}
		}
		m.errLine = "That backup is not in the list of backups. Press R to read the list again."
	case "r":
		p := f.Path
		m.askChoice("Restore the newest copy of "+agentapi.Show(p)+" next to where it was? It goes into a new folder named after it with “.restored-” and the time added. Nothing is overwritten.", false,
			choice{"y", "restore it", func(m *Model) tea.Cmd {
				return m.act(15*time.Second, "The agent started the restore of "+agentapi.Show(p)+", next to the original. Home shows how it goes.", "The restore was not started", "",
					func(ctx context.Context, c *agentapi.Client) error { return c.RestorePath(ctx, p) }, nil)
			}}, choice{"n", "no", func(m *Model) tea.Cmd { return nil }})
	}
	return nil
}

// sendDelete checks the record against what is listed and sends exactly it.
func (r *restoreTab) sendDelete(m *Model, op deleteOp) tea.Cmd {
	ok := strings.HasPrefix(op.path, "/") || op.version
	if !op.all && (!fullID.MatchString(op.id) || m.snap(op.id) == nil) {
		ok = false
	}
	if !ok {
		m.errLine = "This backup changed while the question was open. Nothing was deleted. Check the list and try again."
		return nil
	}
	r.working[op.key()] = true
	m.note = "Sending the delete of " + op.what() + "…"
	return m.call(2*time.Minute, func(ctx context.Context, c *agentapi.Client) tea.Msg {
		var err error
		switch {
		case op.version:
			err = c.DeleteBackup(ctx, op.id)
		case op.all:
			err = c.PurgeFromAll(ctx, op.path)
		default:
			err = c.PurgeFromBackup(ctx, op.path, op.id)
		}
		return deletedMsg{op, err}
	})
}

// restoreTarget checks a typed folder to restore into and returns it cleaned.
// originals are where the restored files came from: a target that is one of
// them or holds one of them could land on the originals, which only "over the
// original" may do, behind OVERWRITE.
func restoreTarget(t string, originals []string) (string, string) {
	switch {
	case t == "":
		return "", "Type the folder to restore into."
	case strings.ContainsAny(t, "\x00\n"):
		return "", "The folder contains a line break or a NUL character."
	case !strings.HasPrefix(t, "/"):
		return "", "The folder must be an absolute path, starting with /."
	}
	t = filepath.Clean(t)
	if t == "/" {
		return "", "The folder cannot be / (use over the original to put files back where they were)."
	}
	for _, o := range originals {
		if within(o, t) {
			return "", "The folder cannot be " + agentapi.Show(t) + ": it holds the original files (use over the original to put them back where they were)."
		}
	}
	return t, ""
}

// askRestore offers the ways to restore a backup (e == nil) or one entry of it.
func (r *restoreTab) askRestore(m *Model, s restic.Snapshot, e *restic.LsEntry) {
	id, when := s.ID, agentapi.FmtWhen(s.Time)
	p, what := "", "the backup of "+when
	where := "the folders it backed up"
	if len(s.Paths) > 0 {
		where = agentapi.Show(strings.Join(s.Paths, ", "))
	}
	if e != nil {
		p, what, where = e.Path, agentapi.Show(e.Path)+" from the backup of "+when, agentapi.Show(e.Path)
	}
	send := func(m *Model, req agentapi.RestoreRequest, how string) tea.Cmd {
		return m.act(15*time.Second, "The agent started the restore ("+how+"). Home shows how it goes.", "The restore was not started", "",
			func(ctx context.Context, c *agentapi.Client) error { return c.Restore(ctx, req) }, nil)
	}
	var cs []choice
	if e != nil {
		cs = append(cs, choice{"c", "next to the original, as a copy", func(m *Model) tea.Cmd {
			req, to := agentapi.Beside(id, p, e.Type == "dir", time.Now())
			return send(m, req, "into "+agentapi.Show(to)+", nothing is overwritten")
		}})
	}
	cs = append(cs,
		choice{"f", "into a folder you type", func(m *Model) tea.Cmd {
			m.askInput("Restore "+what+" into which folder? It goes below that folder in its original folder structure. Files with the same name inside it are replaced; nothing outside it is touched.", "", "", false,
				func(m *Model, typed string) tea.Cmd {
					originals := s.Paths
					if p != "" {
						originals = []string{p}
					}
					t, bad := restoreTarget(typed, originals)
					if bad != "" {
						m.errLine = bad + " Nothing was restored."
						return nil
					}
					return send(m, agentapi.RestoreRequest{ID: id, Path: p, Target: t, Mode: "folder"}, "into "+agentapi.Show(t))
				})
			return nil
		}},
		choice{"o", "over the original", func(m *Model) tea.Cmd {
			m.askInput(fmt.Sprintf("Restore %s in place? This OVERWRITES the files in %s on this machine that differ from that backup; they become what they were in that backup. Files that are not in the backup are left alone. This cannot be undone.\n\nType OVERWRITE to confirm.", what, where),
				"", "OVERWRITE", true, func(m *Model, _ string) tea.Cmd {
					return send(m, agentapi.RestoreRequest{ID: id, Path: p, Mode: "inplace"}, "in place, from the backup of "+when)
				})
			return nil
		}})
	m.askChoice("Restore "+what+": where should it go?", false, cs...)
}

func (r *restoreTab) hints(m *Model) []string {
	switch r.level {
	case 0:
		return []string{"enter", "open", "r", "restore", "D", "delete backup", "/", "find", "R", "reload"}
	case 1:
		return []string{"enter", "open", "←", "up", "r", "restore", "D", "delete", "/", "find", "esc", "backups"}
	}
	return []string{"enter", "open its backup", "r", "restore beside", "esc", "back"}
}

func (r *restoreTab) view(m *Model, w, h int) string {
	lh := h - 3
	var b strings.Builder
	var title string
	line := func(text string, selected bool) { b.WriteString(row(text, w-4, selected) + "\n") }
	switch r.level {
	case 0:
		title = "Backups of this machine"
		switch {
		case m.snaps == nil && m.snapsErr == "":
			b.WriteString(sMuted.Render("Loading the backups…"))
		case m.snaps == nil:
			b.WriteString(sBad.Render(wrap("The backups could not be listed: "+agentapi.Show(m.snapsErr)+". The server may be off or busy. Press R to try again.", w-4)))
		case len(m.snaps) == 0:
			b.WriteString(sMuted.Render("There is no backup of this machine on the server yet. Press b on Home to make one."))
		default:
			title += " · " + agentapi.Plural(len(m.snaps), "backup", "backups")
			from, to := r.vl.window(len(m.snaps), lh)
			for i := from; i < to; i++ {
				s := m.snaps[i]
				info := "size not recorded"
				if sm := s.Summary; sm != nil {
					info = agentapi.Plural(sm.TotalFilesProcessed, "file", "files") + " · " + agentapi.FmtBytes(sm.TotalBytesProcessed) + " · +" + agentapi.FmtBytes(sm.DataAdded) + " new"
				}
				text := sBold.Render(fmt.Sprintf("%-18s", agentapi.FmtWhen(s.Time))) + sMuted.Render(s.ShortID) + "  " + sText.Render(info)
				for _, t := range s.Tags {
					if t == "pin" || t == "hold" {
						text += sAccent.Render("  kept")
						break
					}
				}
				if r.working[s.ID] {
					text += sWarn.Render("  Deleting…")
				}
				line(text, i == r.vl.cur)
			}
		}
	case 1:
		s := m.snap(r.open)
		if s == nil {
			return panel("Files", sMuted.Render("Loading…"), w, h, true)
		}
		title = "Backup of " + agentapi.FmtWhen(s.Time) + " · " + agentapi.Show(r.dir)
		switch {
		case r.loading:
			b.WriteString(sMuted.Render("Loading this folder…"))
		case r.lsErr != "":
			b.WriteString(sBad.Render(wrap(r.lsErr, w-4)))
		case len(r.entries) == 0:
			b.WriteString(sMuted.Render("This folder is empty."))
		default:
			from, to := r.fl.window(len(r.entries), lh)
			for i := from; i < to; i++ {
				e := r.entries[i]
				var text string
				if e.Type == "dir" {
					text = sAccent.Render(agentapi.Show(e.Name)+"/") + sMuted.Render("  folder")
				} else {
					text = sText.Render(agentapi.Show(e.Name)) + sMuted.Render("  "+agentapi.FmtBytes(e.Size)+" · "+agentapi.FmtWhen(e.MTime))
				}
				if r.working[e.Path] {
					text += sWarn.Render("  Deleting…")
				}
				line(text, i == r.fl.cur)
			}
		}
	default:
		title = "Find: " + agentapi.Show(r.findQ)
		switch {
		case r.finding:
			b.WriteString(sMuted.Render("Searching every backup (this can take minutes on a large backup)…"))
		case r.findErr != "":
			b.WriteString(sBad.Render(wrap(r.findErr, w-4)))
		case len(r.found) == 0:
			b.WriteString(sMuted.Render("No file called " + agentapi.Show(r.findQ) + " in any backup of this machine."))
		default:
			from, to := r.gl.window(len(r.found), lh)
			for i := from; i < to; i++ {
				f := r.found[i]
				state := sOK.Render("still there")
				if f.GoneTime != nil {
					state = sWarn.Render("missing since " + agentapi.FmtWhen(*f.GoneTime))
				}
				p := agentapi.Show(f.Path)
				if f.Type == "dir" {
					p += "/"
				}
				line(sText.Render(p)+"  "+state+sMuted.Render(" · in "+agentapi.Plural(f.Versions, "backup", "backups")+", last in the backup of "+agentapi.FmtWhen(f.LastTime)), i == r.gl.cur)
			}
		}
	}
	return panel(title, strings.TrimRight(b.String(), "\n"), w, h, true)
}
