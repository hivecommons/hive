package hivectl

import (
	"context"
	"strings"
	"testing"
)

// Only litellm gets the bearer token. On the claude backend it would take the
// place of the contributor's own Claude sign-in.
func TestContainerEnvArgsForwardBearerTokenOnlyToLiteLLM(t *testing.T) {
	for backend, want := range map[string]bool{"litellm": true, "claude": false, "codex": false} {
		t.Run(backend, func(t *testing.T) {
			p, _ := newRelayTestPlan(t, backend)
			t.Setenv("ANTHROPIC_AUTH_TOKEN", "made-up-token")
			args, err := p.containerEnvArgs(context.Background(), &relayBackendStage{}, &relayLaunchStaging{})
			if err != nil {
				t.Fatal(err)
			}
			if got := contains(args, "-e=ANTHROPIC_AUTH_TOKEN"); got != want {
				t.Errorf("%s: ANTHROPIC_AUTH_TOKEN passed to the container = %t, want %t", backend, got, want)
			}
			if strings.Contains(strings.Join(args, " "), "made-up-token") {
				t.Error("the token's value is in the runtime's arguments; pass it by name only")
			}
		})
	}
}

// COPILOT_GITHUB_TOKEN is what lets a container reviewer sign in (#28687). Only
// the copilot backend gets it, by name only; GH_TOKEN rides along too, and the
// review sandbox is what removes it.
func TestContainerEnvArgsForwardCopilotTokenOnlyToCopilot(t *testing.T) {
	for backend, want := range map[string]bool{"copilot": true, "claude": false, "litellm": false} {
		t.Run(backend, func(t *testing.T) {
			p, _ := newRelayTestPlan(t, backend)
			t.Setenv("COPILOT_GITHUB_TOKEN", "made-up-copilot-token")
			args, err := p.containerEnvArgs(context.Background(), &relayBackendStage{}, &relayLaunchStaging{})
			if err != nil {
				t.Fatal(err)
			}
			if got := contains(args, "-e=COPILOT_GITHUB_TOKEN"); got != want {
				t.Errorf("%s: COPILOT_GITHUB_TOKEN passed to the container = %t, want %t", backend, got, want)
			}
			if strings.Contains(strings.Join(args, " "), "made-up-copilot-token") {
				t.Error("the token's value is in the runtime's arguments; pass it by name only")
			}
		})
	}
}
