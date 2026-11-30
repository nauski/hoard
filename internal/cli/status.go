package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nauski/hoard/internal/agent"
	"github.com/nauski/hoard/internal/agentapi"
	"github.com/nauski/hoard/internal/restic"
)

func (e *env) getStatus() (*agentapi.Status, error) {
	var st *agentapi.Status
	err := e.call(15*time.Second, func(ctx context.Context) (err error) { st, err = e.c.Status(ctx); return })
	return st, err
}

// backups reads the list of backups; the error is kept as words, as the web page does.
func (e *env) backups(limit time.Duration) ([]restic.Snapshot, string) {
	var snaps []restic.Snapshot
	err := e.call(limit, func(ctx context.Context) (err error) { snaps, err = e.c.Snapshots(ctx); return })
	if err != nil {
		return nil, err.Error()
	}
	if snaps == nil {
		snaps = []restic.Snapshot{}
	}
	return snaps, ""
}

func (e *env) status(args []string) error {
	if _, err := e.parse(e.flags("status"), args); err != nil {
		return err
	}
	st, err := e.getStatus()
	if err != nil {
		return failText(err, "The status could not be read", "")
	}
	var snaps []restic.Snapshot
	snapsErr := ""
	if !st.Live.Running {
		snaps, snapsErr = e.backups(30 * time.Second)
	}
	head, dot := agentapi.Headline(st, snaps, snapsErr)
	problems := agentapi.Problems(st, snaps, snapsErr)
	if e.JSON {
		doc := map[string]any{
			"headline": head, "state": dot, "lead": agentapi.Lead(st), "version": st.Version, "host": st.Config.Host,
			"server": agentapi.ServerWords(st.Config.Repository), "next_run": st.NextRun, "problems": problems,
			"running": st.Live.Running, "live": st.Live, "last_backup": st.LastBackup(), "backups_error": snapsErr,
		}
		if o := agentapi.Offsite(st); o != nil {
			doc["offsite"] = o
		}
		if len(snaps) > 0 {
			doc["newest_backup"] = snaps[0]
		}
		if problems == nil {
			doc["problems"] = []agentapi.Problem{}
		}
		e.emit(doc)
		return nil
	}
	e.say("%s %s", e.paint(dot, "●"), e.paint("bold", head))
	e.say("%s", agentapi.Lead(st))
	if st.Live.Running {
		e.say("\n%s", progressLine(st.Live))
	}
	if lr := st.LastBackup(); lr != nil && !st.Live.Running {
		e.say("\nLast backup: %s", lastWords(lr))
	} else if len(snaps) > 0 && !st.Live.Running {
		s := snaps[0]
		line := "made " + agentapi.FmtWhen(s.Time)
		if s.Summary != nil {
			line += ", " + agentapi.Plural(s.Summary.TotalFilesProcessed, "file", "files") + ", " + agentapi.FmtBytes(s.Summary.TotalBytesProcessed)
		}
		e.say("\nNewest backup on the server: %s.", line)
	}
	if lr := st.LastRun; lr.Kind == "restore" && !st.Live.Running {
		e.say("\nLast restore: %s %s: %s", map[bool]string{true: "finished", false: "failed"}[lr.OK], agentapi.FmtWhen(lr.EndedAt), agentapi.Show(lr.Message))
	}
	if len(problems) > 0 {
		e.say("\n%s", e.paint("bad", "Problems:"))
		for _, p := range problems {
			e.say("  - %s\n    Next step: %s", p.Text, p.Next)
		}
	}
	return nil
}

// lastWords sums up a finished run in one line.
func lastWords(lr *agent.RunResult) string {
	took := ""
	if lr.EndedAt.After(lr.StartedAt) {
		took = " (took " + agentapi.FmtDur(int(lr.EndedAt.Sub(lr.StartedAt).Seconds())) + ")"
	}
	when := agentapi.FmtWhen(lr.EndedAt) + took
	switch {
	case agentapi.Stopped(lr):
		return "stopped before it finished, " + when + ". What was already sent stays on the server."
	case !lr.OK:
		msg := agentapi.ResticMessage(lr.Message)
		if msg == "" {
			msg = lr.Message
		}
		return "failed, " + when + ": " + agentapi.Show(msg)
	}
	out := "finished " + when
	if sm := lr.Summary; sm != nil {
		out += fmt.Sprintf(", %s, %s, %s new files, %s new data stored", agentapi.Plural(sm.TotalFiles, "file", "files"), agentapi.FmtBytes(sm.TotalBytes), agentapi.FmtNum(sm.FilesNew), agentapi.FmtBytes(sm.DataAddedPacked))
		if n := max(sm.WarningCount, len(lr.Warnings)); n > 0 {
			out += ", but " + agentapi.Plural(n, "file", "files") + " could not be read"
		}
	}
	return out + "."
}

