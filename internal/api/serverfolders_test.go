package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nauski/hoard/internal/config"
	"github.com/nauski/hoard/internal/state"
)

// folderServer returns a server with storages a ("Alpha") and b ("Beta"), an
// enrolled client "laptop", a hot-repository host "desk", and a source root
// holding the directories one and two, a file, and a symlink out of the root.
func folderServer(t *testing.T) (*Server, *config.Store, *state.Store, string) {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"one", "two"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	c := twoOffsiteConfig()
	c.SourceRoot = root
	c.Clients = map[string]config.Client{"laptop": {}}
	srv, cfg, st := offsiteServer(t, c)
	st.SetClients(map[string]state.Client{"desk": {Hostname: "desk"}})
	return srv, cfg, st, root
}

func getReq(h http.HandlerFunc, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

// setsBody is a POST /api/config body holding the given folder sets.
func setsBody(t *testing.T, sets ...config.ServerFolders) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"server_folders": sets})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestBrowseListsDirectoriesOnly(t *testing.T) {
	srv, _, _, root := folderServer(t)
	for _, q := range []string{"", "?dir=" + root} {
		w := getReq(srv.handleServerBrowse, "/api/server/browse"+q)
		var got struct {
			Dir  string
			Dirs []struct{ Name, Path string }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
			t.Fatalf("%q: %d %s", q, w.Code, w.Body)
		}
		if got.Dir != root || len(got.Dirs) != 2 || got.Dirs[0].Name != "one" || got.Dirs[1].Path != filepath.Join(root, "two") {
			t.Fatalf("%q: listing = %+v, want exactly the directories one and two", q, got)
		}
		if strings.Contains(w.Body.String(), "file.txt") || strings.Contains(w.Body.String(), "escape") {
			t.Fatalf("listing leaks a file or a link out of the root: %s", w.Body)
		}
	}
}

func TestBrowseRefusesPathsOutsideTheRoot(t *testing.T) {
	srv, cfg, _, root := folderServer(t)
	for _, dir := range []string{"/", filepath.Dir(root), root + "/../", filepath.Join(root, "escape"), filepath.Join(root, "file.txt"), "one", filepath.Join(root, "nope")} {
		if w := getReq(srv.handleServerBrowse, "/api/server/browse?dir="+dir); w.Code != 400 {
			t.Errorf("dir %q: got %d %s, want 400", dir, w.Code, w.Body)
		}
	}
	cfg.Update(func(c *config.Config) { c.SourceRoot = "" })
	w := getReq(srv.handleServerBrowse, "/api/server/browse")
	if w.Code != 400 || !strings.Contains(w.Body.String(), "no source root is configured") {
		t.Fatalf("no root: %d %s", w.Code, w.Body)
	}
}

func TestBrowseNeedsTheDashboardLogin(t *testing.T) {
	srv, _, _ := authServer(t, func(c *config.Config) { c.DashboardPassword = "pw"; c.SourceRoot = t.TempDir() })
	if w := do(t, srv, http.MethodGet, "/api/server/browse", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("without login: %d", w.Code)
	}
	if w := do(t, srv, http.MethodGet, "/api/server/browse", "", func(r *http.Request) { r.SetBasicAuth("x", "pw") }); w.Code != 200 {
		t.Fatalf("with login: %d %s", w.Code, w.Body)
	}
}

func TestConfigServerFoldersRoundTrip(t *testing.T) {
	srv, cfg, _, root := folderServer(t)
	one := filepath.Join(root, "one")
	body := setsBody(t, config.ServerFolders{Name: " nas ", Paths: []string{one + "/", one, " "}, Excludes: []string{" *.tmp ", ""}, Schedule: "06:00", Storages: []string{"a"}})
	if w := post(t, srv.handleSetConfig, "/api/config", body); w.Code != 200 {
		t.Fatalf("set: %d %s", w.Code, w.Body)
	}
	want := config.ServerFolders{Name: "nas", Paths: []string{one}, Excludes: []string{"*.tmp"}, Schedule: "06:00", Storages: []string{"a"}}
	if got := cfg.Load().ServerFolders; len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("stored = %+v, want %+v", got, want)
	}
	var got struct {
		ServerFolders []config.ServerFolders `json:"server_folders"`
		SourceRoot    string                 `json:"source_root"`
	}
	w := getReq(srv.handleGetConfig, "/api/config")
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.SourceRoot != root || len(got.ServerFolders) != 1 || !reflect.DeepEqual(got.ServerFolders[0], want) {
		t.Fatalf("GET /api/config = %s", w.Body)
	}
	// A save without the key leaves the sets alone; an empty list removes them.
	post(t, srv.handleSetConfig, "/api/config", `{"alert":{"on_stale":true}}`)
	if len(cfg.Load().ServerFolders) != 1 {
		t.Fatal("sets lost by a save that did not mention them")
	}
	post(t, srv.handleSetConfig, "/api/config", `{"server_folders":[]}`)
	if len(cfg.Load().ServerFolders) != 0 {
		t.Fatal("empty list did not remove the sets")
	}
	w = getReq(srv.handleGetConfig, "/api/config")
	if !strings.Contains(w.Body.String(), `"server_folders":[]`) {
		t.Fatalf("server_folders must always be an array: %s", w.Body)
	}
}

