package agent

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/crux/config"
)

// flakyMinter fails the next `failures` mints of the flaky agent with a
// transport error and counts every mint per agent.
type flakyMinter struct {
	mu       sync.Mutex
	flaky    string
	failures int
	calls    map[string]int
	minted   chan string
}

func (f *flakyMinter) WriteAgentToken(_ context.Context, name string, _ agentmode.TokenTier, _ int) error {
	f.mu.Lock()
	f.calls[name]++
	var err error
	if name == f.flaky && f.failures > 0 {
		f.failures--
		err = context.DeadlineExceeded
	}
	f.mu.Unlock()
	f.minted <- name
	return err
}

func (f *flakyMinter) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

// A refresh that times out is retried after agentTokenRefreshRetryDelay, not
// a full interval later, and only for the agent that failed. Otherwise the
// agent runs on an expired token until the next tick and a transient egress
// blip stays open long enough to be filed as a sustained forge outage
// (hivecommons/hive#23506).
func TestStartAgentTokenRefreshRetriesFailedAgentSoon(t *testing.T) {
	t.Setenv("HIVE_WORK_DIR", t.TempDir())
	t.Setenv(AgentTokenRefreshIntervalEnv, "2s")
	orig := agentTokenRefreshRetryDelay
	agentTokenRefreshRetryDelay = 20 * time.Millisecond
	t.Cleanup(func() { agentTokenRefreshRetryDelay = orig })

	m := NewManager(map[string]config.AgentConfig{
		"scanner": makeAgentConfig("claude", "sonnet"),
		"worker":  makeAgentConfig("claude", "sonnet"),
	}, discardLogger(), ProjectContext{})
	minter := &flakyMinter{flaky: "scanner", failures: 1, calls: map[string]int{}, minted: make(chan string, 64)}
	m.mu.Lock()
	m.agents["scanner"].State = StateRunning
	m.agents["scanner"].UID = 2101
	m.agents["worker"].State = StateRunning
	m.agents["worker"].UID = 2102
	m.mu.Unlock()
	m.SetAppAuth(minter)
	rec := recordConditions(t, m)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		m.StartAgentTokenRefresh(ctx)
		close(done)
	}()

	// The first tick mints both agents; scanner's mint times out.
	deadline := time.After(5 * time.Second)
	for seen := 0; seen < 2; seen++ {
		select {
		case <-minter.minted:
		case <-deadline:
			cancel()
			t.Fatal("first refresh tick did not mint both agents")
		}
	}
	// The retry must land well before the next 2s tick.
	select {
	case name := <-minter.minted:
		if name != "scanner" {
			t.Errorf("retry minted %q, want only the failed agent scanner", name)
		}
	case <-time.After(time.Second):
		cancel()
		<-done
		t.Fatal("failed agent token refresh was not retried before the next interval")
	}
	cancel()
	<-done

	if got := minter.count("scanner"); got != 2 {
		t.Errorf("scanner mints = %d, want 2 (tick + one retry)", got)
	}
	if got := minter.count("worker"); got != 1 {
		t.Errorf("worker mints = %d, want 1 (a healthy agent is not retried)", got)
	}
	if got := rec.active(crux.ClassForgeUnreachable); len(got) != 0 {
		t.Errorf("forge_unreachable still active after a successful retry: %+v", got)
	}
}
