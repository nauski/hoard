// Package tui is the full-screen terminal UI of `hoard`: Home, Folders,
// Restore and Settings, a client of the running agent like the web page.
package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/nauski/hoard/internal/agent"
	"github.com/nauski/hoard/internal/agentapi"
	"github.com/nauski/hoard/internal/restic"
)

// Run opens the terminal UI on the agent at base.
func Run(base string) error {
	_, err := tea.NewProgram(New(agentapi.New(base)), tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	return err
}

var tabNames = []string{"Home", "Folders", "Restore", "Settings"}

const (
	tabHome = iota
	tabFolders
	tabRestore
	tabSettings
)

// Model is the whole UI. Tabs keep their own state and share the agent's status.
type Model struct {
	c    *agentapi.Client
	w, h int
	tab  int

	st           *agentapi.Status
	stErr        string
	snaps        []restic.Snapshot // nil while not known
	snapsErr     string
	snapsLoading bool
	wasRunning   bool
	idleTicks    int

	errLine string // red: what failed and the next step
	note    string // what just happened
	ask     *prompt
	help    bool

	home homeTab
	fold foldersTab
	rest restoreTab
	set  settingsTab
}

// New returns the UI for client c.
func New(c *agentapi.Client) *Model {
	return &Model{c: c, w: 80, h: 24, fold: newFolders(), rest: restoreTab{working: map[string]bool{}}}
}

// ---------- messages ----------

type (
	statusMsg struct {
		st  *agentapi.Status
		err error
	}
	snapsMsg struct {
		snaps []restic.Snapshot
		err   error
	}
	tickMsg struct{}
	// doneMsg is the end of an action: ok is said when err is nil, else lead
	// and the error are. then runs after either.
	doneMsg struct {
		ok, lead, tail string
		err            error
		then           func(m *Model) tea.Cmd
	}
	cfgMsg struct {
		cfg *agent.Config
		err error
	}
)

// call runs fn off the UI loop with a time limit (0 = none) and returns its result as a message.
func (m *Model) call(limit time.Duration, fn func(ctx context.Context, c *agentapi.Client) tea.Msg) tea.Cmd {
	c := m.c
	return func() tea.Msg {
		ctx, cancel := context.Background(), func() {}
		if limit > 0 {
			ctx, cancel = context.WithTimeout(ctx, limit)
		}
		defer cancel()
		return fn(ctx, c)
	}
}

// act sends one request and reports it in a sentence.
func (m *Model) act(limit time.Duration, ok, lead, tail string, fn func(ctx context.Context, c *agentapi.Client) error, then func(m *Model) tea.Cmd) tea.Cmd {
	return m.call(limit, func(ctx context.Context, c *agentapi.Client) tea.Msg {
		return doneMsg{ok: ok, lead: lead, tail: tail, err: fn(ctx, c), then: then}
	})
}

func (m *Model) loadStatus() tea.Cmd {
	return m.call(15*time.Second, func(ctx context.Context, c *agentapi.Client) tea.Msg {
		st, err := c.Status(ctx)
		return statusMsg{st, err}
	})
}

func (m *Model) loadSnaps() tea.Cmd {
	if m.snapsLoading {
		return nil
	}
	m.snapsLoading = true
	return m.call(2*time.Minute, func(ctx context.Context, c *agentapi.Client) tea.Msg {
		s, err := c.Snapshots(ctx)
		return snapsMsg{s, err}
	})
}

func (m *Model) loadConfig() tea.Cmd {
	return m.call(15*time.Second, func(ctx context.Context, c *agentapi.Client) tea.Msg {
		cfg, err := c.Config(ctx)
		return cfgMsg{cfg, err}
	})
}

func (m *Model) running() bool { return m.st != nil && m.st.Live.Running }

func (m *Model) tick() tea.Cmd {
	d := 15 * time.Second
	if m.running() {
		d = 2 * time.Second
	}
	return tea.Tick(d, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.loadStatus(), m.loadSnaps(), m.loadConfig(), m.fold.start(m), m.tick())
}

// ---------- prompts: every question and every typed value ----------

type choice struct {
	key, label string
	do         func(m *Model) tea.Cmd
}

type prompt struct {
	text    string
	danger  bool
	input   *textinput.Model
	word    string // the input must be exactly this
	enter   func(m *Model, val string) tea.Cmd
	choices []choice
	miss    string // said when the word was not typed
}

func (m *Model) askChoice(text string, danger bool, cs ...choice) {
	m.ask = &prompt{text: text, danger: danger, choices: cs}
}

func (m *Model) askInput(text, value, word string, danger bool, enter func(m *Model, val string) tea.Cmd) {
	ti := textinput.New()
	ti.Prompt = "› "
	ti.SetValue(value)
	ti.Width = 60
	ti.Cursor.SetMode(cursor.CursorStatic)
	ti.Focus()
	m.ask = &prompt{text: text, danger: danger, input: &ti, word: word, enter: enter}
}

func (m *Model) promptKey(k tea.KeyMsg) tea.Cmd {
	p := m.ask
	if k.Type == tea.KeyEsc {
		m.ask = nil
		m.note = "Cancelled. Nothing was changed."
		return nil
	}
	if p.input != nil {
		if k.Type == tea.KeyEnter {
			v := p.input.Value()
			if p.word != "" && v != p.word {
				p.miss = "Type exactly " + p.word + " (capital letters) to go ahead, or press esc."
				return nil
			}
			m.ask = nil
			return p.enter(m, strings.TrimSpace(v))
		}
		p.miss = ""
		ti, cmd := p.input.Update(k)
		p.input = &ti
		return cmd
	}
	for _, c := range p.choices {
		if k.String() == c.key {
			m.ask = nil
			return c.do(m)
		}
	}
	return nil
}

func (m *Model) promptView(w int) string {
	p := m.ask
	var b strings.Builder
	b.WriteString(wrap(p.text, w-6))
	if p.input != nil {
		p.input.Width = w - 12
		b.WriteString("\n\n" + p.input.View())
		if p.miss != "" {
			b.WriteString("\n\n" + sBad.Render(wrap(p.miss, w-6)))
		}
		b.WriteString("\n\n" + keyHints("enter", "go ahead", "esc", "cancel"))
	} else {
		var pairs []string
		for _, c := range p.choices {
			pairs = append(pairs, c.key, c.label)
		}
		b.WriteString("\n\n" + wrap(keyHints(append(pairs, "esc", "cancel")...), w-6))
	}
	return dangerBox(b.String(), w-2, p.danger)
}

// ---------- update ----------

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		return m, nil
	case tickMsg:
		cmds := []tea.Cmd{m.loadStatus(), m.tick()}
		if !m.running() {
			if m.idleTicks++; m.idleTicks%4 == 0 {
				cmds = append(cmds, m.loadSnaps())
			}
		}
		return m, tea.Batch(cmds...)
	case statusMsg:
		if msg.err != nil {
			m.stErr = agentapi.FailText(msg.err, "The status could not be read", "")
			return m, nil
		}
		m.st, m.stErr = msg.st, ""
		var cmd tea.Cmd
		if m.wasRunning && !m.running() {
			cmd = m.loadSnaps()
		}
		m.wasRunning = m.running()
		return m, cmd
	case snapsMsg:
		m.snapsLoading = false
		if msg.err != nil {
			m.snapsErr = msg.err.Error()
		} else {
			m.snaps, m.snapsErr = msg.snaps, ""
			if m.snaps == nil {
				m.snaps = []restic.Snapshot{}
			}
		}
		return m, m.rest.snapsChanged(m)
	case cfgMsg:
		if msg.err != nil {
			m.errLine = agentapi.FailText(msg.err, "The settings could not be read", "Press 4 and R to read them again.")
			return m, nil
		}
		m.fold.fromConfig(msg.cfg)
		m.set.fromConfig(msg.cfg)
		return m, nil
	case changedElsewhere:
		m.note, m.errLine = "", "The settings were changed somewhere else since you opened this. Press R to load them; your unsaved changes here will be dropped."
		return m, nil
	case doneMsg:
		if msg.err != nil {
			m.errLine, m.note = agentapi.FailText(msg.err, msg.lead, msg.tail), ""
		} else {
			m.note, m.errLine = msg.ok, ""
		}
		cmds := []tea.Cmd{m.loadStatus()}
		if msg.then != nil {
			cmds = append(cmds, msg.then(m))
		}
		return m, tea.Batch(cmds...)
	case switchMsg:
		m.tab = int(msg)
		return m, nil
	case browseMsg:
		return m, m.fold.browsed(m, msg)
	case lsMsg, findMsg, deletedMsg, goneMsg:
		return m, m.rest.update(m, msg)
	case tea.MouseMsg:
		return m, m.mouse(msg)
	case tea.KeyMsg:
		return m, m.key(msg)
	}
	return m, nil
}