func TestConfigRejectsBadServerFolders(t *testing.T) {
	srv, cfg, _, root := folderServer(t)
	one := filepath.Join(root, "one")
	ok := config.ServerFolders{Name: "nas", Paths: []string{one}, Storages: []string{"a"}}
	with := func(mut func(*config.ServerFolders)) string {
		f := ok
		mut(&f)
		return setsBody(t, f)
	}
	for name, body := range map[string]string{
		"bad name":          with(func(f *config.ServerFolders) { f.Name = "My NAS" }),
		"duplicate name":    setsBody(t, ok, ok),
		"enrolled client":   with(func(f *config.ServerFolders) { f.Name = "laptop" }),
		"hot host":          with(func(f *config.ServerFolders) { f.Name = "desk" }),
		"no paths":          with(func(f *config.ServerFolders) { f.Paths = nil }),
		"relative path":     with(func(f *config.ServerFolders) { f.Paths = []string{"one"} }),
		"outside the root":  with(func(f *config.ServerFolders) { f.Paths = []string{"/"} }),
		"symlink out":       with(func(f *config.ServerFolders) { f.Paths = []string{filepath.Join(root, "escape")} }),
		"missing directory": with(func(f *config.ServerFolders) { f.Paths = []string{filepath.Join(root, "nope")} }),
		"unknown storage":   with(func(f *config.ServerFolders) { f.Storages = []string{"zzz"} }),
		"bad schedule":      with(func(f *config.ServerFolders) { f.Schedule = "6am" }),
	} {
		w := post(t, srv.handleSetConfig, "/api/config", body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), `"error"`) {
			t.Errorf("%s: got %d %s, want 400 with an error", name, w.Code, w.Body)
		}
	}
	if len(cfg.Load().ServerFolders) != 0 {
		t.Fatalf("a rejected save changed the config: %+v", cfg.Load().ServerFolders)
	}
	// Without a source root nothing with paths can be saved.
	cfg.Update(func(c *config.Config) { c.SourceRoot = "" })
	w := post(t, srv.handleSetConfig, "/api/config", setsBody(t, ok))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "no source root is configured") {
		t.Fatalf("no root: %d %s", w.Code, w.Body)
	}
}

