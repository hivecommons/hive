package main

import "testing"

// TestSandboxTimeoutBeadTitle pins the dedupe key: the same agent+repo+phase
// series yields the same title however much the elapsed time, last activity
// or hint differ, so Upsert refreshes one bead instead of piling up one per
// timeout.
func TestSandboxTimeoutBeadTitle(t *testing.T) {
	first := sandboxTimeoutBeadTitle("deps", "repo=org/repo phase=running agent elapsed=45m0s last_action=go mod tidy log=2026-12-04-1 hint=raise it")
	second := sandboxTimeoutBeadTitle("deps", "repo=org/repo phase=running agent elapsed=47m0s last_action=pip install torch log=2026-12-04-2 hint=still stuck")
	if first != second {
		t.Fatalf("same series must dedupe:\n first=%q\nsecond=%q", first, second)
	}
	if want := "Agent deps times out running org/repo in phase running agent"; first != want {
		t.Errorf("title = %q, want %q", first, want)
	}
	if other := sandboxTimeoutBeadTitle("deps", "repo=org/other phase=running agent"); other == first {
		t.Error("a different repo must not fold into the same bead")
	}
	if other := sandboxTimeoutBeadTitle("deps", "repo=org/repo phase=setting up then running agent"); other == first {
		t.Error("a different phase must not fold into the same bead")
	}
}

// TestSandboxAuditField covers the detail parser, including values with
// spaces that end at the next key.
func TestSandboxAuditField(t *testing.T) {
	detail := "repo=org/repo phase=setting up then running agent elapsed=45m0s last_action=go mod tidy log=2026-12-04-1 hint=raise agents.deps.sandbox.timeout_s"
	cases := map[string]string{
		"repo":        "org/repo",
		"phase":       "setting up then running agent",
		"elapsed":     "45m0s",
		"last_action": "go mod tidy",
		"log":         "2026-12-04-1",
	}
	for key, want := range cases {
		if got := sandboxAuditField(detail, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if got := sandboxAuditField(detail, "missing"); got != "" {
		t.Errorf("missing field = %q, want empty", got)
	}
}
