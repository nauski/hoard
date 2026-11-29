package main

import (
	"strings"
	"testing"
)

// The dashboard is one embedded file without a JS test harness; this guards
// the pieces the server-folders feature needs and the escaping rule for
// strings that come from the server's filesystem.
func TestDashboardHasServerFolders(t *testing.T) {
	raw, err := webFiles.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	for _, want := range []string{
		`id="sfList"`, `id="sfNoRoot"`, `id="sfAdd"`, `id="srvManageCard"`,
		`"/api/server/browse?dir="+encodeURIComponent(`,
		`"/api/actions/server-backup?name="+encodeURIComponent(`,
		`server_folders: collectFolders()`,
		`c.kind==="server"`,
		`"/api/snapshots?host="+encodeURIComponent(`,
		`(p.unit||"packs")`,
		`j.already`,
		`if(!cfgLoaded){ $("#cfgMsg").textContent="error: "+CFG_NOT_LOADED; return false; }`,
		`if(!cfgLoaded){ $("#smMsg").textContent="error: "+CFG_NOT_LOADED; return; }`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html lacks %s", want)
		}
	}
	// Directory names must never be concatenated into markup or handlers.
	for _, bad := range []string{`+d.name+`, `+d.path+`, `${d.name}`, `${d.path}`, `onclick="sf`} {
		if strings.Contains(page, bad) {
			t.Errorf("index.html builds markup from a filesystem string: %s", bad)
		}
	}
}