func TestRemovedStorageIsDroppedFromEverySet(t *testing.T) {
	srv, cfg, _, root := folderServer(t)
	one := filepath.Join(root, "one")
	sets := []config.ServerFolders{
		{Name: "nas", Paths: []string{one}, Storages: []string{"a", "b"}},
		{Name: "k8s", Paths: []string{one}, Storages: []string{"b"}},
	}
	if w := post(t, srv.handleSetConfig, "/api/config", setsBody(t, sets...)); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// The dashboard posts both lists; the sets still name the storage being removed.
	raw, _ := json.Marshal(map[string]any{
		"offsite":        []map[string]any{{"id": "a", "label": "Alpha", "repository": "r:a", "default": true}},
		"server_folders": sets,
	})
	if w := post(t, srv.handleSetConfig, "/api/config", string(raw)); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := cfg.Load().ServerFolders
	if !reflect.DeepEqual(got[0].Storages, []string{"a"}) || len(got[1].Storages) != 0 {
		t.Fatalf("storages after removing b = %v and %v", got[0].Storages, got[1].Storages)
	}
	// Also when only the storage list is posted.
	if w := post(t, srv.handleSetConfig, "/api/config", `{"offsite":[]}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := cfg.Load().ServerFolders; len(got) != 2 || len(got[0].Storages) != 0 {
		t.Fatalf("sets after removing every storage = %+v", got)
	}
}

func TestStatusShowsARowPerFolderSet(t *testing.T) {
	srv, cfg, st, root := folderServer(t)
	cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{
			{Name: "nas", Paths: []string{root}, Schedule: "06:00", Storages: []string{"b"}},
			{Name: "new", Paths: []string{root}},
		}
	})
	when := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	st.UpdateClients(func(m map[string]state.Client) {
		m["nas"] = state.Client{Hostname: "nas", Storage: "b", SnapshotID: "abcd1234", LastSnapshot: when, Size: 42,
			Anomaly: &state.Anomaly{PrevID: "p", NewID: "n", FilesBefore: 10, FilesAfter: 1}}
	})
	var got struct {
		Clients map[string]struct {
			Kind         string    `json:"kind"`
			Offsite      []string  `json:"offsite"`
			Schedule     string    `json:"schedule"`
			HotOnly      bool      `json:"hot_only"`
			OwnRepo      bool      `json:"own_repo"`
			Size         uint64    `json:"size"`
			SnapshotID   string    `json:"snapshot_id"`
			LastSnapshot time.Time `json:"last_snapshot"`
			Anomaly      *struct {
				FilesBefore int `json:"files_before"`
			} `json:"anomaly"`
		}
	}
	w := getReq(srv.handleStatus, "/api/status")
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	nas, fresh := got.Clients["nas"], got.Clients["new"]
	if nas.Kind != "server" || !reflect.DeepEqual(nas.Offsite, []string{"b"}) || nas.Schedule != "06:00" ||
		nas.HotOnly || nas.OwnRepo || nas.Size != 42 || nas.SnapshotID != "abcd1234" || !nas.LastSnapshot.Equal(when) ||
		nas.Anomaly == nil || nas.Anomaly.FilesBefore != 10 {
		t.Fatalf("nas row = %+v", nas)
	}
	if fresh.Kind != "server" || fresh.Offsite == nil || len(fresh.Offsite) != 0 || fresh.HotOnly || !fresh.LastSnapshot.IsZero() {
		t.Fatalf("row of a set without a backup = %+v", fresh)
	}
	if got.Clients["desk"].Kind != "" || got.Clients["laptop"].Kind != "" {
		t.Fatal("a client is marked as a server row")
	}
}

func TestServerBackupAction(t *testing.T) {
	srv, cfg, _, root := folderServer(t)
	cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "nas", Paths: []string{root}, Storages: []string{"a"}}, {Name: "off", Paths: []string{root}}}
	})
	if w := post(t, srv.handleServerBackupNow, "/api/actions/server-backup?name=nope", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown set: %d", w.Code)
	}
	if w := post(t, srv.handleServerBackupNow, "/api/actions/server-backup?name=off", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("set without storages: %d", w.Code)
	}
	w := post(t, srv.handleServerBackupNow, "/api/actions/server-backup?name=nas", "")
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"job":"server-backup:nas"`) {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
}

func TestFolderSetIsRefusedWhereOnlyAClientFits(t *testing.T) {
	srv, cfg, _, root := folderServer(t)
	cfg.Update(func(c *config.Config) {
		c.ServerFolders = []config.ServerFolders{{Name: "nas", Paths: []string{root}, Storages: []string{"a"}}}
	})
	for path, call := range map[string]struct {
		h    http.HandlerFunc
		body string
	}{
		"/api/clients/offsite": {srv.handleSetClientOffsite, `{"host":"nas","storages":[]}`},
		"/api/clients/config":  {srv.handleSetClientConfig, `{"host":"nas","settings":{"paths":["/x"]}}`},
		"/api/clients/backup":  {srv.handleClientBackup, `{"host":"nas"}`},
		"/api/restore":         {srv.handleRestore, `{"id":"abcd1234","host":"nas"}`},
		"/api/report":          {srv.handleReport, `{"host":"nas","last_result":{"ok":false,"message":"x"}}`},
		"/api/enroll/redeem":   {srv.handleEnrollRedeem, `{"token":"t","host":"nas"}`},
	} {
		if w := post(t, call.h, path, call.body); w.Code != 400 || !strings.Contains(w.Body.String(), "folder set") {
			t.Errorf("%s: got %d %s, want 400 naming the folder set", path, w.Code, w.Body)
		}
	}
	if _, ok := cfg.Load().Routing["nas"]; ok {
		t.Fatal("a routing entry was written for a folder set")
	}
	// The same calls still work for a client.
	if w := post(t, srv.handleSetClientOffsite, "/api/clients/offsite", `{"host":"desk","storages":[]}`); w.Code != 200 {
		t.Fatalf("client refused: %d %s", w.Code, w.Body)
	}
}

func TestRecoveryKitListsFolderSetsPerStorage(t *testing.T) {
	c := twoOffsiteConfig()
	c.ServerFolders = []config.ServerFolders{
		{Name: "truenas", Paths: []string{"/sources/Slow/Temp", "/sources/Slow/archive"}, Storages: []string{"b"}},
		{Name: "idle", Paths: []string{"/sources/idle"}},
	}
	kit := buildRecoveryKit(c, "0.18.0", time.Now())
	alpha, beta := strings.Index(kit, "OFFSITE: Alpha"), strings.Index(kit, "OFFSITE: Beta")
	line := strings.Index(kit, "truenas")
	if alpha < 0 || beta < alpha || line < beta {
		t.Fatalf("truenas must be listed in the Beta section:\n%s", kit)
	}
	if !strings.Contains(kit[line:], "/sources/Slow/Temp, /sources/Slow/archive") {
		t.Fatalf("paths missing:\n%s", kit)
	}
	if strings.Contains(kit, "/sources/idle") {
		t.Fatal("a set that is stored nowhere must not be listed under a storage")
	}
}

// A link is never offered, not even one that leads to a directory inside the
// root: selecting it would back up the link alone.
func TestBrowseDoesNotListSymlinks(t *testing.T) {
	srv, _, _, root := folderServer(t)
	if err := os.Symlink(filepath.Join(root, "one"), filepath.Join(root, "inside")); err != nil {
		t.Fatal(err)
	}
	w := getReq(srv.handleServerBrowse, "/api/server/browse")
	var got struct{ Dirs []struct{ Name string } }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(got.Dirs) != 2 || got.Dirs[0].Name != "one" || got.Dirs[1].Name != "two" {
		t.Fatalf("listing = %+v, want only the directories one and two (no links)", got.Dirs)
	}

	// Saving a set over the link is refused too.
	w = post(t, srv.handleSetConfig, "/api/config", setsBody(t, config.ServerFolders{Name: "nas", Paths: []string{filepath.Join(root, "inside")}}))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "symbolic link") {
		t.Fatalf("save over a link: %d %s", w.Code, w.Body)
	}
}