// progressLine is one line of progress: bar, files, bytes, speed, time left.
func progressLine(l agent.Live) string {
	what := "Backing up"
	if l.Kind == "restore" {
		what = "Restoring"
	}
	if l.Paused {
		what += " (paused)"
	}
	p := l.Progress
	if p == nil {
		return what + ": starting…"
	}
	pct := int(p.PercentDone*100 + 0.5)
	n := pct / 5
	parts := []string{fmt.Sprintf("%s %3d%% [%s%s]", what, pct, strings.Repeat("#", n), strings.Repeat(".", 20-n))}
	if p.TotalFiles > 0 {
		parts = append(parts, agentapi.FmtNum(p.FilesDone)+" of "+agentapi.FmtNum(p.TotalFiles)+" files")
	} else {
		parts = append(parts, agentapi.FmtNum(p.FilesDone)+" files")
	}
	parts = append(parts, agentapi.FmtBytes(p.BytesDone)+" read")
	if p.SecondsElapsed >= 5 && p.BytesDone > 0 {
		parts = append(parts, agentapi.FmtBytes(p.BytesDone/uint64(p.SecondsElapsed))+"/s")
	}
	if p.SecondsRemaining > 0 {
		parts = append(parts, "about "+agentapi.FmtDur(p.SecondsRemaining)+" left")
	}
	return strings.Join(parts, " · ")
}

func (e *env) backup(args []string) error {
	fs := e.flags("backup")
	wait := fs.Bool("wait", true, "")
	if pos, err := e.parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usageError("backup takes no arguments.")
	}
	started := time.Now()
	if err := e.call(15*time.Second, e.c.Backup); err != nil {
		return failText(err, "The backup was not started", "")
	}
	if !*wait {
		if e.JSON {
			e.emit(map[string]any{"started": true})
		}
		e.say("The agent started the backup. hoard status shows how it goes.")
		return nil
	}
	e.say("The agent started the backup. Ctrl-C stops watching; the backup continues.")
	seen, lastPrint := false, time.Time{}
	for {
		select {
		case <-e.ctx.Done():
			return e.detached()
		case <-time.After(time.Second):
		}
		st, err := e.getStatus()
		if e.ctx.Err() != nil {
			return e.detached()
		}
		if err != nil {
			return failText(err, "The status could not be read", "The backup may still be running; hoard status shows it.")
		}
		if st.Live.Running {
			seen = true
			if !e.JSON {
				if e.TTY {
					fmt.Fprint(e.out, "\r\x1b[2K"+progressLine(st.Live))
				} else if time.Since(lastPrint) >= 10*time.Second {
					fmt.Fprintln(e.out, progressLine(st.Live))
					lastPrint = time.Now()
				}
			}
			continue
		}
		if !seen && time.Since(started) < 5*time.Second {
			continue
		}
		if e.TTY && !e.JSON {
			fmt.Fprint(e.out, "\r\x1b[2K")
		}
		lr := st.LastBackup()
		if lr == nil || lr.StartedAt.Before(started.Add(-3*time.Second)) {
			return failure("The backup was accepted, but the agent has recorded no result for it. Look at hoard status before trying again.")
		}
		if e.JSON {
			e.emit(map[string]any{"started": true, "result": lr})
		} else {
			e.say("Backup %s", lastWords(lr))
		}
		if !lr.OK {
			return failure("")
		}
		return nil
	}
}

func (e *env) detached() error {
	if e.JSON {
		e.emit(map[string]any{"started": true, "detached": true})
	} else {
		fmt.Fprintln(e.out, "\nStopped watching. The backup continues on the agent; hoard status shows how it goes.")
	}
	return nil
}

func (e *env) control(action string) func([]string) error {
	return func(args []string) error {
		if _, err := e.parse(e.flags(action), args); err != nil {
			return err
		}
		if err := e.call(15*time.Second, func(ctx context.Context) error { return e.c.Control(ctx, action) }); err != nil {
			if agentapi.StatusOf(err) == 409 {
				return failure("Nothing is running, so there is nothing to " + action + ".")
			}
			return failText(err, "Not done", "")
		}
		done := map[string]string{"pause": "Paused. The backup continues when you resume it.", "resume": "Resumed.", "cancel": "Stop requested. It ends within a few seconds. What was already sent stays on the server; the next backup continues from there."}[action]
		if e.JSON {
			e.emit(map[string]any{"done": action})
		}
		e.say("%s", done)
		return nil
	}
}

func (e *env) stop(args []string) error {
	fs := e.flags("stop")
	yes := fs.Bool("yes", false, "")
	if _, err := e.parse(fs, args); err != nil {
		return err
	}
	st, err := e.getStatus()
	if err != nil {
		return failText(err, "The status could not be read", "Nothing was stopped.")
	}
	if !st.Live.Running {
		return failure("Nothing is running. Nothing was stopped.")
	}
	if !*yes {
		if !e.canAsk() {
			return usageError("stop asks first; when not run on a terminal it needs --yes.")
		}
		q := "Stop this backup? What was already sent stays on the server; the next backup continues from there."
		if st.Live.Kind == "restore" {
			q = "Stop this restore? It stops where it is; the files already written stay."
		}
		if !e.ask(q) {
			e.say("Nothing was stopped.")
			return nil
		}
	}
	return e.control("cancel")(nil)
}
