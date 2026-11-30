package cli

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nauski/hoard/internal/agentapi"
	"github.com/nauski/hoard/internal/restic"
)

func (e *env) table(rows [][]string) {
	w := tabwriter.NewWriter(e.out, 0, 0, 2, ' ', 0)
	for i, r := range rows {
		line := strings.Join(r, "\t")
		if i == 0 {
			line = e.paint("muted", line)
		}
		fmt.Fprintln(w, line)
	}
	_ = w.Flush()
}

func (e *env) listBackups() ([]restic.Snapshot, error) {
	snaps, msg := e.backups(2 * time.Minute)
	if msg == "" {
		return snaps, nil
	}
	if e.ctx.Err() == nil && strings.Contains(msg, "did not answer") {
		_, err := e.getStatus() // tell "agent down" from "server slow"
		if agentapi.Unreachable(err) {
			return nil, err
		}
	}
	return nil, failure("The backups could not be listed: " + agentapi.Show(msg) + ". The server may be off or busy; if it is on, check the agent's server address.")
}

func kept(s restic.Snapshot) string {
	for _, t := range s.Tags {
		if t == "pin" || t == "hold" {
			return "kept"
		}
	}
	return ""
}

func (e *env) versions(args []string) error {
	if _, err := e.parse(e.flags("versions"), args); err != nil {
		return err
	}
	snaps, err := e.listBackups()
	if err != nil {
		return err
	}
	if e.JSON {
		e.emit(snaps)
		return nil
	}
	if len(snaps) == 0 {
		e.say("There is no backup of this machine on the server yet. Make one with: hoard backup")
		return nil
	}
	rows := [][]string{{"ID", "MADE", "FILES", "SIZE", "NEW", ""}}
	for _, s := range snaps {
		files, size, added := "", "size not recorded", ""
		if sm := s.Summary; sm != nil {
			files, size, added = agentapi.FmtNum(sm.TotalFilesProcessed), agentapi.FmtBytes(sm.TotalBytesProcessed), "+"+agentapi.FmtBytes(sm.DataAdded)
		}
		rows = append(rows, []string{s.ShortID, agentapi.FmtWhen(s.Time), files, size, added, kept(s)})
	}
	e.table(rows)
	e.say("\n%s.", agentapi.Plural(len(snaps), "backup", "backups"))
	return nil
}

// pick finds the backup --at names: an id (or a prefix naming one), or a date
// or time: the newest backup made by then (a date means the end of that day).
func pick(snaps []restic.Snapshot, at string) (restic.Snapshot, error) {
	if len(snaps) == 0 {
		return restic.Snapshot{}, failure("There is no backup of this machine on the server yet.")
	}
	if at == "" {
		return snaps[0], nil
	}
	var hits []restic.Snapshot
	for _, s := range snaps {
		if s.ID == at || s.ShortID == at {
			return s, nil
		}
		if strings.HasPrefix(s.ID, at) {
			hits = append(hits, s)
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	for _, f := range []string{"2006-01-02", "2006-01-02 15:04", "2006-01-02T15:04", time.RFC3339} {
		t, err := time.ParseInLocation(f, at, time.Local)
		if err != nil {
			continue
		}
		// the bound is the end of the stated unit, exclusive: a date means
		// that whole day, a minute that whole minute
		switch f {
		case "2006-01-02":
			t = t.AddDate(0, 0, 1)
		case time.RFC3339:
			t = t.Add(time.Second)
		default:
			t = t.Add(time.Minute)
		}
		for _, s := range snaps { // newest first
			if s.Time.Before(t) {
				return s, nil
			}
		}
		return restic.Snapshot{}, failure("There is no backup made by " + agentapi.Show(at) + ".")
	}
	if len(hits) > 1 {
		return restic.Snapshot{}, failure(agentapi.Show(at) + " names more than one backup; give more of the id (hoard versions lists them).")
	}
	return restic.Snapshot{}, usageError("--at takes a backup id (hoard versions lists them) or a date such as 2026-11-30 or \"2026-11-30 21:00\".")
}

func (e *env) lsIn(id, dir string) ([]restic.LsEntry, error) {
	var l []restic.LsEntry
	err := e.call(2*time.Minute, func(ctx context.Context) (err error) { l, err = e.c.Ls(ctx, id, dir); return })
	if err != nil {
		return nil, failText(err, "Could not list "+agentapi.Show(dir), "")
	}
	return l, nil
}

func absIn(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p, _ = filepath.Abs(p)
	}
	return path.Clean(p)
}

func (e *env) ls(args []string) error {
	fs := e.flags("ls")
	at := fs.String("at", "", "")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return usageError("ls takes one path.")
	}
	dir := "/"
	if len(pos) == 1 {
		dir = absIn(pos[0])
	}
	snaps, err := e.listBackups()
	if err != nil {
		return err
	}
	s, err := pick(snaps, *at)
	if err != nil {
		return err
	}
	l, err := e.lsIn(s.ID, dir)
	if err != nil {
		return err
	}
	if e.JSON {
		e.emit(map[string]any{"backup": s.ID, "made": s.Time, "path": dir, "entries": nonNilLs(l)})
		return nil
	}
	e.say("In the backup of %s (%s), %s:", agentapi.FmtWhen(s.Time), s.ShortID, agentapi.Show(dir))
	if len(l) == 0 {
		e.say("This folder is empty, or it is not in this backup.")
		return nil
	}
	rows := [][]string{{"SIZE", "MODIFIED", "NAME"}}
	for _, x := range l {
		name, size := agentapi.Show(x.Name), agentapi.FmtBytes(x.Size)
		if x.Type == "dir" {
			name, size = name+"/", "folder"
		}
		rows = append(rows, []string{size, agentapi.FmtWhen(x.MTime), name})
	}
	e.table(rows)
	return nil
}

