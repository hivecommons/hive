package commands

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// An AI client starts `hivectl mcp` in whatever folder it was opened in, so
// that folder must not decide which launcher a relay runs.
func TestMCPRelayStartIgnoresTheClientsFolder(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	newFakeRelays(t, h.dir) // names a launcher in HIVE_JUSTFILE
	named := os.Getenv(hivectl.RelayLauncherEnv)
	launcher := "not started"
	start := relayInstanceStart // newFakeRelays puts the real one back
	relayInstanceStart = func(ctx context.Context, opts hivectl.RelayStartOptions) (hivectl.RelayStatusV1, bool, error) {
		launcher = opts.Launcher
		return start(ctx, opts)
	}
	client := connectRelayMCP(t)

	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "Justfile"), []byte("x:\n\ncontribute-hive-instance profile:\n    true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(folder)
	t.Setenv(hivectl.RelayLauncherEnv, "")
	confirmRelayMCP(t, client, "relay_start", map[string]any{"name": "acme-opus"}, func(string) {})
	if launcher != "" {
		t.Error("relay_start ran the Justfile of the folder the AI client was opened in, want the built-in launcher")
	}

	t.Setenv(hivectl.RelayLauncherEnv, named)
	confirmRelayMCP(t, client, "relay_start", map[string]any{"name": "other"}, func(string) {})
	if launcher != named {
		t.Errorf("relay_start with HIVE_JUSTFILE set ran the launcher %q, want %q", launcher, named)
	}
}
