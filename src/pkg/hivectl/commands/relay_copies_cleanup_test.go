package commands

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// writeCopyCredentials puts a contributor.env in an instance directory, as
// starting that relay does, and returns its path.
func writeCopyCredentials(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, "instances", name, "contributor.env")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("X=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRelayStopOfOneCopyDeletesItsCredentialFiles(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)
	f.add(t, "acme-opus", false)
	f.add(t, "acme-opus.2", false)
	saved := writeCopyCredentials(t, h.dir, "acme-opus")
	copied := writeCopyCredentials(t, h.dir, "acme-opus.2")

	if err := h.run(t, "", "relay", "stop", "acme-opus.2"); err != nil {
		t.Fatalf("relay stop acme-opus.2: %v", err)
	}
	f.wantRunning(t, "acme-opus")
	if _, err := os.Stat(copied); !os.IsNotExist(err) {
		t.Fatalf("acme-opus.2 kept contributor.env after relay stop (stat error: %v)", err)
	}
	// The saved relay keeps its file, also when it is stopped itself.
	if err := h.run(t, "", "relay", "stop", "acme-opus"); err != nil {
		t.Fatalf("relay stop acme-opus: %v", err)
	}
	if _, err := os.Stat(saved); err != nil {
		t.Fatalf("the saved relay lost its contributor.env: %v", err)
	}
}

func TestHivesRemoveRelayRefusesWhileACopyRuns(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	copied := writeCopyCredentials(t, h.dir, "acme-opus.2")
	copyRuns := true
	prev := hivesDepsFor
	hivesDepsFor = func(env *commandEnv) (*hivesDeps, error) {
		deps, err := prev(env)
		if err != nil {
			return nil, err
		}
		deps.relayRunning = func(_ context.Context, instance *hivectl.ProfileStore) (bool, error) {
			return copyRuns && filepath.Base(filepath.Dir(instance.Path())) == "acme-opus.2", nil
		}
		return deps, nil
	}
	t.Cleanup(func() { hivesDepsFor = prev })

	err := h.run(t, "", "hives", "remove", "acme-opus", "--yes")
	if err == nil || !strings.Contains(err.Error(), `relay "acme-opus.2" is running`) {
		t.Fatalf("hives remove while a copy runs: err = %v, want a refusal that names acme-opus.2", err)
	}
	if _, relay := h.profiles(t).FindRelay("acme-opus"); relay == nil {
		t.Fatal("the relay was removed although a copy runs")
	}

	copyRuns = false
	if err := h.run(t, "", "hives", "remove", "acme-opus", "--yes"); err != nil {
		t.Fatalf("hives remove with no copy running: %v", err)
	}
	if _, err := os.Stat(copied); !os.IsNotExist(err) {
		t.Fatalf("acme-opus.2 kept contributor.env after its relay was removed (stat error: %v)", err)
	}
}
