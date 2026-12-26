package hivectl

import (
	"context"
	"strings"
	"testing"
)

// The relay reads these from its environment. The container entrypoint sources
// contributor.env without exporting it, so a launcher that does not pass one
// with -e starts a relay that never sees it.
func TestContainerEnvArgsForwardBudgetAndQuotaSettings(t *testing.T) {
	settings := map[string]string{
		"HIVE_CONTRIBUTOR_BUDGET_KIND":               "pay_per_use",
		"HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD":    "12.5",
		"HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED":       "admit",
		"HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE": "300",
	}
	for name := range settings {
		t.Setenv(name, "")
	}
	p, _ := newRelayTestPlan(t, "copilot")
	envArgs := func() []string {
		t.Helper()
		args, err := p.containerEnvArgs(context.Background(), &relayBackendStage{}, &relayLaunchStaging{})
		if err != nil {
			t.Fatal(err)
		}
		return args
	}

	for _, arg := range envArgs() {
		for name := range settings {
			if strings.HasPrefix(arg, "-e="+name) {
				t.Errorf("an unset %s must not be passed, got %q", name, arg)
			}
		}
	}

	for name, value := range settings {
		p.env.set(name, value)
	}
	args := envArgs()
	for name, value := range settings {
		if want := "-e=" + name + "=" + value; !contains(args, want) {
			t.Errorf("the relay container does not get %s", want)
		}
	}
}
