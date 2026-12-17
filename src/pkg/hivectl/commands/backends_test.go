package commands

import (
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

func withBackendsSeams(t *testing.T, store *hivectl.ProfileStore, installed ...string) {
	t.Helper()
	prevStore, prevLook := backendsStore, backendsLookPath
	backendsStore = func() (*hivectl.ProfileStore, error) { return store, nil }
	backendsLookPath = func(bin string) (string, error) {
		for _, name := range installed {
			if name == bin {
				return "/usr/bin/" + bin, nil
			}
		}
		return "", errors.New("not found")
	}
	t.Cleanup(func() { backendsStore, backendsLookPath = prevStore, prevLook })
}

func TestBackendsCheckAndList(t *testing.T) {
	h := newHivesHarness(t)
	withBackendsSeams(t, h.store, "claude")

	if err := h.run(t, "", "-o", "json", "backends", "check", "claude"); err != nil {
		t.Fatalf("check claude: %v", err)
	}
	if out := h.out.String(); !strings.Contains(out, `"recorded"`) || !strings.Contains(out, "/usr/bin/claude") {
		t.Fatalf("check output: %s", out)
	}
	checked, err := h.store.CheckedBackends()
	if err != nil || len(checked) != 1 || checked[0] != "claude" {
		t.Fatalf("checked = %v, %v", checked, err)
	}

	h.out.Reset()
	if err := h.run(t, "", "backends", "check", "claude", "--no-record"); err != nil {
		t.Fatalf("check --no-record: %v", err)
	}
	if !strings.Contains(h.out.String(), "not recorded") {
		t.Fatalf("table output: %s", h.out.String())
	}

	h.out.Reset()
	if err := h.run(t, "", "backends", "check", "goose"); err == nil {
		t.Fatal("a missing executable must fail")
	}
	if err := h.run(t, "", "backends", "check", "nope"); err == nil {
		t.Fatal("an unknown backend must fail")
	}

	h.out.Reset()
	if err := h.run(t, "", "-o", "json", "backends", "list"); err != nil {
		t.Fatalf("list json: %v", err)
	}
	if !strings.Contains(h.out.String(), `"items"`) {
		t.Fatalf("list json: %s", h.out.String())
	}
	h.out.Reset()
	if err := h.run(t, "", "backends", "list"); err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(h.out.String(), "claude") || !strings.Contains(h.out.String(), "checked=true") {
		t.Fatalf("list table: %s", h.out.String())
	}
}

func TestHivesRelayEditBackendMustBeChecked(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	if err := h.run(t, "", "hives", "relay", "edit", "acme-opus", "--backend", "goose"); err == nil {
		t.Fatal("an unchecked backend must be refused")
	}
	withBackendsSeams(t, h.store, "goose")
	if err := h.run(t, "", "backends", "check", "goose"); err != nil {
		t.Fatal(err)
	}
	if err := h.run(t, "", "hives", "relay", "edit", "acme-opus", "--backend", "goose"); err != nil {
		t.Fatalf("checked backend: %v", err)
	}
	if _, relay := h.profiles(t).FindRelay("acme-opus"); relay == nil || relay.Backend != "goose" {
		t.Fatalf("saved relay = %+v", relay)
	}
}
