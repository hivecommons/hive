package scheduler

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agentsmd"
	"github.com/hivecommons/hive/crux/confighash"
	"github.com/hivecommons/hive/pkg/config"
)

func TestAgentsMdAdopt(t *testing.T) {
	sum := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	other := "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	bare := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	cases := []struct {
		name             string
		sum, pin, accept string
		want             bool
	}{
		{"first sight, no pin", sum, "", "", true},
		{"unchanged, no pin", sum, "", bare, true},
		{"changed, no pin", sum, "", other, false},
		{"pin matches", sum, bare, "", true},
		{"pin matches with prefix", sum, sum, "", true},
		{"pin mismatches", sum, other, bare, false},
		{"pin overrides accepted", sum, bare, other, true},
		{"malformed pin fails closed", sum, "not-a-hash", bare, false},
	}
	for _, c := range cases {
		if got := agentsMdAdopt(c.sum, c.pin, c.accept); got != c.want {
			t.Errorf("%s: agentsMdAdopt = %v, want %v", c.name, got, c.want)
		}
	}
}

// A remote change with no pin is held: the last accepted copy keeps serving,
// the file on disk is not overwritten, and pinning the reviewed hash adopts it
// on the next refresh.
func TestAgentsRepoRoot_HoldsRemoteChangeWithoutPin(t *testing.T) {
	confighash.Reset()
	useTempRemoteAgentsMdDir(t)
	f := &fakeAgentsMdFetcher{body: "rule A\n"}
	cfg := &config.Config{}
	cfg.Project.Org = "hivecommons"
	s := New(cfg, slog.Default())
	s.SetAgentsMdFetcher(f)

	root := s.agentsRepoRoot("hive")
	if root == "" {
		t.Fatal("first fetch was not adopted")
	}
	firstHash := confighash.Sum([]byte("rule A\n"))
	if got := readAcceptedAgentsMdHash(root); got == "" || got != normalizeAgentsMdHash(firstHash) {
		t.Fatalf("accepted hash = %q, want %q", got, normalizeAgentsMdHash(firstHash))
	}

	// A remote change arrives on the next refresh.
	s.remoteAgents["hivecommons/hive"] = remoteAgentsMd{root: root, fetched: time.Now().Add(-2 * remoteAgentsMdTTL)}
	f.body = "rule B\n"
	if got := s.agentsRepoRoot("hive"); got != root {
		t.Fatalf("agentsRepoRoot() = %q, want the last accepted root %q", got, root)
	}
	stored, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(stored) != "rule A\n" {
		t.Fatalf("cached AGENTS.md = %q, want the accepted copy", stored)
	}
	if got := readAcceptedAgentsMdHash(root); got != normalizeAgentsMdHash(firstHash) {
		t.Errorf("accepted hash changed to %q on a held refresh", got)
	}

	// Pinning the reviewed hash adopts it.
	cfg.Project.AgentsMdPin = confighash.Sum([]byte("rule B\n"))
	s.remoteAgents["hivecommons/hive"] = remoteAgentsMd{root: root, fetched: time.Now().Add(-2 * remoteAgentsMdTTL)}
	s.agentsRepoRoot("hive")
	stored, _ = os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if string(stored) != "rule B\n" {
		t.Fatalf("cached AGENTS.md = %q after pinning, want the reviewed copy", stored)
	}
}

// A configured pin that does not match is never adopted, and with nothing
// cached the kick gets no AGENTS.md rather than the unpinned body.
func TestAgentsRepoRoot_PinnedMismatchNotAdopted(t *testing.T) {
	confighash.Reset()
	useTempRemoteAgentsMdDir(t)
	f := &fakeAgentsMdFetcher{body: "unreviewed\n"}
	cfg := &config.Config{}
	cfg.Project.Org = "hivecommons"
	cfg.Project.AgentsMdPin = confighash.Sum([]byte("reviewed\n"))
	s := New(cfg, slog.Default())
	s.SetAgentsMdFetcher(f)

	if got := s.agentsRepoRoot("hive"); got != "" {
		t.Fatalf("agentsRepoRoot() = %q, want empty when the pin does not match", got)
	}
	if _, err := os.Stat(filepath.Join(remoteAgentsMdDir, "hivecommons", "hive", "AGENTS.md")); !os.IsNotExist(err) {
		t.Errorf("unreviewed AGENTS.md was materialised (stat err = %v)", err)
	}
}

// The accepted hash survives a lost in-memory cache (a restart): a change made
// while the hive was down is held, not silently adopted.
func TestAgentsRepoRoot_HeldChangeSurvivesCacheReset(t *testing.T) {
	confighash.Reset()
	useTempRemoteAgentsMdDir(t)
	f := &fakeAgentsMdFetcher{body: "rule A\n"}
	cfg := &config.Config{}
	cfg.Project.Org = "hivecommons"
	s := New(cfg, slog.Default())
	s.SetAgentsMdFetcher(f)

	root := s.agentsRepoRoot("hive")
	s.remoteAgents = nil // simulate a restart's empty cache
	f.body = "rule B\n"
	if got := s.agentsRepoRoot("hive"); got != root {
		t.Fatalf("agentsRepoRoot() = %q, want the accepted root %q", got, root)
	}
	stored, _ := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if string(stored) != "rule A\n" {
		t.Fatalf("cached AGENTS.md = %q, want the accepted copy after a cache reset", stored)
	}
}

// A 404 removes both the cached file and its accepted-hash sidecar, so a
// re-added file is adopted as a fresh baseline.
func TestAgentsRepoRoot_404RemovesAcceptedHash(t *testing.T) {
	confighash.Reset()
	useTempRemoteAgentsMdDir(t)
	f := &fakeAgentsMdFetcher{body: "rule A\n"}
	cfg := &config.Config{}
	cfg.Project.Org = "hivecommons"
	s := New(cfg, slog.Default())
	s.SetAgentsMdFetcher(f)
	root := s.agentsRepoRoot("hive")

	s.remoteAgents["hivecommons/hive"] = remoteAgentsMd{root: root, fetched: time.Now().Add(-2 * remoteAgentsMdTTL)}
	f.err = gitHub404()
	if got := s.agentsRepoRoot("hive"); got != "" {
		t.Fatalf("agentsRepoRoot() = %q on 404, want empty", got)
	}
	if _, err := os.Stat(filepath.Join(root, agentsMdHashFile)); !os.IsNotExist(err) {
		t.Errorf("accepted-hash sidecar survived a 404 (stat err = %v)", err)
	}
}

// The AGENTS.md bytes a kick consumed are hashed onto the existing dashboard
// status surface and into the audit trail (#24005).
func TestPrimeAgentsMdRecordsSourceHash(t *testing.T) {
	confighash.Reset()
	defer confighash.Reset()
	root := t.TempDir()
	body := []byte("# Rules\n\nAlways cite the issue.\n")
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Project.Org = "acme"
	s := New(cfg, slog.Default())
	s.primeAgentsMd("widget", root)

	st, ok := agentsmd.StatusFor("acme/widget")
	if !ok {
		t.Fatal("no injection status recorded")
	}
	if want := confighash.Sum(body); st.SourceSHA256 != want {
		t.Errorf("SourceSHA256 = %q, want %q", st.SourceSHA256, want)
	}
}