func TestStatusListsWaitingAndNext(t *testing.T) {
	srv, cfg, _, _ := folderServer(t)
	cfg.Update(func(c *config.Config) { c.Schedule.Mirror = "02:30" })
	w := getReq(srv.handleStatus, "/api/status")
	if !strings.Contains(w.Body.String(), `"waiting":[]`) {
		t.Fatalf("status without an empty waiting list: %s", w.Body)
	}
	var st struct {
		Next *struct {
			Job string
			At  time.Time
		} `json:"next"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Next == nil || st.Next.Job != "mirror" || st.Next.At.Format("15:04") != "02:30" {
		t.Fatalf("next = %+v, want the mirror at 02:30", st.Next)
	}
}

func TestSkipAnswersForAJobThatIsNotWaiting(t *testing.T) {
	srv, _, _, _ := folderServer(t)
	if w := post(t, srv.handleSkip, "/api/actions/skip", `{"job":"server-backup:nope"}`); w.Code != http.StatusNotFound {
		t.Fatalf("skip of a job that is not waiting: %d %s", w.Code, w.Body)
	}
	if w := post(t, srv.handleSkip, "/api/actions/skip", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("skip without a job: %d %s", w.Code, w.Body)
	}
}

func TestServerCheckAcceptsAFolderAndRefusesTheRest(t *testing.T) {
	srv, cfg, _, root := folderServer(t)
	check := func(p string) (ok bool, path, msg string) {
		w := getReq(srv.handleServerCheck, "/api/server/check?path="+url.QueryEscape(p))
		var got struct {
			OK    bool
			Path  string
			Error string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%q: %d %s", p, w.Code, w.Body)
		}
		return got.OK, got.Path, got.Error
	}
	if ok, p, _ := check(root + "/one/"); !ok || p != filepath.Join(root, "one") {
		t.Fatalf("folder refused or not cleaned: %v %q", ok, p)
	}
	for _, tc := range []struct{ p, want string }{
		{filepath.Join(root, "file.txt"), "is not a folder"},
		{filepath.Join(root, "escape"), "outside the source root"},
		{"one", "not absolute"},
		{"/", "outside the source root"},
	} {
		if ok, _, msg := check(tc.p); ok || !strings.Contains(msg, tc.want) {
			t.Errorf("%q: ok=%v error=%q, want it refused with %q", tc.p, ok, msg, tc.want)
		}
	}
	cfg.Update(func(c *config.Config) { c.SourceRoot = "" })
	if ok, _, msg := check(filepath.Join(root, "one")); ok || !strings.Contains(msg, "no source root") {
		t.Errorf("without a root: ok=%v error=%q", ok, msg)
	}
	if w := getReq(srv.handleServerCheck, "/api/server/check"); w.Code != http.StatusBadRequest {
		t.Errorf("no path: %d", w.Code)
	}
}

// Whatever lies outside the source root must not be told apart: an existing
// folder, a missing one, a link outside, a link inside that leads out, and a
// path that climbs out all get the same status and the same text.
func TestCheckAndBrowseDoNotRevealWhatLiesOutsideTheRoot(t *testing.T) {
	srv, _, _, root := folderServer(t)
	outLink := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("/etc", outLink); err != nil {
		t.Fatal(err)
	}
	paths := []string{"/etc", "/definitely/not/here", outLink, filepath.Join(root, "escape"), root + "/../x"}
	var checkWant, browseWant string
	for i, p := range paths {
		w := getReq(srv.handleServerCheck, "/api/server/check?path="+url.QueryEscape(p))
		var got struct {
			OK    bool
			Error string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.OK {
			t.Fatalf("check %q: %d %s", p, w.Code, w.Body)
		}
		bw := getReq(srv.handleServerBrowse, "/api/server/browse?dir="+url.QueryEscape(p))
		cur := strconv.Itoa(w.Code) + got.Error
		bcur := strconv.Itoa(bw.Code) + bw.Body.String()
		if i == 0 {
			checkWant, browseWant = cur, bcur
			if !strings.Contains(got.Error, "outside the source root") {
				t.Fatalf("check %q: error %q", p, got.Error)
			}
			continue
		}
		if cur != checkWant {
			t.Errorf("check %q: %q differs from %q", p, cur, checkWant)
		}
		if bcur != browseWant {
			t.Errorf("browse %q: %q differs from %q", p, bcur, browseWant)
		}
	}
	// Inside the root the specific answers remain.
	for _, tc := range []struct{ p, want string }{
		{filepath.Join(root, "nope"), "does not exist"},
		{filepath.Join(root, "file.txt"), "is not a folder"},
	} {
		w := getReq(srv.handleServerCheck, "/api/server/check?path="+url.QueryEscape(tc.p))
		if !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%q: %s, want %q", tc.p, w.Body, tc.want)
		}
	}
	if err := os.Symlink(filepath.Join(root, "one"), filepath.Join(root, "inlink")); err != nil {
		t.Fatal(err)
	}
	w := getReq(srv.handleServerCheck, "/api/server/check?path="+url.QueryEscape(filepath.Join(root, "inlink")))
	if !strings.Contains(w.Body.String(), "symbolic link") {
		t.Errorf("inside link: %s", w.Body)
	}
}

// A link inside the root that leads out must answer like any outside path,
// whether or not its target, or what lies below it, exists.
func TestSymlinksOutOfTheRootAreIndistinguishable(t *testing.T) {
	srv, _, _, root := folderServer(t)
	outside := t.TempDir()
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
		"esc":          outside,
		"dangling-out": filepath.Join(outside, "gone"),
		"dangling-in":  filepath.Join(root, "gone"),
		"a":            filepath.Join(root, "b"),
		"b":            outside,
	} {
		if err := os.Symlink(target, filepath.Join(root, l)); err != nil {
			t.Fatal(err)
		}
	}
	answer := func(rel string) (string, string, string) {
		p := url.QueryEscape(filepath.Join(root, rel))
		w := getReq(srv.handleServerCheck, "/api/server/check?path="+p)
		var got struct{ Error string }
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		bw := getReq(srv.handleServerBrowse, "/api/server/browse?dir="+p)
		return strconv.Itoa(w.Code) + got.Error, strconv.Itoa(bw.Code) + bw.Body.String(), got.Error
	}
	wantC, wantB, msg := answer("esc")
	if !strings.Contains(msg, "outside the source root") {
		t.Fatalf("esc: %q", msg)
	}
	for _, rel := range []string{"esc/existing-file", "esc/existing-dir", "esc/missing", "esc/missing/deeper", "dangling-out", "dangling-out/x", "a", "a/missing"} {
		c, b, _ := answer(rel)
		if c != wantC || b != wantB {
			t.Errorf("%s: check %q browse %q, want %q / %q", rel, c, b, wantC, wantB)
		}
	}
	if _, _, m := answer("dangling-in"); !strings.Contains(m, "symbolic link") {
		t.Errorf("dangling-in: %q", m)
	}
	if _, _, m := answer("real/missing"); !strings.Contains(m, "does not exist") {
		t.Errorf("real/missing: %q", m)
	}
}
