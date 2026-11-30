package tui

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/nauski/hoard/internal/agent"
	"github.com/nauski/hoard/internal/agentapi"
)

// foldersTab edits this machine's own folders and skip rules. Nothing is sent
// before ctrl-s.
type foldersTab struct {
	paths, excludes []string
	base            *agent.Config // what the lists were loaded from
	loaded, dirty   bool
	home, want      string
	nodes           map[string]*node
	open            map[string]bool
	tree, side      list
	right           bool
	filter          string
}

type node struct {
	entries []agent.BrowseEntry
	err     string
}

type browseMsg struct {
	path string
	res  agent.BrowseResult
	err  error
}

type trow struct {
	path, name string
	depth      int
	note       string // a row that is not a folder: loading, or why it could not be read
}

type sideItem struct {
	skip, required bool
	val            string
}

func newFolders() foldersTab {
	return foldersTab{nodes: map[string]*node{}, open: map[string]bool{"/": true}}
}

func (f *foldersTab) browse(m *Model, path string) tea.Cmd {
	return m.call(15*time.Second, func(ctx context.Context, c *agentapi.Client) tea.Msg {
		r, err := c.Browse(ctx, path)
		return browseMsg{path, r, err}
	})
}

// start reads the root and the home folder, and opens the tree down to home.
func (f *foldersTab) start(m *Model) tea.Cmd { return tea.Batch(f.browse(m, "/"), f.browse(m, "")) }

func (f *foldersTab) browsed(m *Model, msg browseMsg) tea.Cmd {
	if msg.err != nil {
		if msg.path != "" {
			f.nodes[msg.path] = &node{err: agentapi.FailText(msg.err, "Could not read this folder", "")}
		}
		return nil
	}
	if msg.path != "" {
		f.nodes[msg.path] = &node{entries: msg.res.Entries}
		return f.seek()
	}
	// the home folder: open its parents so the tree starts there
	f.home, f.want = msg.res.Path, msg.res.Path
	f.open[msg.res.Path] = true
	f.nodes[msg.res.Path] = &node{entries: msg.res.Entries}
	var cmds []tea.Cmd
	for p := filepath.Dir(msg.res.Path); ; p = filepath.Dir(p) {
		if !f.open[p] || f.nodes[p] == nil {
			f.open[p] = true
			if f.nodes[p] == nil {
				cmds = append(cmds, f.browse(m, p))
			}
		}
		if p == "/" {
			break
		}
	}
	cmds = append(cmds, f.seek())
	return tea.Batch(cmds...)
}

// seek puts the cursor on the folder it was asked to show, once that row exists.
func (f *foldersTab) seek() tea.Cmd {
	if f.want == "" {
		return nil
	}
	for i, r := range f.rows() {
		if r.path == f.want {
			f.tree.cur, f.want = i, ""
		}
	}
	return nil
}

func (f *foldersTab) fromConfig(c *agent.Config) {
	if f.dirty {
		return
	}
	f.paths, f.excludes, f.loaded, f.base = slices.Clone(c.Paths), slices.Clone(c.Excludes), true, c
}

