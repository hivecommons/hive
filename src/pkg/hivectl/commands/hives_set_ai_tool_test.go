package commands

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

func seededWithTool() *hivectl.ProfileSet {
	set := twoHivesWithRelay()
	set.Profiles[0].Backend, set.Profiles[0].Model, set.Profiles[0].Effort = "omp", "m-old", "high"
	set.Profiles[0].Shares = 4
	return set
}

func TestHivesSetAIToolChangesBackendAndKeepsTheRest(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, seededWithTool())
	withRelayDeps(t, h, "claude", "omp")
	if err := h.run(t, "", "-o", "json", "hives", "set", "acme", "--backend", "claude", "--model", "claude-opus-4-6"); err != nil {
		t.Fatal(err)
	}
	p := h.profiles(t).Profiles[0]
	// effort belonged to the old backend and was dropped
	if p.Backend != "claude" || p.Model != "claude-opus-4-6" || p.Effort != "" {
		t.Fatalf("tool: %+v", p)
	}
	if p.Shares != 4 || p.RegistrationToken != "tok-acme" || len(p.Relays) != 1 {
		t.Fatalf("other fields changed: %+v", p)
	}
	if !strings.Contains(h.out.String(), `"backend"`) {
		t.Fatalf("no json backend: %s", h.out.String())
	}
	if env := h.env(t); !strings.Contains(env, "claude-opus-4-6") {
		t.Fatalf("contributor.env did not follow:\n%s", env)
	}
}

func TestHivesSetAIToolRefusesUncheckedBackend(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, seededWithTool())
	withRelayDeps(t, h, "omp")
	if err := h.run(t, "", "hives", "set", "acme", "--backend", "claude", "--model", "x"); err == nil {
		t.Fatal("unchecked backend must be refused")
	}
	if got := h.profiles(t).Profiles[0].Backend; got != "omp" {
		t.Fatalf("backend changed to %q", got)
	}
}

func TestHivesSetAIToolEffortOnlyKeepsBackend(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, seededWithTool())
	withRelayDeps(t, h, "omp")
	if err := h.run(t, "", "hives", "set", "acme", "--effort", "low"); err != nil {
		t.Fatal(err)
	}
	p := h.profiles(t).Profiles[0]
	if p.Backend != "omp" || p.Model != "m-old" || p.Effort != "low" {
		t.Fatalf("tool: %+v", p)
	}
	if err := h.run(t, "", "hives", "set", "acme", "--effort", "bogus"); err == nil {
		t.Fatal("bad effort must fail")
	}
}

func TestHivesSetClearAIToolClearsOnlyTheTool(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, seededWithTool())
	withRelayDeps(t, h)
	if err := h.run(t, "", "hives", "set", "acme", "--clear-ai-tool"); err != nil {
		t.Fatal(err)
	}
	p := h.profiles(t).Profiles[0]
	if p.Backend != "" || p.Model != "" || p.Effort != "" {
		t.Fatalf("not cleared: %+v", p)
	}
	if p.Shares != 4 || p.RegistrationToken != "tok-acme" || len(p.Relays) != 1 {
		t.Fatalf("other fields changed: %+v", p)
	}
	if err := h.run(t, "", "hives", "set", "acme", "--clear-ai-tool", "--model", "x"); err == nil {
		t.Fatal("clear combined with a value must fail")
	}
}
