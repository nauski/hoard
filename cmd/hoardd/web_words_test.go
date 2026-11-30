package main

import (
	"testing"

	"github.com/nauski/hoard/internal/webcheck"
)

// The plain-words rule: internal terms never reach what a person reads
// (the checker and its own tests are in internal/webcheck).
func TestDashboardUsesPlainWords(t *testing.T) {
	webcheck.PlainWords(t, dashboard(t), nil)
}
