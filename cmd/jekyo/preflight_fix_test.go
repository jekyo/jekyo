package main

import (
	"strings"
	"testing"
)

// Preflight reports findings as "(fixable with --fix)", so the flag has to
// exist on preflight itself — not only on install, which bundles a k3s
// convergence no operator wants for a one-line node fix (issue #41).
func TestPreflightHasFixFlag(t *testing.T) {
	cmd := newServerPreflightCmd()
	f := cmd.Flags().Lookup("fix")
	if f == nil {
		t.Fatal("preflight has no --fix flag, but its findings advertise one")
	}
	if f.Value.Type() != "bool" {
		t.Errorf("--fix is %s, want bool", f.Value.Type())
	}
	if f.DefValue != "false" {
		t.Errorf("--fix defaults to %s, want false: preflight must not change a server unless asked", f.DefValue)
	}
}

// The short help said "without changing anything", which stops being true
// with --fix. The long help has to say what --fix does and does not touch.
func TestPreflightHelpMentionsFix(t *testing.T) {
	cmd := newServerPreflightCmd()
	if strings.Contains(cmd.Short, "without changing anything") {
		t.Error("short help still claims preflight never changes anything, but --fix does")
	}
	if !strings.Contains(cmd.Long, "--fix") {
		t.Error("long help does not explain --fix")
	}
	if !strings.Contains(cmd.Long, "k3s") {
		t.Error("long help should say no k3s convergence follows, the reason to prefer it over install --fix")
	}
}
