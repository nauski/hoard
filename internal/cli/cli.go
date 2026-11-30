// Package cli is the command line of `hoard`: one-shot commands against the
// running agent's local API. Plain sentences and aligned tables, or one JSON
// document per command with --json.
package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nauski/hoard/internal/agentapi"
)

// Exit codes.
const (
	ExitOK          = 0
	ExitFailed      = 1
	ExitUsage       = 2
	ExitUnreachable = 3
)

const Usage = `usage: hoard [--agent URL] [--json] [--version] [command]

With no command on a terminal, hoard opens the terminal UI.

  status                       last backup, next run, running job, problems
  backup [--wait=false]        start a backup and show its progress (Ctrl-C detaches)
  pause | resume               pause or resume the running backup
  stop [--yes]                 stop the running backup
  folders                      the folders that are backed up, and the skip rules
  add PATH...                  back up these folders too
  remove PATH...               stop backing up a folder (its backups stay)
  exclude PATTERN...           add skip rules
  include PATTERN...           remove skip rules
  schedule [HH:MM|off]         show or set the daily backup time
  versions                     list the backups of this machine
  ls [PATH] [--at ID|DATE]     list a folder inside a backup (default: the newest)
  find NAME                    which backups have a file, and since when it is missing
  restore PATH [--at ID|DATE] [--to DIR] [--inplace [--yes]]
                               restore a file or folder (default: next to the original)

--agent defaults to $HOARD_AGENT or ` + agentapi.DefaultAgent + `.
`

// Options are the global flags plus what main knows about the terminal.
type Options struct {
	Agent   string
	JSON    bool
	Version bool
	TTY     bool // stdout is a terminal
	InTTY   bool // stdin is a terminal: questions can be asked
}

// ParseGlobal reads the flags before the command.
func ParseGlobal(args []string) (Options, []string, error) {
	o := Options{Agent: os.Getenv("HOARD_AGENT")}
	fs := flag.NewFlagSet("hoard", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.Agent, "agent", o.Agent, "")
	fs.BoolVar(&o.JSON, "json", false, "")
	fs.BoolVar(&o.Version, "version", false, "")
	if err := fs.Parse(args); err != nil {
		return o, nil, err
	}
	if o.Agent == "" {
		o.Agent = agentapi.DefaultAgent
	}
	return o, fs.Args(), nil
}

type usageError string

func (e usageError) Error() string { return string(e) }

// failure is a refusal or failure already said in words; exit code 1.
type failure string

func (e failure) Error() string { return string(e) }

type env struct {
	Options
	ctx   context.Context
	c     *agentapi.Client
	out   io.Writer
	in    *bufio.Reader
	color bool
}

// Run executes one command and returns the exit code.
func Run(ctx context.Context, o Options, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	e := &env{Options: o, ctx: ctx, out: stdout, in: bufio.NewReader(stdin)}
	e.color = o.TTY && os.Getenv("NO_COLOR") == ""
	if len(args) == 0 {
		args = []string{"status"}
	}
	cmds := map[string]func([]string) error{
		"status": e.status, "backup": e.backup, "pause": e.control("pause"), "resume": e.control("resume"), "stop": e.stop,
		"folders": e.folders, "add": e.add, "remove": e.remove, "exclude": e.exclude, "include": e.include, "schedule": e.schedule,
		"versions": e.versions, "ls": e.ls, "find": e.find, "restore": e.restore,
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stdout, Usage)
		return ExitOK
	}
	cmd, ok := cmds[args[0]]
	var err error
	if !ok {
		err = usageError("there is no command " + agentapi.Show(args[0]) + ".")
	} else {
		err = cmd(args[1:])
	}
	if err == nil {
		return ExitOK
	}
	code, msg := ExitFailed, err.Error()
	var ue usageError
	switch {
	case errors.As(err, &ue):
		code = ExitUsage
	case agentapi.Unreachable(err) && ctx.Err() == nil:
		code = ExitUnreachable
		msg = "The hoard agent at " + agentapi.Mask(e.Agent) + " is not answering. Start it with: systemctl --user start hoard-agent"
	}
	if msg == "" { // already said
		return code
	}
	if e.JSON {
		e.emit(map[string]any{"error": msg, "exit": code})
	} else {
		fmt.Fprintln(stderr, msg)
		if code == ExitUsage {
			fmt.Fprint(stderr, "\n"+Usage)
		}
	}
	return code
}

// flags returns a flag set for a command that also takes the global flags.
func (e *env) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&e.JSON, "json", e.JSON, "")
	fs.StringVar(&e.Agent, "agent", e.Agent, "")
	return fs
}

// parse reads flags anywhere among the arguments and returns the others.
func (e *env) parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, usageError(fs.Name() + ": " + err.Error())
		}
		args = fs.Args()
		if len(args) == 0 {
			e.c = agentapi.New(e.Agent)
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// call runs fn with a time limit (0 = none, for calls that read the server's storage).
func (e *env) call(limit time.Duration, fn func(ctx context.Context) error) error {
	ctx := e.ctx
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	return fn(ctx)
}

func (e *env) emit(v any) {
	enc := json.NewEncoder(e.out)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func (e *env) say(format string, a ...any) {
	if !e.JSON {
		fmt.Fprintf(e.out, format+"\n", a...)
	}
}

// paint colours s on a terminal: ok, warn, bad, run, muted.
func (e *env) paint(state, s string) string {
	if !e.color {
		return s
	}
	codes := map[string]string{"ok": "38;2;91;214;138", "warn": "38;2;242;184;75", "bad": "38;2;255;107;107", "run": "38;2;79;209;197", "muted": "38;2;159;176;192", "bold": "1"}
	if c, ok := codes[state]; ok {
		return "\x1b[" + c + "m" + s + "\x1b[0m"
	}
	return s
}

// failText puts a failed request into words, like the web page.
func failText(err error, lead, tail string) error {
	if agentapi.Unreachable(err) {
		return err
	}
	reason := agentapi.Show(err.Error())
	var s string
	switch agentapi.StatusOf(err) {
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
	return failure(s)
}

// ask asks a yes/no question on the terminal; anything but y/yes is no.
func (e *env) ask(q string) bool {
	fmt.Fprint(e.out, q+" [y/N] ")
	l, _ := e.in.ReadString('\n')
	l = strings.ToLower(strings.TrimSpace(l))
	return l == "y" || l == "yes"
}

// canAsk reports whether a question can be put to a person.
func (e *env) canAsk() bool { return e.InTTY && !e.JSON }
