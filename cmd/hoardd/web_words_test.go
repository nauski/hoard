package main

import (
	"testing"

	"github.com/nauski/hoard/internal/webcheck"
)

// The plain-words rule: internal terms never reach what a person reads
// (the checker and its own tests are in internal/webcheck).
func TestDashboardUsesPlainWords(t *testing.T) {
	webcheck.PlainWords(t, dashboard(t), map[string][]string{
		// The button the spec names for a lock a crashed job left behind; "lock" is
		// the plain word, "stale" says that nothing is running.
		"js/machines.js|stale": {"Clear the stale lock", "stale lock"},
		"js/folders.js|stale":  {"Clear the stale lock", "stale lock"},
	})
}
