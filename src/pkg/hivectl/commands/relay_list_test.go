package commands

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

func TestRelayListShowsEveryRunningRelay(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)
	f.add(t, "acme-opus", false)
	f.add(t, "acme-opus.2", true)
	f.add(t, "acme-opus.3", false)
	delete(f.running, "acme-opus.3") // its directory stays, but it is stopped
	f.add(t, "other", false)
	// The relay of a plain `just contribute-hive` keeps its record in the
	// config directory itself, not in an instance directory.
	f.running[filepath.Base(h.dir)] = &hivectl.RelayStatusV1{
		Schema: hivectl.RelayStatusSchemaV1, Name: "(default)", State: hivectl.RelayStateIdle,
	}

	if err := h.run(t, "", "relay", "list"); err != nil {
		t.Fatalf("relay list: %v", err)
	}
	want := "(default): idle\nacme-opus: idle\nacme-opus.2: working · task [task-1]\nother: idle\n"
	if got := h.out.String(); got != want {
		t.Fatalf("relay list printed %q, want %q", got, want)
	}

	if err := h.run(t, "", "-o", "json", "relay", "list"); err != nil {
		t.Fatalf("relay list -o json: %v", err)
	}
	var list struct {
		Schema string `json:"schema"`
		Relays []struct {
			Name string `json:"name"`
		} `json:"relays"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &list); err != nil {
		t.Fatalf("relay list -o json printed %q: %v", h.out.String(), err)
	}
	var names []string
	for _, relay := range list.Relays {
		names = append(names, relay.Name)
	}
	if got := strings.Join(names, " "); list.Schema != "hive.relay.list/v1" || got != "(default) acme-opus acme-opus.2 other" {
		t.Fatalf("relay list -o json has schema %q and relays %q", list.Schema, got)
	}
}

func TestRelayListSaysWhenNothingRuns(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	newFakeRelays(t, h.dir)

	if err := h.run(t, "", "relay", "list"); err != nil {
		t.Fatalf("relay list: %v", err)
	}
	if got, want := h.out.String(), "No relays are running.\n"; got != want {
		t.Fatalf("relay list printed %q, want %q", got, want)
	}

	if err := h.run(t, "", "-o", "json", "relay", "list"); err != nil {
		t.Fatalf("relay list -o json: %v", err)
	}
	var list map[string]json.RawMessage
	if err := json.Unmarshal(h.out.Bytes(), &list); err != nil {
		t.Fatalf("relay list -o json printed %q: %v", h.out.String(), err)
	}
	if got := string(list["relays"]); got != "[]" {
		t.Fatalf("relays = %s, want an empty list", got)
	}
}
