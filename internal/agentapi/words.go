package agentapi

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nauski/hoard/internal/agent"
	"github.com/nauski/hoard/internal/restic"
)

// The words the CLI and the terminal UI share with the agent's web page
// (cmd/hoard-agent/web/js/home.js and core.js).

var controls = regexp.MustCompile("[\u0000-\u001f\u007f-\u009f  ؜‎‏‪-‮⁦-⁩]")

// Show makes a name or path from the filesystem, the server or restic safe to
// print on a terminal: every control and bidirectional character becomes a
// visible marker such as ⟨U+001B⟩, so no escape sequence reaches the terminal.
func Show(s string) string {
	return controls.ReplaceAllStringFunc(s, func(c string) string {
		r := []rune(c)[0]
		return fmt.Sprintf("⟨U+%04X⟩", r)
	})
}

// Mask hides the password in an address such as rest:http://user:pass@host/x.
func Mask(addr string) string {
	pre := ""
	if strings.HasPrefix(addr, "rest:") {
		pre, addr = "rest:", addr[5:]
	}
	u, err := url.Parse(addr)
	if err != nil || u.User == nil {
		if i := strings.Index(addr, "@"); i >= 0 && err != nil {
			return pre + "(address hidden: it holds a password)"
		}
		return pre + addr
	}
	return pre + u.Redacted()
}

// ServerWords is where backups go, as the web page names it: the host of the
// storage address, without any password.
func ServerWords(repo string) string {
	a := strings.TrimPrefix(repo, "rest:")
	if u, err := url.Parse(a); err == nil && u.Host != "" {
		return u.Host
	}
	return Mask(repo)
}

// ---------- numbers and times ----------

func FmtNum(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

func Plural(n int, one, many string) string {
	if n == 1 {
		return FmtNum(n) + " " + one
	}
	return FmtNum(n) + " " + many
}

func FmtBytes(b uint64) string {
	if b < 1000 {
		return fmt.Sprintf("%d B", b)
	}
	f := float64(b)
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	i := -1
	for {
		f /= 1000
		i++
		if f < 1000 || i == len(units)-1 {
			break
		}
	}
	if f < 100 {
		return strconv.FormatFloat(float64(int(f*10+0.5))/10, 'f', -1, 64) + " " + units[i]
	}
	return fmt.Sprintf("%d %s", int(f+0.5), units[i])
}

func day0(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}

// FmtWhen is "Today 21:00", "Yesterday 09:12", "3 Nov 21:00", "3 Nov 2025 21:00".
func FmtWhen(t time.Time) string {
	if t.IsZero() || t.Year() < 2 {
		return "never"
	}
	t, now := t.Local(), time.Now()
	hm := t.Format("15:04")
	switch int(math.Round(day0(now).Sub(day0(t)).Hours() / 24)) {
	case 0:
		return "Today " + hm
	case 1:
		return "Yesterday " + hm
	case -1:
		return "Tomorrow " + hm
	}
	if t.Year() != now.Year() {
		return t.Format("2 Jan 2006 15:04")
	}
	return t.Format("2 Jan 15:04")
}

func FmtAgo(t time.Time) string {
	if t.IsZero() || t.Year() < 2 {
		return "never"
	}
	s := time.Since(t).Seconds()
	unit := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return strconv.Itoa(n) + " " + many
	}
	switch {
	case s < 60:
		return "just now"
	case s < 3600:
		return unit(int(s/60+0.5), "minute", "minutes") + " ago"
	case s < 172800:
		return unit(int(s/3600+0.5), "hour", "hours") + " ago"
	}
	return unit(int(s/86400+0.5), "day", "days") + " ago"
}