func (m *Model) dirty() bool { return m.fold.dirty || m.set.dirty }

func (m *Model) key(k tea.KeyMsg) tea.Cmd {
	s := k.String()
	if s == "ctrl+c" {
		return m.quit()
	}
	if m.ask != nil {
		return m.promptKey(k)
	}
	if m.help {
		m.help = false
		return nil
	}
	m.errLine, m.note = "", ""
	switch s {
	case "q":
		return m.quit()
	case "?":
		m.help = true
		return nil
	case "1", "2", "3", "4":
		return m.switchTab(int(s[0] - '1'))
	case "tab":
		return m.switchTab((m.tab + 1) % 4)
	case "shift+tab":
		return m.switchTab((m.tab + 3) % 4)
	}
	if m.st == nil {
		m.errLine = m.stErr
		if m.errLine == "" {
			m.errLine = "The agent has not answered yet."
		}
		return nil
	}
	switch m.tab {
	case tabHome:
		return m.home.key(m, s)
	case tabFolders:
		return m.fold.key(m, s)
	case tabRestore:
		return m.rest.key(m, s)
	default:
		return m.set.key(m, s)
	}
}

func (m *Model) quit() tea.Cmd {
	if !m.dirty() {
		return tea.Quit
	}
	m.askChoice("Some changes are not saved ("+m.unsavedWhere()+"). Save them before quitting?", false,
		choice{"s", "save and quit", func(m *Model) tea.Cmd { return m.saveAll(tea.Quit) }},
		choice{"d", "quit without saving", func(m *Model) tea.Cmd { return tea.Quit }})
	return nil
}

