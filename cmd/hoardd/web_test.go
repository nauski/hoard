package main

import (
	"io/fs"
	"testing"

	"github.com/nauski/hoard/internal/webcheck"
)

// The dashboard is plain files without a JS test harness. The page-safety
// checks are shared with the agent's page and live in internal/webcheck.

func dashboard(t *testing.T) fs.FS {
	t.Helper()
	web, err := fs.Sub(webFiles, "web")
	if err != nil {
		t.Fatal(err)
	}
	return web
}

func TestDashboardLoadsEveryScript(t *testing.T) { webcheck.LoadsEveryScript(t, dashboard(t)) }

func TestDashboardScriptsParse(t *testing.T) { webcheck.ScriptsParse(t, dashboard(t)) }

func TestDashboardEscapesAndMakesNoExternalRequests(t *testing.T) { webcheck.Safety(t, dashboard(t)) }

func TestDashboardRegistersEveryRoute(t *testing.T) {
	webcheck.RoutesRegistered(t, dashboard(t), []string{"/", "/machines", "/machines/~new", "/machines/:host", "/folders", "/folders/~new",
		"/folders/:name", "/storage", "/storage/new", "/storage/:id", "/activity", "/activity/:key", "/restore",
		"/restore/:host", "/restore/:host/:id", "/settings", "/settings/:section"})
}

func TestDashboardEveryRouteIsInTheMenu(t *testing.T) {
	webcheck.EveryRouteIsInTheMenu(t, dashboard(t))
}
