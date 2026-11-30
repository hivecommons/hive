package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeUIDMap(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestUIDMapGrantsPerAgentUIDs(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.json")
	isolated := writeUIDMap(t, dir, "isolated.json", `{"agents":{"scanner":2001,"reviewer":2002}}`)
	sharedOnly := writeUIDMap(t, dir, "shared.json", `{"agents":{"scanner":0}}`)
	empty := writeUIDMap(t, dir, "empty.json", `{}`)
	garbage := writeUIDMap(t, dir, "garbage.json", `not json`)

	cases := []struct {
		name  string
		paths []string
		want  bool
	}{
		{"no map at all is shared-UID mode", []string{missing}, false},
		{"map with per-agent UIDs", []string{isolated}, true},
		{"map with no per-agent UID", []string{sharedOnly}, false},
		{"map with no agents", []string{empty}, false},
		{"unreadable map falls through to the next path", []string{garbage, isolated}, true},
		{"first readable map wins, like the agent manager", []string{sharedOnly, isolated}, false},
		{"only an unparseable map", []string{garbage}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := uidMapGrantsPerAgentUIDs(tc.paths); got != tc.want {
				t.Fatalf("uidMapGrantsPerAgentUIDs(%v) = %v, want %v", tc.paths, got, tc.want)
			}
		})
	}
}

// TestReviewerIsolationInEffectNeedsARealUIDMap pins the #11713 failure mode:
// the deployment EXPECTS per-agent UIDs (entrypoint env set, podman) but the
// UID map is missing, so agents share the dev UID. The reviewer App key and
// token cache must not load then.
func TestReviewerIsolationInEffectNeedsARealUIDMap(t *testing.T) {
	t.Setenv("HIVE_UID_ISOLATION_REVISION", "test-rev")
	t.Setenv("AGENT_NAMES", "scanner reviewer")
	t.Setenv("container", "podman")
	dir := t.TempDir()
	prev := reviewerUIDMapPaths
	t.Cleanup(func() { reviewerUIDMapPaths = prev })

	reviewerUIDMapPaths = []string{filepath.Join(dir, "missing.json")}
	if reviewerIsolationInEffect() {
		t.Fatal("reviewerIsolationInEffect() = true with isolation expected but no UID map, want false (shared dev UID)")
	}

	reviewerUIDMapPaths = []string{writeUIDMap(t, dir, "map.json", `{"agents":{"scanner":2001}}`)}
	if !reviewerIsolationInEffect() {
		t.Fatal("reviewerIsolationInEffect() = false with isolation expected and per-agent UIDs, want true")
	}

	t.Setenv("HIVE_UID_ISOLATION_REVISION", "")
	if reviewerIsolationInEffect() {
		t.Fatal("reviewerIsolationInEffect() = true when isolation is not expected, want false")
	}
}