func (m *Model) unsavedWhere() string {
	var w []string
	if m.fold.dirty {
		w = append(w, "Folders")
	}
	if m.set.dirty {
		w = append(w, "Settings")
	}
	return strings.Join(w, " and ")
}

// saveAll saves every tab with changes, then runs next when all saved.
func (m *Model) saveAll(next tea.Cmd) tea.Cmd {
	patch, base := map[string]any{}, map[string]json.RawMessage{}
	if m.fold.dirty {
		m.fold.patch(patch)
		fields(m.fold.base, base, "paths", "excludes")
	}
	if m.set.dirty {
		if !m.set.patch(m, patch) {
			return nil
		}
		keys := []string{}
		for k := range patch {
			if k != "paths" && k != "excludes" {
				keys = append(keys, k)
			}
		}
		fields(m.set.base, base, keys...)
	}
	return m.save(patch, base, next)
}

// fields copies the JSON of the named settings of c into into.
func fields(c *agent.Config, into map[string]json.RawMessage, keys ...string) {
	all := map[string]json.RawMessage{}
	if c != nil {
		raw, _ := json.Marshal(c)
		_ = json.Unmarshal(raw, &all)
	}
	for _, k := range keys {
		into[k] = all[k]
	}
}

// changedElsewhere is a save refused because the agent's settings are no
// longer what this UI loaded.
type changedElsewhere struct{}

