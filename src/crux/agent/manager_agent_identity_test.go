package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// #21602: an agent imported at runtime on a UID-isolated install got a UID but
// no hive-<name> user, private group or readable token cache, and launched
// anyway. These tests pin that the launch path provisions that identity through
// the existing root helper, and refuses to launch when it cannot.

type identityFakes struct {
	provisioned bool
	runs        [][]string
	runErr      error
	probeCalls  int
}

func installIdentityFakes(t *testing.T, f *identityFakes) {
	t.Helper()
	oldRun, oldDir, oldProbe := agentIdentityPrivRun, agentIdentityCacheDir, agentIdentityProbe
	t.Cleanup(func() {
		agentIdentityPrivRun, agentIdentityCacheDir, agentIdentityProbe = oldRun, oldDir, oldProbe
	})
	agentIdentityCacheDir = t.TempDir()
	agentIdentityPrivRun = func(_ context.Context, user string, _ io.Reader, argv ...string) ([]byte, error) {
		f.runs = append(f.runs, append([]string{user}, argv...))
		if f.runErr != nil {
			return []byte("useradd: cannot lock /etc/passwd"), f.runErr
		}
		f.provisioned = true
		return nil, nil
	}
	agentIdentityProbe = func(string, int, int, string) error {
		f.probeCalls++
		if f.provisioned {
			return nil
		}
		return errors.New("user hive-x: unknown user")
	}
}

func identityTestManager(t *testing.T, name string, withContract bool) (*Manager, *AgentProcess) {
	t.Helper()
	oldPath := UIDMapPath
	UIDMapPath = filepath.Join(t.TempDir(), "uid-map.json")
	t.Cleanup(func() { UIDMapPath = oldPath })

	m := NewManager(map[string]config.AgentConfig{}, slog.Default(), ProjectContext{ACMMLevel: 6})
	if withContract {
		u, _ := isolationTestUIDMap(t, "2")
		m.uidMap = u
	} else {
		m.uidMap = NewUIDMap()
	}
	m.AddAgent(name, config.AgentConfig{})
	agent := m.agents[name]
	if agent == nil || agent.UID <= 0 {
		t.Fatalf("expected a runtime UID for %s, got %+v", name, agent)
	}
	return m, agent
}

func TestEnsureAgentIdentityProvisionsRuntimeAgent(t *testing.T) {
	f := &identityFakes{}
	installIdentityFakes(t, f)
	m, agent := identityTestManager(t, "final-review", true)

	if err := m.ensureAgentIdentity(context.Background(), agent); err != nil {
		t.Fatalf("ensureAgentIdentity() = %v, want provisioning to succeed", err)
	}
	if len(f.runs) != 1 {
		t.Fatalf("root helper ran %d times, want 1", len(f.runs))
	}
	argv := f.runs[0]
	if argv[0] != userSessionRootSpec {
		t.Fatalf("provisioning ran as %q, want %q", argv[0], userSessionRootSpec)
	}
	n := len(argv)
	wantCache := filepath.Join(agentIdentityCacheDir, "gh-token-final-review.cache")
	if argv[n-4] != "final-review" || argv[n-3] != strconv.Itoa(agent.UID) || argv[n-1] != wantCache {
		t.Fatalf("provisioning argv = %q, want name, uid %d and cache %s as positional args", argv, agent.UID, wantCache)
	}
}

func TestEnsureAgentIdentitySkipsProvisionedAgent(t *testing.T) {
	f := &identityFakes{provisioned: true}
	installIdentityFakes(t, f)
	m, agent := identityTestManager(t, "scanner", true)

	if err := m.ensureAgentIdentity(context.Background(), agent); err != nil {
		t.Fatalf("ensureAgentIdentity() = %v for an already provisioned agent", err)
	}
	if len(f.runs) != 0 {
		t.Fatalf("root helper ran for an agent the entrypoint already provisioned: %q", f.runs)
	}
}

func TestEnsureAgentIdentityNoopWithoutIsolationContract(t *testing.T) {
	f := &identityFakes{}
	installIdentityFakes(t, f)
	m, agent := identityTestManager(t, "scanner", false)

	if err := m.ensureAgentIdentity(context.Background(), agent); err != nil {
		t.Fatalf("ensureAgentIdentity() = %v on a legacy install without the isolation contract", err)
	}
	if f.probeCalls != 0 || len(f.runs) != 0 {
		t.Fatalf("legacy install probed %d times and ran %d provisioning calls, want none", f.probeCalls, len(f.runs))
	}
}

func TestStartRefusesAgentWhoseIdentityCannotBeProvisioned(t *testing.T) {
	f := &identityFakes{runErr: errors.New("exit status 1")}
	installIdentityFakes(t, f)
	m, agent := identityTestManager(t, "final-review", true)

	err := m.Start(context.Background(), "final-review")
	if err == nil {
		t.Fatal("Start() launched an agent with no OS identity, want it refused")
	}
	if !strings.Contains(err.Error(), "restart the hive container") {
		t.Fatalf("Start() error = %v, want it to tell the operator to restart the hive container", err)
	}
	if len(f.runs) != 1 {
		t.Fatalf("root helper ran %d times, want 1 provisioning attempt", len(f.runs))
	}
	m.mu.RLock()
	state := agent.State
	m.mu.RUnlock()
	if state == StateRunning {
		t.Fatal("agent is running after a refused launch")
	}
}

func TestEnsureAgentIdentityRejectsUnsafeName(t *testing.T) {
	f := &identityFakes{}
	installIdentityFakes(t, f)
	m, agent := identityTestManager(t, "Bad.Name", true)

	if err := m.ensureAgentIdentity(context.Background(), agent); err == nil {
		t.Fatal("ensureAgentIdentity() accepted a name useradd cannot take")
	}
	if len(f.runs) != 0 {
		t.Fatalf("root helper ran for an unsafe name: %q", f.runs)
	}
}

func TestAgentIdentityScriptNeverRemovesUsers(t *testing.T) {
	for _, forbidden := range []string{"userdel", "groupdel", "chmod 644", "chmod 666", "o+r"} {
		if strings.Contains(agentIdentityProvisionScript, forbidden) {
			t.Fatalf("runtime provisioning script contains %q; it must only add the agent's own identity", forbidden)
		}
	}
}