func (f *foldersTab) patch(p map[string]any) {
	p["paths"], p["excludes"] = nonNil(f.paths), nonNil(f.excludes)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (f *foldersTab) rows() []trow {
	out := []trow{{path: "/", name: "/"}}
	var walk func(p string, depth int)
	walk = func(p string, depth int) {
		n := f.nodes[p]
		switch {
		case n == nil:
			out = append(out, trow{depth: depth, note: "Loading…"})
			return
		case n.err != "":
			out = append(out, trow{depth: depth, note: n.err})
			return
		}
		for _, e := range n.entries {
			out = append(out, trow{path: e.Path, name: e.Name, depth: depth})
			if f.open[e.Path] {
				walk(e.Path, depth+1)
			}
		}
	}
	if f.open["/"] {
		walk("/", 1)
	}
	if f.filter == "" {
		return out
	}
	var kept []trow
	for _, r := range out {
		if r.note == "" && strings.Contains(strings.ToLower(r.name), strings.ToLower(f.filter)) {
			kept = append(kept, r)
		}
	}
	return kept
}

func within(p, dir string) bool {
	p, dir = strings.TrimRight(p, "/"), strings.TrimRight(dir, "/")
	return p == dir || strings.HasPrefix(p, dir+"/")
}

func (f *foldersTab) required(m *Model) (paths, excludes []string) {
	if mg := m.st.Managed(); mg != nil {
		return mg.Paths, mg.Excludes
	}
	return nil, nil
}

// mark says what a backup does with folder p.
func (f *foldersTab) mark(m *Model, p string) string {
	rp, rx := f.required(m)
	all := append(slices.Clone(f.paths), rp...)
	switch {
	case slices.Contains(f.paths, p):
		return sOK.Render("● backed up")
	case slices.Contains(rp, p):
		return sOK.Render("● chosen on the server")
	case slices.Contains(f.excludes, p) || slices.Contains(rx, p):
		return sWarn.Render("✕ skipped")
	}
	inside := false
	for _, a := range all {
		inside = inside || within(p, a)
	}
	if !inside {
		return ""
	}
	for _, x := range append(slices.Clone(f.excludes), rx...) {
		if strings.HasPrefix(x, "/") && within(p, x) {
			return sWarn.Render("✕ skipped with its folder")
		}
	}
	return sAccent.Render("· inside a backed-up folder")
}

func (f *foldersTab) sideItems(m *Model) []sideItem {
	rp, rx := f.required(m)
	var out []sideItem
	for _, p := range f.paths {
		out = append(out, sideItem{val: p})
	}
	for _, p := range rp {
		if !slices.Contains(f.paths, p) {
			out = append(out, sideItem{val: p, required: true})
		}
	}
	for _, x := range f.excludes {
		out = append(out, sideItem{skip: true, val: x})
	}
	for _, x := range rx {
		if !slices.Contains(f.excludes, x) {
			out = append(out, sideItem{skip: true, val: x, required: true})
		}
	}
	return out
}

func (f *foldersTab) change(m *Model, note string) {
	f.dirty = true
	m.note = note + " It is saved when you press ctrl-s."
}

func toggle(list []string, v string) ([]string, bool) {
	if slices.Contains(list, v) {
		return slices.DeleteFunc(list, func(x string) bool { return x == v }), false
	}
	return append(list, v), true
}

func (f *foldersTab) key(m *Model, k string) tea.Cmd {
	if !f.loaded {
		return nil
	}
	rows := f.rows()
	items := f.sideItems(m)
	var cur trow
	if f.tree.cur < len(rows) {
		cur = rows[f.tree.cur]
	}
	rp, rx := f.required(m)
	switch k {
	case "up", "k":
		if f.right {
			f.side.move(-1, len(items))
		} else {
			f.tree.move(-1, len(rows))
		}
	case "down", "j":
		if f.right {
			f.side.move(1, len(items))
		} else {
			f.tree.move(1, len(rows))
		}
	case "pgup", "pgdown":
		d := map[string]int{"pgup": -10, "pgdown": 10}[k]
		if f.right {
			f.side.move(d, len(items))
		} else {
			f.tree.move(d, len(rows))
		}
	case "f":
		f.right = !f.right
	case "right", "l", "enter":
		if f.right || cur.path == "" {
			return nil
		}
		if f.open[cur.path] {
			f.tree.move(1, len(rows))
			return nil
		}
		f.open[cur.path] = true
		if f.nodes[cur.path] == nil {
			return f.browse(m, cur.path)
		}
	case "left", "h":
		if f.right || cur.path == "" {
			return nil
		}
		if f.open[cur.path] && cur.path != "/" {
			f.open[cur.path] = false
			return nil
		}
		f.want = filepath.Dir(cur.path)
		return f.seek()
	case " ":
		if f.right || cur.path == "" {
			return nil
		}
		if slices.Contains(rp, cur.path) && !slices.Contains(f.paths, cur.path) {
			m.errLine = agentapi.Show(cur.path) + " is chosen on the server, so it cannot be changed here."
			return nil
		}
		var added bool
		f.paths, added = toggle(f.paths, cur.path)
		if added {
			f.change(m, "Added "+agentapi.Show(cur.path)+" to the folders to back up.")
		} else {
			f.change(m, "Removed "+agentapi.Show(cur.path)+" from the folders to back up; its existing backups stay.")
		}
	case "x":
		if f.right || cur.path == "" {
			return nil
		}
		inside := false
		for _, a := range append(slices.Clone(f.paths), rp...) {
			inside = inside || (within(cur.path, a) && cur.path != a)
		}
		if !inside && !slices.Contains(f.excludes, cur.path) {
			m.errLine = "x skips a folder inside a backed-up folder, and " + agentapi.Show(cur.path) + " is not inside one."
			return nil
		}
		if slices.Contains(rx, cur.path) && !slices.Contains(f.excludes, cur.path) {
			m.errLine = "The server sets this skip rule, so it cannot be changed here."
			return nil
		}
		var added bool
		f.excludes, added = toggle(f.excludes, cur.path)
		if added {
			f.change(m, "Skipping "+agentapi.Show(cur.path)+".")
		} else {
			f.change(m, "No longer skipping "+agentapi.Show(cur.path)+".")
		}
	case "d", "delete", "backspace":
		if !f.right || f.side.cur >= len(items) {
			return nil
		}
		it := items[f.side.cur]
		if it.required {
			m.errLine = agentapi.Show(it.val) + " is chosen on the server, so it cannot be removed here."
			return nil
		}
		if it.skip {
			f.excludes, _ = toggle(f.excludes, it.val)
			f.change(m, "Removed the skip rule "+agentapi.Show(it.val)+".")
		} else {
			f.paths, _ = toggle(f.paths, it.val)
			f.change(m, "Removed "+agentapi.Show(it.val)+" from the folders to back up; its existing backups stay.")
		}
	case "/":
		m.askInput("Show only folders whose name contains (leave empty to show all):", f.filter, "", false, func(m *Model, v string) tea.Cmd {
			f.filter = v
			f.tree = list{}
			return nil
		})
	case "esc":
		f.filter = ""
	case "a":
		m.askInput("Type a folder to back up (an absolute path, for example /home/me/Documents):", "", "", false, func(m *Model, v string) tea.Cmd {
			p, err := filepath.Abs(v)
			if v == "" || err != nil {
				m.errLine = "Type a folder first."
				return nil
			}
			if _, err := os.Stat(p); err != nil {
				m.errLine = agentapi.Show(p) + " does not exist on this machine. Nothing was added."
				return nil
			}
			if slices.Contains(f.paths, p) || slices.Contains(rp, p) {
				m.errLine = "That is already in the list."
				return nil
			}
			f.paths = append(f.paths, p)
			f.change(m, "Added "+agentapi.Show(p)+" to the folders to back up.")
			return nil
		})
	case "e":
		m.askInput("Type a skip rule. **/node_modules skips every folder called node_modules, *.tmp skips temporary files, /home/me/Downloads skips one folder:", "", "", false, func(m *Model, v string) tea.Cmd {
			if v == "" {
				m.errLine = "Type a rule first."
				return nil
			}
			if slices.Contains(f.excludes, v) {
				m.errLine = "That is already in the list."
				return nil
			}
			f.excludes = append(f.excludes, v)
			f.change(m, "Added the skip rule "+agentapi.Show(v)+".")
			return nil
		})
	case "ctrl+s":
		if !f.dirty {
			m.note = "Nothing to save."
			return nil
		}
		return m.saveAll(nil)
	case "R":
		f.dirty = false
		m.note = "Reading the settings again; changes not saved here are dropped."
		return m.loadConfig()
	}
	return nil
}

func (f *foldersTab) hints(m *Model) []string {
	var out []string
	if f.right {
		out = []string{"d", "remove", "f", "tree"}
	} else {
		out = []string{"→←", "open", "space", "back up", "x", "skip", "/", "filter", "f", "list"}
	}
	out = append(out, "a", "add", "e", "add rule", "R", "reload")
	if f.dirty {
		out = append(out, "ctrl-s", "save")
	}
	return out
}

func (f *foldersTab) view(m *Model, w, h int) string {
	if !f.loaded {
		return panel("Folders", sMuted.Render("Reading the settings…"), w, h, false)
	}
	lw := w / 2
	rw := w - lw
	lh := h - 3 // border and title
	rows := f.rows()
	from, to := f.tree.window(len(rows), lh)
	var b strings.Builder
	for i := from; i < to; i++ {
		r := rows[i]
		indent := strings.Repeat("  ", r.depth)
		if r.note != "" {
			b.WriteString(indent + sMuted.Render(r.note) + "\n")
			continue
		}
		arrow := "▸ "
		if f.open[r.path] {
			arrow = "▾ "
		}
		name := agentapi.Show(r.name)
		if f.filter != "" {
			name = agentapi.Show(r.path)
			indent, arrow = "", ""
		}
		text := indent + sMuted.Render(arrow) + sText.Render(name)
		if mk := f.mark(m, r.path); mk != "" {
			text += "  " + mk
		}
		b.WriteString(row(text, lw-4, !f.right && i == f.tree.cur) + "\n")
	}
	if len(rows) == 0 {
		b.WriteString(sMuted.Render("No folder name contains " + agentapi.Show(f.filter) + ". Press esc to show all."))
	}
	title := "This machine"
	if f.filter != "" {
		title += " · filter: " + agentapi.Show(f.filter)
	}
	left := panel(title, strings.TrimRight(b.String(), "\n"), lw, h, !f.right)

	items := f.sideItems(m)
	b.Reset()
	if len(items) == 0 {
		b.WriteString(sMuted.Render(wrap("No folders yet. Press space on a folder, or a to type one.", rw-4)))
	}
	sfrom, sto := f.side.window(len(items), lh)
	for i := sfrom; i < sto; i++ {
		it := items[i]
		kind := sOK.Render("backs up ")
		if it.skip {
			kind = sWarn.Render("skips    ")
		}
		text := kind + sText.Render(agentapi.Show(it.val))
		if it.required {
			text += sMuted.Render("  server")
		}
		b.WriteString(row(text, rw-4, f.right && i == f.side.cur) + "\n")
	}
	rt := "What is backed up"
	if f.dirty {
		rt += sWarn.Render("  • not saved")
	}
	right := panel(rt, strings.TrimRight(b.String(), "\n"), rw, h, f.right)
	return lipgloss.JoinHorizontal(lipgloss.Top, left, right)
}