func FmtDur(sec int) string {
	if sec < 0 {
		sec = 0
	}
	if sec < 60 {
		return strconv.Itoa(sec) + " s"
	}
	m := (sec + 30) / 60
	if m < 60 {
		return strconv.Itoa(m) + " min"
	}
	if m%60 == 0 {
		return strconv.Itoa(m/60) + " h"
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// ---------- what the status says ----------

// LastBackup is the newest backup run of this agent's lifetime (not a
// restore), or nil.
func (s *Status) LastBackup() *agent.RunResult {
	lr := s.LastRun
	if lr.StartedAt.IsZero() || lr.Kind == "restore" {
		return nil
	}
	return &lr
}

// Stopped reports whether a run was stopped by someone.
func Stopped(lr *agent.RunResult) bool { return lr != nil && !lr.OK && lr.Message == "cancelled" }

// Headline is the status sentence of the web page's home, and the state of
// its dot: run, ok, warn, bad or idle. snaps is nil while the backups are not
// known; snapsErr says why they could not be read.
func Headline(s *Status, snaps []restic.Snapshot, snapsErr string) (string, string) {
	if s.Live.Running {
		if s.Live.Kind == "restore" {
			return "Restoring files now", "run"
		}
		if s.Live.Paused {
			return "Backing up now (paused)", "run"
		}
		return "Backing up now", "run"
	}
	lr := s.LastBackup()
	var newest *restic.Snapshot
	if len(snaps) > 0 {
		newest = &snaps[0]
	}
	if lr != nil && !lr.OK && !Stopped(lr) && (newest == nil || lr.EndedAt.After(newest.Time)) {
		return "The last backup failed", "bad"
	}
	var t time.Time
	if newest != nil {
		t = newest.Time
	}
	if lr != nil && lr.OK && lr.EndedAt.After(t) {
		t = lr.EndedAt
	}
	if !t.IsZero() {
		if time.Since(t) > 48*time.Hour {
			return "Backed up " + FmtAgo(t), "warn"
		}
		return "Backed up " + FmtAgo(t), "ok"
	}
	if snaps != nil {
		return "No backup yet", "warn"
	}
	if snapsErr != "" {
		return "The last backup is not known", "idle"
	}
	return "Looking for the last backup…", "idle"
}

// Offsite is the labels of the offsite storages this machine's copies go to:
// those the server assigns plus the machine's own choice, among the ones the
// server offers. Nil means the storages are not known yet.
func Offsite(s *Status) []string {
	if s.OffsiteStorages == nil {
		return nil
	}
	out := []string{}
	for _, o := range s.OffsiteStorages {
		if slices.Contains(s.OffsiteServer, o.ID) || slices.Contains(s.Config.Offsite, o.ID) {
			out = append(out, o.Label)
		}
	}
	return out
}

// offsiteWords is the Lead sentence about offsite copies, "" when not known.
func offsiteWords(s *Status) string {
	l := Offsite(s)
	switch len(l) {
	case 0:
		if l == nil {
			return ""
		}
		return "No offsite copy is set for this machine."
	case 1:
		return "A copy also goes offsite to " + Show(l[0]) + "."
	}
	for i := range l {
		l[i] = Show(l[i])
	}
	return "A copy also goes offsite to " + strings.Join(l[:len(l)-1], ", ") + " and " + l[len(l)-1] + "."
}

// Lead is the sentence under the headline: where backups go and when the next one is.
func Lead(s *Status) string {
	var out []string
	if w := ServerWords(s.Config.Repository); w != "" {
		out = append(out, "Backups go to "+Show(w)+".")
	} else {
		out = append(out, "No server address is set yet.")
	}
	if w := offsiteWords(s); w != "" {
		out = append(out, w)
	}
	if s.NextRun != nil && !s.NextRun.IsZero() {
		out = append(out, "Next backup: "+FmtWhen(*s.NextRun)+".")
	} else {
		out = append(out, "No schedule is set, so a backup runs only when you start one.")
	}
	if s.Live.Running && s.Live.Paused {
		out = append(out, "The backup is paused; it continues when you resume it.")
	}
	return strings.Join(out, " ")
}

// ResticMessage returns the human message of an error restic reported as a
// JSON line ({"message_type":"exit_error","message":"Fatal: ..."}), or "".
func ResticMessage(text string) string {
	i := strings.Index(text, "{")
	if i < 0 {
		return ""
	}
	var j struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(text[i:]), &j) != nil {
		return ""
	}
	return j.Message
}

// WhyFailed is the likely cause of a failed backup, in words.
func WhyFailed(msg string) string {
	m := strings.ToLower(msg)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(m, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("connection refused", "no such host", "dial", "timeout", "timed out", "unreachable", "network is"):
		return "The server could not be reached. It may be off, or this machine may have no network."
	case has("password"):
		return "The backup password was refused or could not be read."
	case has("no paths", "no folders", "nothing to back up"):
		return "No folders are chosen to back up."
	case has("locked"):
		return "The storage on the server is locked, usually by another job that is still running or that crashed."
	case has("no space", "disk full"):
		return "A disk is full."
	}
	return "The backup program stopped with the error shown."
}

// Problem is something that needs the owner, with the next step.
type Problem struct {
	Text string `json:"text"`
	Next string `json:"next"`
}

// Problems lists what is wrong right now, each with its next step.
func Problems(s *Status, snaps []restic.Snapshot, snapsErr string) []Problem {
	var out []Problem
	if _, dot := Headline(s, snaps, snapsErr); dot == "bad" {
		lr := s.LastBackup()
		msg := ResticMessage(lr.Message)
		if msg == "" {
			msg = lr.Message
		}
		out = append(out, Problem{
			Text: "The last backup failed. " + WhyFailed(lr.Message) + " The error it reported: " + Show(msg),
			Next: "Make sure the server is on and the server address is right, then back up again. If it keeps failing, look at the server's Activity page.",
		})
	}
	if s.Config.Repository == "" {
		out = append(out, Problem{Text: "No server address is set yet.", Next: "Set where backups are stored on the agent's Settings page."})
	}
	if len(s.Used().Paths) == 0 {
		out = append(out, Problem{Text: "No folders are chosen yet, so a backup would have nothing to save.", Next: "Add a folder with hoard add PATH, or on the Folders tab."})
	}
	if snapsErr != "" && !s.Live.Running {
		out = append(out, Problem{Text: "The list of backups could not be read: " + Show(snapsErr) + ".", Next: "The server may be off or unreachable; this does not mean there is no backup. Check that the server is on and the address is right."})
	}
	if txt, dot := Headline(s, snaps, snapsErr); dot == "warn" && strings.HasPrefix(txt, "Backed up") {
		out = append(out, Problem{Text: "The last backup is more than two days old.", Next: "Back up now, and check that the schedule is set."})
	}
	if len(s.IgnoredExcludes) > 0 {
		out = append(out, Problem{Text: "Some of your own skip rules are not used, because they could reach a folder the server requires: " + Show(strings.Join(s.IgnoredExcludes, ", ")) + ".", Next: "A rule only works under a folder that you added yourself and that is outside every required folder."})
	}
	return out
}

// ManagedSchedule is the sentence shown when the server sets the schedule, or "".
func ManagedSchedule(s *Status) string {
	if m := s.Managed(); m != nil && m.Schedule != "" {
		return "The server sets this machine's schedule to " + Show(m.Schedule) + ", so it cannot be changed here."
	}
	return ""
}

// FailText puts a failed request into words, like the web page: what failed,
// why, and the next step.
func FailText(err error, lead, tail string) string {
	if Unreachable(err) {
		return lead + ": the agent did not answer. Start it with: systemctl --user start hoard-agent"
	}
	reason := Show(err.Error())
	var s string
	switch StatusOf(err) {
	case 409:
		s = "Nothing was started: " + reason + ". Try again when it has finished."
	case 502:
		s = lead + ": " + reason + ". The agent could not reach the server's storage; check that the server is on and its address is right."
	default:
		s = lead + ": " + reason + "."
	}
	if tail != "" {
		s += " " + tail
	}
	return s
}
