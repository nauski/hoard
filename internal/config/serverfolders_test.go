package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// folderCfg returns a config whose source root holds directories a and b/c, a
// regular file "file" and a symlink "escape" that points outside the root.
func folderCfg(t *testing.T) (*Config, string) {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"a", "b/c"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	return &Config{
		SourceRoot: root,
		Offsite:    []Offsite{{ID: "box", Label: "Box"}, {ID: "e2", Label: "E2"}},
		Clients:    map[string]Client{"laptop": {}},
	}, root
}

func TestValidateServerFolders(t *testing.T) {
	c, root := folderCfg(t)
	a := filepath.Join(root, "a")
	good := ServerFolders{Name: "nas-1", Paths: []string{a, filepath.Join(root, "b", "c")}, Schedule: "06:00", Storages: []string{"box"}}
	if err := c.ValidateServerFolders([]ServerFolders{good}, nil); err != nil {
		t.Fatalf("valid set rejected: %v", err)
	}
	if err := c.ValidateServerFolders([]ServerFolders{{Name: "manual", Paths: []string{root}}}, nil); err != nil {
		t.Fatalf("set without schedule and storages, on the root itself, rejected: %v", err)
	}
	with := func(mut func(*ServerFolders)) []ServerFolders {
		f := good
		f.Paths = append([]string(nil), good.Paths...)
		f.Storages = append([]string(nil), good.Storages...)
		mut(&f)
		return []ServerFolders{f}
	}
	bad := map[string][]ServerFolders{
		"upper case name":    with(func(f *ServerFolders) { f.Name = "NAS" }),
		"underscore in name": with(func(f *ServerFolders) { f.Name = "my_nas" }),
		"empty name":         with(func(f *ServerFolders) { f.Name = "" }),
		"name too long":      with(func(f *ServerFolders) { f.Name = strings.Repeat("a", 64) }),
		"duplicate name":     {good, good},
		"name of a client":   with(func(f *ServerFolders) { f.Name = "laptop" }),
		"name of a hot host": with(func(f *ServerFolders) { f.Name = "desk" }),
		"no paths":           with(func(f *ServerFolders) { f.Paths = nil }),
		"relative path":      with(func(f *ServerFolders) { f.Paths = []string{"a"} }),
		"outside the root":   with(func(f *ServerFolders) { f.Paths = []string{t.TempDir()} }),
		"dot-dot out":        with(func(f *ServerFolders) { f.Paths = []string{root + "/../"} }),
		"symlink out":        with(func(f *ServerFolders) { f.Paths = []string{filepath.Join(root, "escape")} }),
		"missing directory":  with(func(f *ServerFolders) { f.Paths = []string{filepath.Join(root, "nope")} }),
		"a file":             with(func(f *ServerFolders) { f.Paths = []string{filepath.Join(root, "file")} }),
		"unknown storage":    with(func(f *ServerFolders) { f.Storages = []string{"nope"} }),
		"storage twice":      with(func(f *ServerFolders) { f.Storages = []string{"box", "box"} }),
		"schedule 6:00":      with(func(f *ServerFolders) { f.Schedule = "6:00" }),
		"schedule 25:00":     with(func(f *ServerFolders) { f.Schedule = "25:00" }),
	}
	for name, sets := range bad {
		if err := c.ValidateServerFolders(sets, []string{"desk"}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestValidateServerFoldersNeedsSourceRoot(t *testing.T) {
	c, root := folderCfg(t)
	c.SourceRoot = ""
	err := c.ValidateServerFolders([]ServerFolders{{Name: "nas", Paths: []string{filepath.Join(root, "a")}}}, nil)
	if err == nil || !strings.Contains(err.Error(), "no source root is configured") {
		t.Fatalf("err = %v, want it to say no source root is configured", err)
	}
}

// A path the set already has is not checked again: a dataset that is not
// mounted right now must not block saving unrelated settings.
func TestValidateServerFoldersKeepsStoredPaths(t *testing.T) {
	c, root := folderCfg(t)
	gone := filepath.Join(root, "gone")
	c.ServerFolders = []ServerFolders{{Name: "nas", Paths: []string{gone}}}
	if err := c.ValidateServerFolders([]ServerFolders{{Name: "nas", Paths: []string{gone}, Schedule: "07:00"}}, nil); err != nil {
		t.Fatalf("stored path re-checked: %v", err)
	}
	if err := c.ValidateServerFolders([]ServerFolders{{Name: "other", Paths: []string{gone}}}, nil); err == nil {
		t.Fatal("a new set with a missing directory was accepted")
	}
}

func TestResolveInRoot(t *testing.T) {
	_, root := folderCfg(t)
	got, err := ResolveInRoot(root, filepath.Join(root, "b", "c"))
	if err != nil || filepath.Base(got) != "c" {
		t.Fatalf("ResolveInRoot = %q, %v", got, err)
	}
	if _, err := ResolveInRoot("/", root); err != nil {
		t.Fatalf("root / must accept every directory: %v", err)
	}
	if _, err := ResolveInRoot(root, filepath.Join(root, "escape")); err == nil {
		t.Fatal("symlink leading out of the root accepted")
	}
}

func TestServerFolderLookups(t *testing.T) {
	c := &Config{ServerFolders: []ServerFolders{
		{Name: "nas", Storages: []string{"box"}},
		{Name: "k8s", Storages: []string{"box", "e2"}},
		{Name: "off"},
	}}
	if f, ok := c.ServerFolder("k8s"); !ok || f.Name != "k8s" {
		t.Fatalf("ServerFolder(k8s) = %+v, %v", f, ok)
	}
	if _, ok := c.ServerFolder("nope"); ok {
		t.Fatal("unknown set found")
	}
	if got := c.ServerFolderNames(); !reflect.DeepEqual(got, []string{"nas", "k8s", "off"}) {
		t.Fatalf("names = %v", got)
	}
	if got := c.ServerFoldersOn("e2"); len(got) != 1 || got[0].Name != "k8s" {
		t.Fatalf("ServerFoldersOn(e2) = %+v", got)
	}
	if got := c.ServerFoldersOn("nope"); len(got) != 0 {
		t.Fatalf("ServerFoldersOn(nope) = %+v", got)
	}
}

func TestPruneServerFolderStorages(t *testing.T) {
	before := []ServerFolders{{Name: "nas", Storages: []string{"box", "gone"}}, {Name: "k8s", Storages: []string{"gone"}}}
	c := &Config{Offsite: []Offsite{{ID: "box", Label: "Box"}}, ServerFolders: before}
	c.PruneServerFolderStorages()
	if got := c.ServerFolders[0].Storages; !reflect.DeepEqual(got, []string{"box"}) {
		t.Fatalf("nas storages = %v", got)
	}
	if got := c.ServerFolders[1].Storages; len(got) != 0 {
		t.Fatalf("k8s storages = %v", got)
	}
	// The old slice is still used by readers of the previous config: untouched.
	if !reflect.DeepEqual(before[0].Storages, []string{"box", "gone"}) {
		t.Fatalf("previous config was mutated: %v", before[0].Storages)
	}
}

func TestOwnDataExcludes(t *testing.T) {
	c := &Config{Hot: Repo{Repository: "/sources/pool/hoard/hot"}, StatePath: "/sources/pool/hoard/hoard-state.json"}
	got := c.OwnDataExcludes([]string{"/sources/pool", "/sources/other"})
	want := []string{"/sources/pool/hoard/hot", "/sources/pool/hoard/repos", "/sources/pool/hoard"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("excludes = %v, want %v", got, want)
	}
	if got := c.OwnDataExcludes([]string{"/sources/other", "/sources/pool/hoardx"}); len(got) != 0 {
		t.Fatalf("nothing lies under these paths, got %v", got)
	}
	remote := &Config{Hot: Repo{Repository: "rest:http://x/hot"}}
	if got := remote.OwnDataExcludes([]string{"/"}); len(got) != 0 {
		t.Fatalf("a remote hot repo has no directory to exclude, got %v", got)
	}
}

func TestSourceRootFromEnvOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), "hoard.json")
	if err := os.WriteFile(p, []byte(`{"hot":{"repository":"/data/hot","password":"h"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOARD_SOURCE_ROOT", "/sources/")
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.SourceRoot != "/sources" {
		t.Fatalf("SourceRoot = %q, want /sources", c.SourceRoot)
	}
	raw, _ := json.Marshal(c)
	for _, leak := range []string{"sources", "server_folders", "SourceRoot"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("saved config contains %q: %s", leak, raw)
		}
	}
}

func TestServerFoldersJSONKeys(t *testing.T) {
	var c Config
	in := `{"server_folders":[{"name":"truenas","paths":["/sources/a"],"excludes":["*.tmp"],"schedule":"06:00","storages":["hetzner"]}]}`
	if err := json.Unmarshal([]byte(in), &c); err != nil {
		t.Fatal(err)
	}
	want := ServerFolders{Name: "truenas", Paths: []string{"/sources/a"}, Excludes: []string{"*.tmp"}, Schedule: "06:00", Storages: []string{"hetzner"}}
	if len(c.ServerFolders) != 1 || !reflect.DeepEqual(c.ServerFolders[0], want) {
		t.Fatalf("parsed = %+v", c.ServerFolders)
	}
}

// The shipped example must parse and show the server_folders shape.
func TestExampleConfigHasServerFolders(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("config.example.json does not parse: %v", err)
	}
	if len(c.ServerFolders) != 2 || c.ServerFolders[0].Name != "truenas" || c.ServerFolders[1].Schedule != "04:30" {
		t.Fatalf("server_folders in the example = %+v", c.ServerFolders)
	}
	ids := c.OffsiteIDs()
	for _, f := range c.ServerFolders {
		if len(f.Paths) == 0 || !strings.HasPrefix(f.Paths[0], "/sources/") {
			t.Errorf("%s: paths = %v, want paths under /sources", f.Name, f.Paths)
		}
		for _, id := range f.Storages {
			found := false
			for _, known := range ids {
				found = found || known == id
			}
			if !found {
				t.Errorf("%s names storage %q, which the example does not define", f.Name, id)
			}
		}
	}
	if !strings.Contains(string(raw), "HOARD_SOURCE_ROOT") {
		t.Error("the example does not mention HOARD_SOURCE_ROOT")
	}
}

// restic stores a selected symlink as the link alone, so such a set would
// back up nothing: a path whose last component is a link is refused even
// when it leads to a directory inside the root.
func TestValidateServerFoldersRejectsSymlinkedFolder(t *testing.T) {
	c, root := folderCfg(t)
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(root, "a"), link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{link, link + "/"} {
		err := c.ValidateServerFolders([]ServerFolders{{Name: "nas", Paths: []string{p}}}, nil)
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("path %q: err = %v, want a refusal naming the symbolic link", p, err)
		}
	}
	// A link earlier in the path is still judged by where it resolves to.
	if err := os.Symlink(filepath.Join(root, "b"), filepath.Join(root, "viab")); err != nil {
		t.Fatal(err)
	}
	if err := c.ValidateServerFolders([]ServerFolders{{Name: "nas", Paths: []string{filepath.Join(root, "viab", "c")}}}, nil); err != nil {
		t.Fatalf("a link in the middle of the path was refused: %v", err)
	}
}

// outsideFixture builds <root>/{escape,dangling-out,dangling-in,a,b,real} and an outside dir.
func outsideFixture(t *testing.T) (root, outside string) {
	t.Helper()
	root, outside = t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "existing-file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(outside, "existing-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	for l, target := range map[string]string{
		"escape":       outside,
		"dangling-out": filepath.Join(outside, "gone"),
		"dangling-in":  filepath.Join(root, "gone"),
		"a":            filepath.Join(root, "b"),
		"b":            outside,
	} {
		if err := os.Symlink(target, filepath.Join(root, l)); err != nil {
			t.Fatal(err)
		}
	}
	return root, outside
}

func TestOutsideRootViaSymlinksIsOneAnswer(t *testing.T) {
	root, _ := outsideFixture(t)
	for _, rel := range []string{"escape", "escape/existing-file", "escape/existing-dir", "escape/missing", "escape/missing/deeper",
		"dangling-out", "dangling-out/x", "a", "a/missing"} {
		p := filepath.Join(root, rel)
		if _, err := ResolveInRoot(root, p); err != ErrOutsideRoot {
			t.Errorf("ResolveInRoot %s = %v, want ErrOutsideRoot", rel, err)
		}
		if err := CheckFolder(root, p); err != ErrOutsideRoot {
			t.Errorf("CheckFolder %s = %v, want ErrOutsideRoot", rel, err)
		}
	}
	if err := CheckFolder(root, filepath.Join(root, "dangling-in")); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("dangling link inside: %v", err)
	}
	if err := CheckFolder(root, filepath.Join(root, "real", "missing")); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("missing inside: %v", err)
	}
}
