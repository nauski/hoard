package main

import (
	"io/fs"
	"regexp"
	"testing"

	"github.com/nauski/hoard/internal/webcheck"
)

// The agent's page is plain files like the server dashboard; it is checked by
// the same rules (internal/webcheck).

func page(t *testing.T) fs.FS {
	t.Helper()
	web, err := fs.Sub(webFiles, "web")
	if err != nil {
		t.Fatal(err)
	}
	return web
}

func TestAgentPageLoadsEveryScript(t *testing.T) { webcheck.LoadsEveryScript(t, page(t)) }

func TestAgentPageScriptsParse(t *testing.T) { webcheck.ScriptsParse(t, page(t)) }

func TestAgentPageEscapesAndMakesNoExternalRequests(t *testing.T) { webcheck.Safety(t, page(t)) }

func TestAgentPageRegistersEveryRoute(t *testing.T) {
	webcheck.RoutesRegistered(t, page(t), []string{"/", "/restore", "/restore/:id", "/settings"})
}

func TestAgentPageEveryRouteIsInTheMenu(t *testing.T) { webcheck.EveryRouteIsInTheMenu(t, page(t)) }

// The agent's page also keeps the backup program's name out of the text (it may
// appear in monospace error texts and in <code>).
func TestAgentPageUsesPlainWords(t *testing.T) {
	webcheck.PlainWords(t, page(t), nil,
		webcheck.Word{Name: "restic", Re: regexp.MustCompile(`(?i)\brestic\b`)},
		webcheck.Word{Name: "repo / repository", Re: regexp.MustCompile(`(?i)\brepo(sitory)?\b`)},
		webcheck.Word{Name: "version (alone)", Re: regexp.MustCompile(`(?i)\bversions?\b`)},
	)
}