// save first reads the settings again: when a field it is about to send was
// changed somewhere else (the web page, the command line) since it was loaded
// here, nothing is sent, so that change is not undone without a word.
func (m *Model) save(patch map[string]any, base map[string]json.RawMessage, next tea.Cmd) tea.Cmd {
	return m.call(15*time.Second, func(ctx context.Context, c *agentapi.Client) tea.Msg {
		cur, err := c.Config(ctx)
		if err != nil {
			return doneMsg{lead: "Not saved: the settings could not be read first", tail: "Nothing was changed.", err: err}
		}
		now := map[string]json.RawMessage{}
		keys := make([]string, 0, len(base))
		for k := range base {
			keys = append(keys, k)
		}
		fields(cur, now, keys...)
		for _, k := range keys {
			if string(now[k]) != string(base[k]) {
				return changedElsewhere{}
			}
		}
		cfg, err := c.SetConfig(ctx, patch)
		return doneMsg{ok: "Saved. The new settings are used from the next backup.", lead: "Not saved", tail: "Nothing was changed.", err: err,
			then: func(m *Model) tea.Cmd {
				if err != nil {
					return nil
				}
				m.fold.dirty, m.set.dirty = false, false
				m.fold.fromConfig(cfg)
				m.set.fromConfig(cfg)
				return next
			}}
	})
}

func (m *Model) switchTab(t int) tea.Cmd {
	if t == m.tab {
		return nil
	}
	leaving := (m.tab == tabFolders && m.fold.dirty) || (m.tab == tabSettings && m.set.dirty)
	if !leaving {
		m.tab = t
		if t == tabRestore && m.snaps == nil {
			return m.loadSnaps()
		}
		return nil
	}
	m.askChoice("The changes on "+tabNames[m.tab]+" are not saved. Save them before leaving?", false,
		choice{"s", "save and leave", func(m *Model) tea.Cmd { return m.saveAll(func() tea.Msg { return switchMsg(t) }) }},
		choice{"d", "discard and leave", func(m *Model) tea.Cmd {
			m.fold.dirty, m.set.dirty = false, false
			m.tab = t
			return m.loadConfig()
		}})
	return nil
}

type switchMsg int

func (m *Model) mouse(e tea.MouseMsg) tea.Cmd {
	if m.ask != nil || m.help {
		return nil
	}
	switch {
	case e.Button == tea.MouseButtonWheelUp:
		return m.key(tea.KeyMsg{Type: tea.KeyUp})
	case e.Button == tea.MouseButtonWheelDown:
		return m.key(tea.KeyMsg{Type: tea.KeyDown})
	case e.Button == tea.MouseButtonLeft && e.Action == tea.MouseActionPress && e.Y == 0:
		x := lipgloss.Width(sBrand.Render("hoard"))
		for i := range tabNames {
			wd := lipgloss.Width(m.tabLabel(i))
			if e.X >= x && e.X < x+wd {
				return m.switchTab(i)
			}
			x += wd
		}
	}
	return nil
}

// ---------- view ----------

func (m *Model) tabLabel(i int) string {
	l := fmt.Sprintf("%d %s", i+1, tabNames[i])
	if (i == tabFolders && m.fold.dirty) || (i == tabSettings && m.set.dirty) {
		l += " •"
	}
	if i == m.tab {
		return sTabOn.Render(l)
	}
	return sTabOff.Render(l)
}

