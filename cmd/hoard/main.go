// Command hoard operates the hoard agent of this machine from a terminal:
// one-shot commands (hoard help lists them), or with no command a full-screen
// terminal UI. It talks only to the running agent's local API.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/nauski/hoard/internal/cli"
	"github.com/nauski/hoard/internal/tui"
	"github.com/nauski/hoard/internal/version"
)

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func main() {
	o, args, err := cli.ParseGlobal(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprint(os.Stderr, "\n"+cli.Usage)
		os.Exit(cli.ExitUsage)
	}
	if o.Version {
		fmt.Println("hoard", version.Version)
		return
	}
	o.TTY, o.InTTY = isTerminal(os.Stdout), isTerminal(os.Stdin)
	if len(args) == 0 && o.TTY && o.InTTY && !o.JSON {
		if err := tui.Run(o.Agent); err != nil {
			fmt.Fprintln(os.Stderr, "The terminal UI stopped:", err)
			os.Exit(cli.ExitFailed)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, o, args, os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
