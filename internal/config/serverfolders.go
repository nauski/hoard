package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ServerFolders is one named set of folders of the server itself. It is
// backed up straight to offsite storages (no hot copy) and behaves as a host
// named Name everywhere else: rows, retention, stale thresholds, browse.
type ServerFolders struct {
	Name     string   `json:"name"`
	Paths    []string `json:"paths"`
	Excludes []string `json:"excludes,omitempty"`
	Schedule string   `json:"schedule"` // "HH:MM"; empty = only manual
	Storages []string `json:"storages"` // offsite storage ids; empty = the set is off
}

var (
	folderSetName = regexp.MustCompile(`^[a-z0-9-]{1,63}$`)
	hhmm          = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
)

// ServerFolder returns the folder set called name.
func (c *Config) ServerFolder(name string) (ServerFolders, bool) {
	for _, f := range c.ServerFolders {
		if f.Name == name {
			return f, true
		}
	}
	return ServerFolders{}, false
}

// ServerFolderNames lists the folder set names in config order.
func (c *Config) ServerFolderNames() []string {
	names := make([]string, 0, len(c.ServerFolders))
	for _, f := range c.ServerFolders {
		names = append(names, f.Name)
	}
	return names
}

// ServerFoldersOn lists the folder sets stored on storage id.
func (c *Config) ServerFoldersOn(storageID string) []ServerFolders {
	var out []ServerFolders
	for _, f := range c.ServerFolders {
		if slices.Contains(f.Storages, storageID) {
			out = append(out, f)
		}
	}
	return out
}

// ErrOutsideRoot is the one answer for every path that is not inside the
// source root, whatever is (or is not) at that path, so the root cannot be
// used to map the rest of the server.
var ErrOutsideRoot = errors.New("this folder is outside the source root")

func inside(base, p string) bool {
	return p == base || strings.HasPrefix(p, strings.TrimSuffix(base, "/")+"/")
}

// gate cleans p and decides lexically, without touching p, whether it is
// root or below it. It returns the cleaned path and the resolved root.
func gate(root, p string) (cp, rr string, err error) {
	if root == "" {
		return "", "", errors.New("no source root is configured (set HOARD_SOURCE_ROOT on the server)")
	}
	if !filepath.IsAbs(p) {
		return "", "", fmt.Errorf("path %q is not absolute", p)
	}
	rr, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", fmt.Errorf("source root %q cannot be read", root)
	}
	cp = filepath.Clean(p)
	if !inside(filepath.Clean(root), cp) && !inside(rr, cp) {
		return "", "", ErrOutsideRoot
	}
	return cp, rr, nil
}

// leavesRoot reports whether p, which could not be resolved, leads outside the
// resolved root rr: the deepest ancestor that resolves decides, and a link that
// cannot be resolved (dangling, loop) is judged by where it points.
func leavesRoot(rr, p string, depth int) bool {
	for a := p; ; a = filepath.Dir(a) {
		if rp, err := filepath.EvalSymlinks(a); err == nil {
			return !inside(rr, rp)
		}
		if fi, err := os.Lstat(a); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			t, err := os.Readlink(a)
			if err != nil || depth >= 40 {
				return true
			}
			if !filepath.IsAbs(t) {
				t = filepath.Join(filepath.Dir(a), t)
			}
			return leavesRoot(rr, filepath.Clean(t), depth+1)
		}
		if a == filepath.Dir(a) {
			return true
		}
	}
}

// ResolveInRoot returns p with its symlinks resolved when p is an existing
// directory inside root (root itself counts). Containment is decided on the
// cleaned path first, without touching it; then again on the resolved path, so
// a symlink that leads out of root is refused with the same ErrOutsideRoot.
func ResolveInRoot(root, p string) (string, error) {
	cp, rr, err := gate(root, p)
	if err != nil {
		return "", err
	}
	rp, err := filepath.EvalSymlinks(cp)
	if err != nil {
		if leavesRoot(rr, cp, 0) {
			return "", ErrOutsideRoot
		}
		return "", fmt.Errorf("folder %q does not exist", p)
	}
	if !inside(rr, rp) {
		return "", ErrOutsideRoot
	}
	if fi, err := os.Stat(rp); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%q is not a folder", p)
	}
	return rp, nil
}

