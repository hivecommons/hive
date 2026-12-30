package main

import (
	"encoding/json"
	"os"

	"github.com/hivecommons/hive/pkg/dashboard"
)

// Paths the image entrypoint writes the agent UID map to, in the order the
// agent manager reads them (the durable /data copy first, then the runtime
// copy). They mirror crux/agent's PersistedUIDMapPath and UIDMapPath; this
// host reads the file itself rather than importing crux/agent (the Crux
// boundary ratchet in internal/testutil). A variable so tests can stage maps.
var reviewerUIDMapPaths = []string{"/data/.hive/uid-map.json", "/var/run/hive/uid-map.json"} // mirrors crux/agent

// reviewerIsolationInEffect is the real gate for the reviewer App identity
// (#20153 requirement 7): the deployment must be EXPECTED to isolate agents
// AND the entrypoint must actually have produced a UID map that gives at least
// one agent its own UID. Expectation alone is env-only; in the #11713 failure
// mode (UID map missing or unreadable) it stays true while every agent runs
// as the shared dev UID and could read the reviewer token cache.
func reviewerIsolationInEffect() bool {
	return dashboard.UIDIsolationExpected() && uidMapGrantsPerAgentUIDs(reviewerUIDMapPaths)
}

// uidMapGrantsPerAgentUIDs loads the first UID map that reads and parses,
// the way the agent manager picks one, and reports whether any agent in it
// has a per-agent UID. No readable map, or a map with no per-agent UID, is
// shared-UID mode and returns false (fail closed).
func uidMapGrantsPerAgentUIDs(paths []string) bool {
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var m struct {
			Agents map[string]int `json:"agents"`
		}
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		for _, uid := range m.Agents {
			if uid > 0 {
				return true
			}
		}
		return false
	}
	return false
}