func nonNilLs(l []restic.LsEntry) []restic.LsEntry {
	if l == nil {
		return []restic.LsEntry{}
	}
	return l
}

func (e *env) find(args []string) error {
	pos, err := e.parse(e.flags("find"), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageError("find takes one file name or pattern, for example report.pdf or '*.jsonl'.")
	}
	var found []restic.Found
	if err := e.call(0, func(ctx context.Context) (err error) { found, err = e.c.Find(ctx, pos[0]); return }); err != nil {
		return failText(err, "The search failed", "The server may be off or busy.")
	}
	if e.JSON {
		if found == nil {
			found = []restic.Found{}
		}
		e.emit(found)
		return nil
	}
	if len(found) == 0 {
		e.say("No file called %s in any backup of this machine.", agentapi.Show(pos[0]))
		return nil
	}
	rows := [][]string{{"PATH", "STATE", "IN", "LAST IN THE BACKUP OF"}}
	for _, f := range found {
		state := "still there"
		if f.GoneTime != nil {
			state = "missing since " + agentapi.FmtWhen(*f.GoneTime)
		}
		p := agentapi.Show(f.Path)
		if f.Type == "dir" {
			p += "/"
		}
		rows = append(rows, []string{p, state, agentapi.Plural(f.Versions, "backup", "backups"), agentapi.FmtWhen(f.LastTime) + " (" + short(f.LastID) + ")"})
	}
	e.table(rows)
	if len(found) >= 200 {
		e.say("\nShowing the first 200 matches; use a longer name to narrow it down.")
	}
	return nil
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func (e *env) restore(args []string) error {
	fs := e.flags("restore")
	at := fs.String("at", "", "")
	to := fs.String("to", "", "")
	inplace := fs.Bool("inplace", false, "")
	yes := fs.Bool("yes", false, "")
	pos, err := e.parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageError("restore takes one file or folder.")
	}
	if *inplace && *to != "" {
		return usageError("--inplace and --to cannot be used together.")
	}
	p := absIn(pos[0])
	if p == "/" {
		return usageError("restore needs a file or folder, not /.")
	}
	if *inplace && !*yes && !e.canAsk() {
		return usageError("--inplace overwrites files; when not run on a terminal it needs --yes.")
	}
	accepted := func(where string) error {
		if e.JSON {
			e.emit(map[string]any{"started": true, "path": p, "to": where})
			return nil
		}
		e.say("The agent started the restore of %s %s. hoard status shows how it goes.", agentapi.Show(p), where)
		return nil
	}
	if *at == "" && *to == "" && !*inplace {
		if err := e.call(15*time.Second, func(ctx context.Context) error { return e.c.RestorePath(ctx, p) }); err != nil {
			return failText(err, "The restore was not started", "")
		}
		return accepted("from the newest backup that has it, next to the original (" + agentapi.Show(p) + ".restored-<time>); nothing is overwritten")
	}

	snaps, err := e.listBackups()
	if err != nil {
		return err
	}
	s, err := pick(snaps, *at)
	if err != nil {
		return err
	}
	l, err := e.lsIn(s.ID, path.Dir(p))
	if err != nil {
		return err
	}
	var entry *restic.LsEntry
	for i := range l {
		if l[i].Path == p {
			entry = &l[i]
		}
	}
	when := agentapi.FmtWhen(s.Time)
	if entry == nil {
		return failure(agentapi.Show(p) + " is not in the backup of " + when + ". hoard find " + agentapi.Show(path.Base(p)) + " shows which backups have it.")
	}

	var req agentapi.RestoreRequest
	var where string
	switch {
	case *inplace:
		if !*yes {
			fmt.Fprintf(e.out, "This OVERWRITES %s on this machine with the backup of %s: files that differ become what they were in that backup. Files that are not in the backup are left alone. This cannot be undone.\nType OVERWRITE to confirm: ", agentapi.Show(p), when)
			line, _ := e.in.ReadString('\n')
			if strings.TrimRight(line, "\r\n") != "OVERWRITE" {
				return failure("Not confirmed. Nothing was restored.")
			}
		}
		req, where = agentapi.RestoreRequest{ID: s.ID, Path: p, Mode: "inplace"}, "in place, from the backup of "+when
	case *to != "":
		dir, _ := filepath.Abs(*to)
		if dir == "/" || strings.ContainsAny(dir, "\x00\n") {
			return usageError("--to needs a folder other than / (use --inplace to put files back where they were).")
		}
		req = agentapi.RestoreRequest{ID: s.ID, Path: p, Target: dir, Mode: "folder"}
		where = "from the backup of " + when + " into " + agentapi.Show(dir) + ", below it in its original folder structure (" + agentapi.Show(path.Join(dir, p)) + ")"
	default:
		var dest string
		req, dest = agentapi.Beside(s.ID, p, entry.Type == "dir", time.Now())
		where = "from the backup of " + when + " next to the original, into " + agentapi.Show(dest) + "; nothing is overwritten"
	}
	if err := e.call(15*time.Second, func(ctx context.Context) error { return e.c.Restore(ctx, req) }); err != nil {
		return failText(err, "The restore was not started", "")
	}
	return accepted(where)
}