// CheckFolder reports whether p can be a folder of a folder set: an existing
// directory inside root (see ResolveInRoot) that is not itself a symbolic
// link. restic stores a selected link as the link alone, so such a folder
// would back up nothing. Links earlier in the path are judged by where they
// lead, as before.
func CheckFolder(root, p string) error {
	cp, rr, err := gate(root, p)
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(cp); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		if leavesRoot(rr, cp, 0) {
			return ErrOutsideRoot
		}
		return fmt.Errorf("folder %q is a symbolic link; select the folder it points to instead", p)
	}
	_, err = ResolveInRoot(root, p)
	return err
}

// ValidateServerFolders checks a list of folder sets that is about to replace
// c.ServerFolders. takenHosts are the hosts present in a hot repository; a
// set may not reuse one of them or the name of an enrolled client. A path the
// set of the same name already has is not checked again (see the job, which
// re-checks every path before each run).
func (c *Config) ValidateServerFolders(sets []ServerFolders, takenHosts []string) error {
	seen := map[string]bool{}
	for _, f := range sets {
		if !folderSetName.MatchString(f.Name) {
			return fmt.Errorf("folder set name %q must be 1 to 63 characters of a-z, 0-9 and -", f.Name)
		}
		if seen[f.Name] {
			return fmt.Errorf("folder set name %q is used twice", f.Name)
		}
		seen[f.Name] = true
		if _, isClient := c.Clients[f.Name]; isClient || slices.Contains(takenHosts, f.Name) {
			return fmt.Errorf("folder set %q: a client with this name already exists", f.Name)
		}
		if len(f.Paths) == 0 {
			return fmt.Errorf("folder set %q needs at least one folder", f.Name)
		}
		old, _ := c.ServerFolder(f.Name)
		for _, p := range f.Paths {
			if slices.Contains(old.Paths, p) {
				continue
			}
			if err := CheckFolder(c.SourceRoot, p); err != nil {
				return fmt.Errorf("folder set %q: %w", f.Name, err)
			}
		}
		if f.Schedule != "" && !hhmm.MatchString(f.Schedule) {
			return fmt.Errorf("folder set %q: schedule %q is not HH:MM", f.Name, f.Schedule)
		}
		for i, id := range f.Storages {
			if _, ok := c.OffsiteByID(id); !ok {
				return fmt.Errorf("folder set %q: unknown offsite storage %q", f.Name, id)
			}
			if slices.Contains(f.Storages[:i], id) {
				return fmt.Errorf("folder set %q: offsite storage %q is listed twice", f.Name, id)
			}
		}
	}
	return nil
}

// PruneServerFolderStorages drops storage ids that no longer exist from every
// folder set. It builds new slices: the previous config is still being read.
func (c *Config) PruneServerFolderStorages() {
	if len(c.ServerFolders) == 0 {
		return
	}
	ids := c.OffsiteIDs()
	out := make([]ServerFolders, len(c.ServerFolders))
	for i, f := range c.ServerFolders {
		f.Storages = slices.DeleteFunc(slices.Clone(f.Storages), func(id string) bool { return !slices.Contains(ids, id) })
		out[i] = f
	}
	c.ServerFolders = out
}

// OwnDataExcludes returns hoard's own directories (the hot repositories and
// the directory of the state file) that lie under one of paths, so a folder
// set never backs up hoard's own data. Paths are compared as strings.
func (c *Config) OwnDataExcludes(paths []string) []string {
	var own []string
	if c.Hot.Repository != "" && !strings.Contains(c.Hot.Repository, ":") {
		own = append(own, c.Hot.Repository, c.ReposDir())
	}
	if c.StatePath != "" {
		own = append(own, filepath.Dir(c.StatePath))
	}
	var out []string
	for _, d := range own {
		d = filepath.Clean(d)
		for _, p := range paths {
			p = filepath.Clean(p)
			if (d == p || p == "/" || strings.HasPrefix(d, p+"/")) && !slices.Contains(out, d) {
				out = append(out, d)
			}
		}
	}
	return out
}
