package commands

import (
	"strings"
	"testing"
)

func TestHivesSetSharesAndSharesStrategyProjection(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "", "hives", "set", "other", "--shares", "3"); err != nil {
		t.Fatal(err)
	}
	if got := h.profiles(t).Profiles[1].Shares; got != 3 {
		t.Fatalf("stored shares %d", got)
	}
	if err := h.run(t, "", "hives", "strategy", "shares"); err != nil {
		t.Fatal(err)
	}
	env := h.env(t)
	if !strings.Contains(env, "HIVE_HUB_SHARES=1,3") || !strings.Contains(env, "HIVE_COMMONS_STRATEGY=shares") {
		t.Fatalf("projection lacks shares:\n%s", env)
	}
	for _, shares := range []string{"0", "-2", "1001"} {
		if err := h.run(t, "", "hives", "set", "other", "--shares", shares); err == nil {
			t.Fatalf("--shares %s must fail", shares)
		}
	}
}

func TestHivesStrategyAndSetReportResults(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "", "-o", "json", "hives", "strategy", "shares"); err != nil {
		t.Fatal(err)
	}
	res := decodeOneResult(t, h.out.String())
	if !res.OK || !res.Changed || res.Command != "hives strategy" || !strings.Contains(h.out.String(), `"strategy":"shares"`) && !strings.Contains(h.out.String(), `"strategy": "shares"`) {
		t.Fatalf("strategy result: %s", h.out.String())
	}
	if err := h.run(t, "", "-o", "json", "hives", "strategy"); err != nil {
		t.Fatal(err)
	}
	if res := decodeOneResult(t, h.out.String()); res.Changed {
		t.Fatalf("a read must not report a change: %s", h.out.String())
	}
	if err := h.run(t, "", "-o", "json", "hives", "repos", "acme", "--select", "none"); err != nil {
		t.Fatal(err)
	}
	if res := decodeOneResult(t, h.out.String()); !res.OK || res.Command != "hives repos" || res.Data == nil {
		t.Fatalf("repos edit result: %s", h.out.String())
	}
}

func TestHivesRelayEditChangesModelAndEffort(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	if err := h.run(t, "", "-o", "json", "hives", "relay", "edit", "acme-opus", "--model", "claude-sonnet-5", "--effort", "low"); err != nil {
		t.Fatal(err)
	}
	if res := decodeOneResult(t, h.out.String()); !res.OK || res.Target != "acme-opus" || res.Command != "hives relay edit" {
		t.Fatalf("edit result: %s", h.out.String())
	}
	_, relay := h.profiles(t).FindRelay("acme-opus")
	if relay == nil || relay.Model != "claude-sonnet-5" || relay.Effort != "low" || relay.Backend != "claude" {
		t.Fatalf("saved relay = %+v", relay)
	}
	for _, args := range [][]string{
		{"hives", "relay", "edit", "acme-opus"},
		{"hives", "relay", "edit", "missing", "--model", "m"},
		{"hives", "relay", "edit", "acme-opus", "--effort", "bogus"},
	} {
		if err := h.run(t, "", args...); err == nil {
			t.Fatalf("%v must fail", args)
		}
	}
}
