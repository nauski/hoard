package restic

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nauski/hoard/internal/config"
)

// lockFake is a restic stand-in that logs each subcommand. `snapshots` exits
// with $CODE until `unlock` has run $FIX times ($FIX=0: never fixed).
func lockFake(t *testing.T, code, fix string) (*Client, func() []string) {
	t.Helper()
	dir := t.TempDir()
	logf, unl := filepath.Join(dir, "log"), filepath.Join(dir, "unlocks")
	script := `#!/bin/sh
for a in "$@"; do case "$a" in -*) ;; *) echo "$a" >> ` + logf + `; break ;; esac; done
case " $* " in
*" unlock "*) echo x >> ` + unl + `; exit 0 ;;
*" snapshots "*)
  n=$(cat ` + unl + ` 2>/dev/null | wc -l)
  if [ "$FIX" = 0 ] || [ "$n" -lt "$FIX" ]; then echo "the unlock command can be used to remove stale locks" >&2; exit $CODE; fi
  echo '[]' ;;
esac
exit 0
`
	bin := filepath.Join(dir, "restic")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODE", code)
	t.Setenv("FIX", fix)
	c := New(bin, config.Repo{Repository: "/r", Password: "x"}).WithLabel("R")
	return c, func() []string { b, _ := os.ReadFile(logf); return strings.Fields(string(b)) }
}

func TestLockedThenUnlockedSucceeds(t *testing.T) {
	c, log := lockFake(t, "11", "1")
	if _, err := c.Snapshots(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(log(), " "); got != "snapshots unlock snapshots" {
		t.Fatalf("calls: %s", got)
	}
}

func TestStillLockedGivesPlainWordsAfterBoundedTries(t *testing.T) {
	c, log := lockFake(t, "11", "0")
	_, err := c.Snapshots(context.Background())
	if !errors.Is(err, ErrLocked) || strings.Contains(err.Error(), "unlock") {
		t.Fatalf("err: %v", err)
	}
	if got := strings.Join(log(), " "); got != "snapshots unlock snapshots" {
		t.Fatalf("calls: %s", got)
	}
	if Plain("restic snapshots: exit status 11: the `unlock` command can be used to remove stale locks") != ErrLocked.Error() {
		t.Fatal("Plain does not map the restic text")
	}
}

func TestOtherFailureIsNotRetried(t *testing.T) {
	c, log := lockFake(t, "1", "0")
	_, err := c.Snapshots(context.Background())
	if err == nil || errors.Is(err, ErrLocked) {
		t.Fatalf("err: %v", err)
	}
	if got := strings.Join(log(), " "); got != "snapshots" {
		t.Fatalf("calls: %s", got)
	}
}