func (m *Model) View() string {
	if m.w < 80 || m.h < 24 {
		return wrap(fmt.Sprintf("This window is %d×%d. hoard needs at least 80×24: please make the window larger.", m.w, m.h), max(10, m.w))
	}
	top := sBrand.Render("hoard")
	for i := range tabNames {
		top += m.tabLabel(i)
	}
	if m.st != nil {
		right := sMuted.Render(agentapi.Show(m.st.Config.Host) + " · agent " + agentapi.Show(m.st.Version) + " ")
		if gap := m.w - lipgloss.Width(top) - lipgloss.Width(right); gap > 0 {
			top += strings.Repeat(" ", gap) + right
		}
	}
	bh := m.h - 3
	var body string
	switch {
	case m.ask != nil:
		body = lipgloss.Place(m.w, bh, lipgloss.Center, lipgloss.Center, m.promptView(min(m.w-4, 90)))
	case m.help:
		body = lipgloss.Place(m.w, bh, lipgloss.Center, lipgloss.Center, m.helpView())
	case m.st == nil && m.stErr != "":
		body = panel("The agent is not answering", wrap(m.stErr, m.w-6)+"\n\n"+sMuted.Render("hoard tries again every 15 seconds."), m.w, bh, false)
	case m.st == nil:
		body = panel("", sMuted.Render("Asking the agent…"), m.w, bh, false)
	default:
		switch m.tab {
		case tabHome:
			body = m.home.view(m, m.w, bh)
		case tabFolders:
			body = m.fold.view(m, m.w, bh)
		case tabRestore:
			body = m.rest.view(m, m.w, bh)
		default:
			body = m.set.view(m, m.w, bh)
		}
	}
	body = lipgloss.NewStyle().Height(bh).MaxHeight(bh).Render(body)
	line := ""
	switch {
	case m.errLine != "":
		line = sBad.Render(m.errLine)
	case m.stErr != "" && m.st != nil:
		line = sBad.Render(m.stErr)
	case m.note != "":
		line = sOK.Render(m.note)
	}
	return top + "\n" + body + "\n" + clip(" "+line, m.w, 1) + "\n" + clip(" "+m.hints(), m.w, 1)
}

func (m *Model) hints() string {
	if m.ask != nil {
		return keyHints("esc", "cancel")
	}
	if m.help {
		return keyHints("any key", "close")
	}
	var tab []string
	switch m.tab {
	case tabHome:
		tab = m.home.hints(m)
	case tabFolders:
		tab = m.fold.hints(m)
	case tabRestore:
		tab = m.rest.hints(m)
	default:
		tab = m.set.hints(m)
	}
	all := keyHints(append(tab, "?", "keys", "q", "quit")...)
	if lipgloss.Width(all) < m.w-1 {
		return all
	}
	return keyHints(append([]string{"?", "all keys"}, tab...)...) // the line is cut at the end
}

func (m *Model) helpView() string {
	rows := [][2]string{
		{"1-4, tab", "switch tab (or click it)"},
		{"↑↓ k j, wheel", "move in a list"},
		{"q, ctrl-c", "quit (asks when changes are not saved)"},
	}
	rows = append(rows, map[int][][2]string{
		tabHome: {{"b", "back up now"}, {"p", "pause or resume the running backup"}, {"s", "stop the running backup (asks)"},
			{"v", "show every line, or only new and changed files"}},
		tabFolders: {{"→ ←", "open / close a folder in the tree"}, {"space", "back a folder up, or not"},
			{"x", "skip the highlighted folder inside a backed-up one"}, {"/", "filter the tree; esc shows all"},
			{"a / e", "type a folder / a skip rule"}, {"f", "go to the list on the right and back"},
			{"d", "remove the highlighted entry of that list"}, {"ctrl-s", "save; nothing is sent before"},
			{"R", "read the settings again; unsaved changes are dropped"}},
		tabRestore: {{"enter, ←, esc", "open a backup or folder, go back"}, {"r", "restore the highlighted file, folder or backup"},
			{"D", "delete it from backups (asks for DELETE)"}, {"/", "find a file in every backup"}, {"R", "read the list again"}},
		tabSettings: {{"enter, space", "change the highlighted setting"}, {"ctrl-s", "save; nothing is sent before"},
			{"R", "read the settings again; unsaved changes are dropped"}},
	}[m.tab]...)
	var b strings.Builder
	b.WriteString(sTitle.Render("Keys on "+tabNames[m.tab]) + "\n")
	for _, r := range rows {
		b.WriteString("\n" + sKey.Render(fmt.Sprintf("%-16s", r[0])) + sText.Render(r[1]))
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cAccent).Padding(0, 2).Render(b.String())
}
