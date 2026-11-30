package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/nauski/hoard/internal/agent"
	"github.com/nauski/hoard/internal/agentapi"
)

// settingsTab edits what the web page's Settings edits, except the storage
// address, the server address and the password file: those are shown only,
// because the storage address holds the backup password.
type settingsTab struct {
	loaded, dirty    bool
	schedule, up, dn string
	notify           bool
	offsite          []string // this machine's own choice of offsite storages
	l                list
}

type sfield struct {
	key, label, value string
}

func (s *settingsTab) fromConfig(c *agent.Config) {
	if s.dirty {
		return
	}
	s.schedule, s.notify, s.offsite, s.loaded = c.Schedule, c.NotifyEnabled(), slices.Clone(c.Offsite), true
	s.up, s.dn = strconv.Itoa(c.LimitUploadKiBps), strconv.Itoa(c.LimitDownloadKiBps)
}

func onOff(b bool) string {
	if b {
		return "[x]"
	}
	return "[ ]"
}

func (s *settingsTab) fields(m *Model) []sfield {
	sched := s.schedule
	if sched == "" {
		sched = "none: a backup runs only when you start one"
	}
	if agentapi.ManagedSchedule(m.st) != "" {
		sched = m.st.Managed().Schedule + "  (set by the server)"
	}
	out := []sfield{
		{"schedule", "Daily backup time", agentapi.Show(sched)},
		{"up", "Upload speed limit (KiB/s, 0 = no limit)", s.up},
		{"dn", "Download speed limit (KiB/s, 0 = no limit)", s.dn},
		{"notify", "Show a desktop message when a backup finishes", onOff(s.notify)},
	}
	for _, o := range m.st.OffsiteStorages {
		v := onOff(slices.Contains(s.offsite, o.ID))
		if slices.Contains(m.st.OffsiteServer, o.ID) {
			v = "[x]  required by the server"
		}
		out = append(out, sfield{"off:" + o.ID, "Also copy to offsite storage " + agentapi.Show(o.Label), v})
	}
	return out
}

func (s *settingsTab) key(m *Model, k string) tea.Cmd {
	if !s.loaded {
		return nil
	}
	fs := s.fields(m)
	if moveKey(&s.l, k, len(fs)) {
		return nil
	}
	switch k {
	case "ctrl+s":
		if !s.dirty {
			m.note = "Nothing to save."
			return nil
		}
		p := map[string]any{}
		if !s.patch(m, p) {
			return nil
		}
		return m.save(p, nil)
	case "ctrl+r":
		if s.dirty {
			m.errLine = "There are changes that are not saved; save them (ctrl-s) or leave the tab and discard them first."
			return nil
		}
		return m.loadConfig()
	case "enter", " ":
	default:
		return nil
	}
	if s.l.cur >= len(fs) {
		return nil
	}
	f := fs[s.l.cur]
	number := func(label string, into *string) {
		m.askInput(label+":", *into, "", false, func(m *Model, v string) tea.Cmd {
			if n, err := strconv.Atoi(v); err != nil || n < 0 {
				m.errLine = "A speed limit must be 0 or a positive number. Nothing was changed."
				return nil
			}
			*into = v
			s.changed(m)
			return nil
		})
	}
	switch {
	case f.key == "schedule":
		if t := agentapi.ManagedSchedule(m.st); t != "" {
			m.errLine = t
			return nil
		}
		m.askInput("Daily backup time, for example 21:00 (an interval such as 1h also works). Leave it empty to back up only when you start one:", s.schedule, "", false, func(m *Model, v string) tea.Cmd {
			s.schedule = v
			s.changed(m)
			return nil
		})
	case f.key == "up":
		number("Upload speed limit in KiB/s (0 = no limit)", &s.up)
	case f.key == "dn":
		number("Download speed limit in KiB/s (0 = no limit)", &s.dn)
	case f.key == "notify":
		s.notify = !s.notify
		s.changed(m)
	case strings.HasPrefix(f.key, "off:"):
		id := strings.TrimPrefix(f.key, "off:")
		if slices.Contains(m.st.OffsiteServer, id) {
			m.errLine = "The server requires this storage for this machine, so it cannot be changed here."
			return nil
		}
		if slices.Contains(s.offsite, id) {
			s.offsite = slices.DeleteFunc(s.offsite, func(x string) bool { return x == id })
		} else {
			s.offsite = append(s.offsite, id)
		}
		s.changed(m)
	}
	return nil
}

func (s *settingsTab) changed(m *Model) {
	s.dirty = true
	m.note = "Changed. It is saved when you press ctrl-s."
}

func (s *settingsTab) patch(m *Model, p map[string]any) bool {
	up, err1 := strconv.Atoi(s.up)
	dn, err2 := strconv.Atoi(s.dn)
	if err1 != nil || err2 != nil || up < 0 || dn < 0 {
		m.errLine = "Not saved: a speed limit must be 0 or a positive number. Nothing was changed."
		return false
	}
	p["schedule"], p["limit_upload_kibps"], p["limit_download_kibps"], p["notify_desktop"] = s.schedule, up, dn, s.notify
	if m.st.OffsiteStorages != nil {
		p["offsite"] = nonNil(s.offsite)
	}
	return true
}

func (s *settingsTab) hints(m *Model) []string {
	out := []string{"↑↓", "move", "enter", "change"}
	if s.dirty {
		out = append(out, "ctrl-s", "save")
	} else {
		out = append(out, "ctrl-r", "read again")
	}
	return out
}

func (s *settingsTab) view(m *Model, w, h int) string {
	if !s.loaded {
		return panel("Settings", sMuted.Render("Reading the settings…"), w, h, true)
	}
	st := m.st
	var b strings.Builder
	for i, f := range s.fields(m) {
		b.WriteString(row(fmt.Sprintf("%-47s %s", f.label, f.value), w-4, i == s.l.cur) + "\n")
	}
	if st.OffsiteStorages == nil {
		b.WriteString(sMuted.Render(wrap("The agent has not reached the server since it started, so the server's offsite storages are not known yet.", w-4)) + "\n")
	} else if len(st.OffsiteStorages) == 0 {
		b.WriteString(sMuted.Render("The server has no offsite storage.") + "\n")
	}
	if t := agentapi.ManagedSchedule(st); t != "" {
		b.WriteString(sMuted.Render(wrap(t, w-4)) + "\n")
	}
	ro := func(label, v string) {
		b.WriteString(sMuted.Render(fmt.Sprintf("%-47s ", label)) + sText.Render(v) + "\n")
	}
	server := st.Config.ServerURL
	if server == "" {
		server = "worked out from the storage address"
	}
	pw := st.Config.PasswordFile
	if pw == "" {
		pw = "none: the password comes from the agent's environment"
	}
	managed := "no"
	if st.Config.RemoteManagement {
		managed = "yes: the server's dashboard decides part of what is backed up"
	}
	b.WriteString("\n" + sTitle.Render("Shown only (change them on the agent's web page)") + "\n")
	ro("Where backups are stored", agentapi.Show(agentapi.Mask(st.Config.Repository)))
	ro("The server's web address", agentapi.Show(agentapi.Mask(server)))
	ro("Password file", agentapi.Show(pw))
	ro("Machine name", agentapi.Show(st.Config.Host))
	ro("Agent version", agentapi.Show(st.Version))
	ro("Managed from the server", managed)
	title := "Settings"
	if s.dirty {
		title += sWarn.Render("  • not saved")
	}
	return panel(title, strings.TrimRight(b.String(), "\n"), w, h, true)
}
