package main

import (
	"os/exec"
	"testing"
)

// The Overview's decisions live in web/js/health.js as pure functions; the
// table-driven checks are in testdata/health_test.js (kept out of web/ so it is
// neither embedded nor served) and run under node.
func TestDashboardHealthLogic(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH; the dashboard logic tests need it")
	}
	out, err := exec.Command(node, "testdata/health_test.js", "web/js/health.js", "web/js/core.js").CombinedOutput()
	if err != nil {
		t.Fatalf("health logic: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}
