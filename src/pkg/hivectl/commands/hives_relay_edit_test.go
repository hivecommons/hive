package commands

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

func TestHivesRelayEditBudgetAndModelServer(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())

	refused := [][]string{
		{"--budget-kind", "free"},
		{"--budget-kind", "subscription", "--monthly-cap", "5"},
		{"--model-server", "http://8.8.8.8:11434/v1"},
		{"--model-server", "ftp://127.0.0.1"},
		{"--model-server-key-env", "OLLAMA_API_KEY"},
		{"--model-server", "http://127.0.0.1:1", "--model-server-key-env", "sk-abc def"},
	}
	for _, args := range refused {
		if err := h.run(t, "", append([]string{"hives", "relay", "edit", "acme-opus"}, args...)...); err == nil {
			t.Fatalf("%v must be refused", args)
		}
	}

	if err := h.run(t, "", "hives", "relay", "edit", "acme-opus", "--budget-kind", "pay-per-use", "--monthly-cap", "40"); err != nil {
		t.Fatal(err)
	}
	_, relay := h.profiles(t).FindRelay("acme-opus")
	if relay.Budget.Kind != hivectl.BudgetKindPayPerUse || relay.Budget.MonthlyCapUSD != 40 {
		t.Fatalf("budget = %+v", relay.Budget)
	}
	if err := h.run(t, "", "hives", "relay", "edit", "acme-opus", "--budget-kind", "local"); err != nil {
		t.Fatal(err)
	}
	if _, relay = h.profiles(t).FindRelay("acme-opus"); relay.Budget.Kind != hivectl.BudgetKindLocal || relay.Budget.MonthlyCapUSD != 0 {
		t.Fatalf("a kind other than pay_per_use keeps its cap: %+v", relay.Budget)
	}

	h.out.Reset()
	if err := h.run(t, "", "-o", "json", "hives", "relay", "edit", "acme-opus",
		"--model-server", "http://127.0.0.1:11434/v1", "--model-server-key-env", "OLLAMA_API_KEY"); err != nil {
		t.Fatal(err)
	}
	if out := h.out.String(); !strings.Contains(out, `"model_server"`) || strings.Contains(out, "OLLAMA_API_KEY") {
		t.Fatalf("result = %s", out)
	}
	if _, relay = h.profiles(t).FindRelay("acme-opus"); relay.ModelServer.URL != "http://127.0.0.1:11434/v1" || relay.ModelServer.KeyEnv != "OLLAMA_API_KEY" {
		t.Fatalf("model server = %+v", relay.ModelServer)
	}

	h.out.Reset()
	if err := h.run(t, "", "-o", "json", "hives", "list"); err != nil {
		t.Fatal(err)
	}
	if out := h.out.String(); !strings.Contains(out, `"model_server"`) || !strings.Contains(out, `"kind": "local"`) && !strings.Contains(out, `"kind":"local"`) {
		t.Fatalf("hives list = %s", out)
	}

	if err := h.run(t, "", "hives", "relay", "edit", "acme-opus", "--model-server", ""); err != nil {
		t.Fatal(err)
	}
	if _, relay = h.profiles(t).FindRelay("acme-opus"); !relay.ModelServer.IsZero() {
		t.Fatalf("model server kept: %+v", relay.ModelServer)
	}
}

// Moving a relay to Bob drops the previous backend's model, which the relay
// would otherwise report to the hub as Bob's.
func TestHivesRelayEditToBobDropsTheModel(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	withRelayDeps(t, h, "bob", "claude")

	if err := h.run(t, "", "hives", "relay", "edit", "acme-opus", "--backend", "bob"); err != nil {
		t.Fatal(err)
	}
	if out := h.out.String(); !strings.Contains(out, "backend bob, model -, effort") {
		t.Errorf("the receipt does not show the missing model as -:\n%s", out)
	}
	if _, relay := h.profiles(t).FindRelay("acme-opus"); relay == nil || relay.Backend != "bob" || relay.Model != "" {
		t.Fatalf("saved relay = %+v, want bob without a model", relay)
	}

	err := h.run(t, "", "hives", "relay", "edit", "acme-opus", "--backend", "claude")
	if err == nil || !strings.Contains(err.Error(), "needs a model") {
		t.Errorf("back to claude without a model: err = %v, want it to say that it needs a model", err)
	}
	if err := h.run(t, "", "hives", "relay", "edit", "acme-opus", "--backend", "bob", "--model", "named"); err != nil {
		t.Fatal(err)
	}
	if _, relay := h.profiles(t).FindRelay("acme-opus"); relay == nil || relay.Model != "named" {
		t.Errorf("saved relay = %+v, want the model given with --model", relay)
	}

	// Naming the backend the relay already has is not a move: its model stays.
	if err := h.run(t, "", "hives", "relay", "edit", "acme-opus", "--backend", "bob", "--effort", "high"); err != nil {
		t.Fatal(err)
	}
	if _, relay := h.profiles(t).FindRelay("acme-opus"); relay == nil || relay.Model != "named" {
		t.Errorf("saved relay = %+v, want the pinned model kept", relay)
	}
}
