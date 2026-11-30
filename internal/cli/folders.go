package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nauski/hoard/internal/agent"
	"github.com/nauski/hoard/internal/agentapi"
)

func (e *env) folders(args []string) error {
	if _, err := e.parse(e.flags("folders"), args); err != nil {
		return err
	}
	st, err := e.getStatus()
	if err != nil {
		return failText(err, "The settings could not be read", "")
	}
	used := st.Used()
	var reqPaths, reqEx []string
	if m := st.Managed(); m != nil {
		reqPaths, reqEx = m.Paths, m.Excludes
	}
	var also []string
	if used.ExcludeCaches {
		also = append(also, "folders marked as caches")
	}
	if used.ExcludeLargerThan != "" {
		also = append(also, "files larger than "+agentapi.Show(used.ExcludeLargerThan))
	}
	if len(used.ExcludeIfPresent) > 0 {
		also = append(also, "folders containing "+agentapi.Show(strings.Join(used.ExcludeIfPresent, ", ")))
	}
	if e.JSON {
		e.emit(map[string]any{
			"paths": nonNil(used.Paths), "excludes": nonNil(used.Excludes), "also_left_out": nonNil(also),
			"your_paths": nonNil(st.Config.Paths), "your_excludes": nonNil(st.Config.Excludes),
			"required_paths": nonNil(reqPaths), "required_excludes": nonNil(reqEx), "ignored_excludes": nonNil(st.IgnoredExcludes),
		})
		return nil
	}
	tag := func(req []string, x string) string {
		if slices.Contains(req, x) {
			return "  " + e.paint("muted", "chosen on the server")
		}
		return ""
	}
	if len(used.Paths) == 0 {
		e.say("No folders are chosen. Add one with: hoard add PATH")
	} else {
		e.say("%s", e.paint("bold", "Folders backed up:"))
		for _, p := range used.Paths {
			e.say("  %s%s", agentapi.Show(p), tag(reqPaths, p))
		}
	}
	if len(used.Excludes) == 0 {
		e.say("\nNo skip rules are set.")
	} else {
		e.say("\n%s", e.paint("bold", "Skip rules (left out of the backup):"))
		for _, x := range used.Excludes {
			e.say("  %s%s", agentapi.Show(x), tag(reqEx, x))
		}
	}
	if len(also) > 0 {
		e.say("\nAlso left out: %s.", strings.Join(also, ", "))
	}
	if len(st.IgnoredExcludes) > 0 {
		e.say("\n%s", e.paint("warn", "Some of your own skip rules are not used, because they could reach a folder the server requires: "+agentapi.Show(strings.Join(st.IgnoredExcludes, ", "))))
	}
	e.say("\nNot covered: everything outside the folders above is not backed up, and neither is anything a skip rule leaves out.")
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// edit changes one of the two lists (paths or excludes) and saves it.
// change returns the new list, or a refusal.
func (e *env) edit(field string, change func(cur []string, st *agentapi.Status) ([]string, []string, error)) error {
	st, err := e.getStatus()
	if err != nil {
		return failText(err, "The settings could not be read", "Nothing was changed.")
	}
	cur := st.Config.Paths
	if field == "excludes" {
		cur = st.Config.Excludes
	}
	next, done, err := change(slices.Clone(cur), st)
	if err != nil {
		return err
	}
	saved, err := e.save(map[string]any{field: next})
	if err != nil {
		return err
	}
	if e.JSON {
		list := saved.Paths
		if field == "excludes" {
			list = saved.Excludes
		}
		e.emit(map[string]any{field: nonNil(list), "done": nonNil(done)})
		return nil
	}
	for _, d := range done {
		e.say("%s", d)
	}
	return nil
}

func (e *env) save(patch map[string]any) (*agent.Config, error) {
	var saved *agent.Config
	err := e.call(15*time.Second, func(ctx context.Context) (err error) { saved, err = e.c.SetConfig(ctx, patch); return })
	if err != nil {
		return nil, failText(err, "Not saved", "Nothing was changed.")
	}
	return saved, nil
}

func (e *env) add(args []string) error {
	pos, err := e.parse(e.flags("add"), args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usageError("add needs at least one folder.")
	}
	var abs []string
	for _, p := range pos {
		a, err := filepath.Abs(p)
		if err != nil {
			return failure("Not saved: " + agentapi.Show(p) + " is not a usable path. Nothing was changed.")
		}
		if _, err := os.Stat(a); err != nil {
			return failure("Not saved: " + agentapi.Show(a) + " does not exist on this machine. Nothing was changed.")
		}
		abs = append(abs, a)
	}
	return e.edit("paths", func(cur []string, st *agentapi.Status) ([]string, []string, error) {
		var done []string
		for _, a := range abs {
			if slices.Contains(cur, a) || (st.Managed() != nil && slices.Contains(st.Managed().Paths, a)) {
				done = append(done, agentapi.Show(a)+" is already backed up.")
				continue
			}
			cur = append(cur, a)
			done = append(done, "Added "+agentapi.Show(a)+". It is backed up from the next backup on.")
		}
		return cur, done, nil
	})
}

func (e *env) remove(args []string) error {
	pos, err := e.parse(e.flags("remove"), args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usageError("remove needs at least one folder.")
	}
	return e.edit("paths", func(cur []string, st *agentapi.Status) ([]string, []string, error) {
		var done []string
		for _, p := range pos {
			a, _ := filepath.Abs(p)
			if !slices.Contains(cur, a) {
				if m := st.Managed(); m != nil && slices.Contains(m.Paths, a) {
					return nil, nil, failure(agentapi.Show(a) + " is chosen on the server, so it cannot be removed here; the server's dashboard decides it. Nothing was changed.")
				}
				return nil, nil, failure(agentapi.Show(a) + " is not in the list of folders (hoard folders shows it). Nothing was changed.")
			}
			cur = slices.DeleteFunc(cur, func(x string) bool { return x == a })
			done = append(done, "Stopped backing up "+agentapi.Show(a)+". Its existing backups stay on the server.")
		}
		return cur, done, nil
	})
}

func (e *env) exclude(args []string) error {
	pos, err := e.parse(e.flags("exclude"), args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usageError("exclude needs at least one pattern, for example '**/node_modules'.")
	}
	return e.edit("excludes", func(cur []string, st *agentapi.Status) ([]string, []string, error) {
		var done []string
		for _, x := range pos {
			if slices.Contains(cur, x) {
				done = append(done, "The skip rule "+agentapi.Show(x)+" is already set.")
				continue
			}
			cur = append(cur, x)
			done = append(done, "Added the skip rule "+agentapi.Show(x)+". It applies from the next backup on.")
		}
		return cur, done, nil
	})
}

func (e *env) include(args []string) error {
	pos, err := e.parse(e.flags("include"), args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usageError("include needs at least one pattern.")
	}
	return e.edit("excludes", func(cur []string, st *agentapi.Status) ([]string, []string, error) {
		var done []string
		for _, x := range pos {
			if !slices.Contains(cur, x) {
				if m := st.Managed(); m != nil && slices.Contains(m.Excludes, x) {
					return nil, nil, failure("The skip rule " + agentapi.Show(x) + " is set by the server, so it cannot be removed here. Nothing was changed.")
				}
				return nil, nil, failure("There is no skip rule " + agentapi.Show(x) + " (hoard folders shows them). Nothing was changed.")
			}
			cur = slices.DeleteFunc(cur, func(y string) bool { return y == x })
			done = append(done, "Removed the skip rule "+agentapi.Show(x)+".")
		}
		return cur, done, nil
	})
}

func (e *env) schedule(args []string) error {
	pos, err := e.parse(e.flags("schedule"), args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return usageError("schedule takes one time, HH:MM, or off.")
	}
	st, err := e.getStatus()
	if err != nil {
		return failText(err, "The settings could not be read", "")
	}
	if len(pos) == 1 {
		if s := agentapi.ManagedSchedule(st); s != "" {
			return failure(s + " Nothing was changed.")
		}
		v := pos[0]
		if v == "off" {
			v = ""
		}
		if _, err := e.save(map[string]any{"schedule": v}); err != nil {
			return err
		}
		if st, err = e.getStatus(); err != nil {
			return failText(err, "Saved, but the status could not be read", "")
		}
	}
	sched := st.Used().Schedule
	if e.JSON {
		e.emit(map[string]any{"schedule": sched, "next_run": st.NextRun, "set_by_server": agentapi.ManagedSchedule(st) != ""})
		return nil
	}
	switch {
	case sched == "":
		e.say("No schedule is set, so a backup runs only when you start one.")
	case strings.Contains(sched, ":"):
		e.say("Backups run daily at %s.", agentapi.Show(sched))
	default:
		e.say("Backups run every %s.", agentapi.Show(sched))
	}
	if st.NextRun != nil {
		e.say("Next backup: %s.", agentapi.FmtWhen(*st.NextRun))
	}
	if s := agentapi.ManagedSchedule(st); s != "" {
		e.say("%s", s)
	}
	return nil
}
