package hivectl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	savedLiteLLM  = "https://saved.example:4000"
	callerLiteLLM = "https://caller.example:4000/llm?a=1&b=2"
)

// The inference key comes from the caller's environment. An address set beside
// it must reach the relay too, not the one an earlier setup saved.
func TestPrepareRelayLaunchUsesCallersLiteLLMEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name, caller, want, notice string
	}{
		{"address in the caller's environment", callerLiteLLM, callerLiteLLM,
			"Model server: https://caller.example:4000 (HIVE_LITELLM_ENDPOINT from this environment)"},
		{"no address in the caller's environment", "", savedLiteLLM,
			"Model server: https://saved.example:4000 (HIVE_LITELLM_ENDPOINT saved in contributor.env)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRelayLaunchHarness(t, "litellm")
			saved := filepath.Join(h.store.dir, "contributor.env")
			writeRelayTestFile(t, saved, "HIVE_LITELLM_ENDPOINT="+savedLiteLLM+"\n")
			t.Setenv("HIVE_LITELLM_ENDPOINT", tc.caller)

			plan, err := prepareRelayLaunch(context.Background(), RelayLaunchConfig{
				Name: "acme-relay", Root: h.store, Instance: h.store.InstanceStore("acme-relay"), Stderr: h.stderr,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := plan.env.value("HIVE_LITELLM_ENDPOINT"); got != tc.want {
				t.Errorf("the relay gets address %q, want %q", got, tc.want)
			}
			if !strings.Contains(h.stderr.String(), tc.notice+"\n") {
				t.Errorf("the launch output %q does not say %q", h.stderr.String(), tc.notice)
			}
			data, err := os.ReadFile(saved)
			if err != nil || string(data) != "HIVE_LITELLM_ENDPOINT="+savedLiteLLM+"\n" {
				t.Errorf("the saved file is now %q (%v), want it unchanged", data, err)
			}
		})
	}
}

// The instance file is sourced by bash in the container, so the address is
// quoted, and one that cannot be quoted is refused.
func TestProjectProfileQuotesCallersLiteLLMEndpoint(t *testing.T) {
	base := NewProfileStore(t.TempDir())
	if err := base.Save(&ProfileSet{Profiles: []Profile{{Name: "hive", Hub: "wss://hive.example/contribute", Backend: "litellm"}}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HIVE_LITELLM_ENDPOINT", callerLiteLLM)
	dir, err := base.ProjectProfile("hive")
	if err != nil {
		t.Fatal(err)
	}
	env, err := readEnvFile(NewProfileStore(dir).EnvPath())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := env.value("HIVE_LITELLM_ENDPOINT"), "'"+callerLiteLLM+"'"; got != want {
		t.Errorf("projected address = %q, want %q", got, want)
	}

	t.Setenv("HIVE_LITELLM_ENDPOINT", "https://caller.example'")
	if _, err := base.ProjectProfile("hive"); err == nil || !strings.Contains(err.Error(), "quote or a line break") {
		t.Errorf("err = %v, want an address with a quote refused", err)
	}
}
