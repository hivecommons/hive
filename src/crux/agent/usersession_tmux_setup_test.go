package agent

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
)

// TestUserSessionStartDoesNotUseTheAgentTmuxSetup guards #23435: a user
// session is a terminal a person works in, so it must not inherit the agent
// log setup (alternate-screen off, live-clock status line), while agent panes
// keep that setup unchanged.
func TestUserSessionStartDoesNotUseTheAgentTmuxSetup(t *testing.T) {
	f := &fakeTmux{handler: func(args []string) ([]byte, error) {
		if args[0] == "display-message" {
			return []byte("can't find session"), errors.New("no session")
		}
		return nil, nil
	}}
	r := newTestSessionRuntime(t, f, sessionSecretEnv)
	if err := r.Start(crux.UserSessionSpec{ID: testSessionID, UIDSlot: testSessionSlot, Vendor: userSessionVendors[0].id}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	var create []string
	for _, c := range f.calls {
		if slices.Contains(c.args, "new-session") {
			create = c.args
			break
		}
	}
	if create == nil {
		t.Fatalf("Start never created a tmux session: %v", f.calls)
	}
	joined := strings.Join(create, " ")
	if strings.Contains(joined, "alternate-screen") {
		t.Errorf("user session turns alternate-screen off like an agent pane: %v", create)
	}
	for _, opt := range []string{"status-right", "status-interval"} {
		if slices.Contains(create, opt) {
			t.Errorf("user session sets the agent %s: %v", opt, create)
		}
	}
	if !slices.Contains(create, "history-limit") || !slices.Contains(create, "remain-on-exit") {
		t.Errorf("user session lost its scrollback or remain-on-exit setup: %v", create)
	}

	agent := strings.Join(newSessionCommands("hive-scanner", "/data/workdir/scanner"), " ")
	for _, want := range []string{"alternate-screen off", "status-right", "status-interval"} {
		if !strings.Contains(agent, want) {
			t.Errorf("agent newSessionCommands lost %q: %s", want, agent)
		}
	}
}
