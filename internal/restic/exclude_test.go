package restic

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nauski/hoard/internal/config"
)

// oddNames are file names that mean something to restic's exclude patterns.
// Removing one of them must remove only that file, never a sibling it would
// match as a pattern.
var oddNames = []string{"*", "a*b", "axb", "a?b", "r[1].txt", "r1.txt", `back\slash`, "backxslash", "plain", "**", "$HOME", "!bang"}

// globRepo backs up one file per odd name plus a folder "d[1]" (with a file)
// next to "d1", and returns the client and the fixture root.
func globRepo(t *testing.T) (*Client, string) {
	t.Helper()
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	src := t.TempDir()
	for _, n := range oddNames {
		if err := os.WriteFile(filepath.Join(src, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"d[1]", "d1"} {
		if err := os.MkdirAll(filepath.Join(src, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, d, "in.txt"), []byte(d), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := New("restic", config.Repo{Repository: t.TempDir(), Password: "test"})
	ctx := context.Background()
	if err := c.EnsureInit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Backup(ctx, []string{src}, nil, "h", nil, BackupHooks{}); err != nil {
		t.Fatal(err)
	}
	return c, src
}

// remaining lists every path in the repository's only snapshot.
func remaining(t *testing.T, c *Client) []string {
	t.Helper()
	snaps, err := c.Snapshots(context.Background())
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots: %v (%d)", err, len(snaps))
	}
	var out []string
	for _, d := range []string{"", "d[1]", "d1"} {
		entries, err := c.Ls(context.Background(), snaps[0].ID, filepath.Join(snaps[0].Paths[0], d))
		if err != nil {
			continue // the folder was removed
		}
		for _, e := range entries {
			rel, _ := filepath.Rel(snaps[0].Paths[0], e.Path)
			out = append(out, rel)
		}
	}
	return out
}

func allPaths() []string {
	all := append([]string{}, oddNames...)
	return append(all, "d[1]", "d1", "d[1]/in.txt", "d1/in.txt")
}

// TestRewriteExcludeIsLiteral removes each odd name, through both wrappers,
// and checks by listing that only that name (and, for a folder, what is in
// it) is gone.
func TestRewriteExcludeIsLiteral(t *testing.T) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	for _, name := range append(slices.Clone(oddNames), "d[1]") {
		for _, oneSnap := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/all", true: "/one"}[oneSnap], func(t *testing.T) {
				t.Parallel()
				c, src := globRepo(t)
				ctx := context.Background()
				target := filepath.Join(src, name)
				var err error
				if oneSnap {
					snaps, _ := c.Snapshots(ctx)
					_, err = c.RewriteExcludePathSnap(ctx, snaps[0].ID, target)
				} else {
					_, err = c.RewriteExcludePath(ctx, "h", target)
				}
				if err != nil {
					t.Fatalf("rewrite: %v", err)
				}
				var want []string
				for _, p := range allPaths() {
					if p != name && filepath.Dir(p) != name {
						want = append(want, p)
					}
				}
				got := remaining(t, c)
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Fatalf("removing %q left %q, want %q", name, got, want)
				}
			})
		}
	}
}

// TestRewriteExcludeRefusesBadPaths: nothing reaches restic for a path that
// is empty, "/", relative, not clean or holds a NUL or a newline.
func TestRewriteExcludeRefusesBadPaths(t *testing.T) {
	c := New("/nonexistent/restic", config.Repo{Repository: "/nonexistent", Password: "x"})
	for _, p := range []string{"", "rel/path", "/a\x00b", "/a\nb", "/", "/a/../b", "/a//b", "/a/."} {
		if _, err := c.RewriteExcludePath(context.Background(), "h", p); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("RewriteExcludePath(%q) = %v, want ErrUnsafePath", p, err)
		}
		if _, err := c.RewriteExcludePathSnap(context.Background(), "abc", p); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("RewriteExcludePathSnap(%q) = %v, want ErrUnsafePath", p, err)
		}
	}
}

// TestRestoreSubpathIsLiteral restores one odd name as the subpath and checks
// that exactly that name (and, for a folder, what is in it) came back.
func TestRestoreSubpathIsLiteral(t *testing.T) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not on PATH")
	}
	c, src := globRepo(t)
	for _, name := range []string{"r[1].txt", "*", "**", "a*b", "d[1]"} {
		t.Run(name, func(t *testing.T) {
			target := t.TempDir()
			if _, _, err := c.Restore(context.Background(), "latest", filepath.Join(src, name), target, "always", false, RestoreHooks{}); err != nil {
				t.Fatalf("restore: %v", err)
			}
			var got []string
			root := filepath.Join(target, src)
			filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() {
					rel, _ := filepath.Rel(root, p)
					got = append(got, rel)
				}
				return nil
			})
			want := []string{name}
			if name == "d[1]" {
				want = []string{"d[1]/in.txt"}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("restoring %q gave %q, want %q", name, got, want)
			}
		})
	}
}
