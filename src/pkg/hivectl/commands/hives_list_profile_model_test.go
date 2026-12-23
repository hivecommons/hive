package commands

import (
	"encoding/json"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// A program that starts a profile's relay reads the backend, model and effort
// the profile itself saves from `hives list -o json`. Those are not the values
// of the profile's named relays, and a profile that saves none omits the keys.
func TestHivesListJSONReportsProfileBackendModelEffort(t *testing.T) {
	h := newHivesHarness(t)
	set := twoHivesWithRelay()
	set.Profiles[0].Backend = "codex"
	set.Profiles[0].Model = "gpt-5"
	set.Profiles[0].Effort = "medium"
	h.seed(t, set)

	if err := h.run(t, "", "hives", "list", "-o", "json"); err != nil {
		t.Fatalf("hives list -o json: %v", err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(h.out.Bytes(), &rows); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, h.out.String())
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	byName := map[string]map[string]any{}
	for _, row := range rows {
		name, _ := row["name"].(string)
		byName[name] = row
	}

	acme := byName["acme"]
	if acme["backend"] != "codex" || acme["model"] != "gpt-5" || acme["effort"] != "medium" {
		t.Fatalf("acme row has backend %v, model %v, effort %v; want codex, gpt-5, medium", acme["backend"], acme["model"], acme["effort"])
	}
	relays, _ := acme["relays"].([]any)
	if len(relays) != 1 {
		t.Fatalf("acme row has %d relays, want 1", len(relays))
	}
	relay, _ := relays[0].(map[string]any)
	if relay["backend"] != "claude" || relay["model"] != "claude-opus-4-6" || relay["effort"] != "high" {
		t.Fatalf("acme-opus relay has backend %v, model %v, effort %v; want claude, claude-opus-4-6, high", relay["backend"], relay["model"], relay["effort"])
	}

	other := byName["other"]
	for _, key := range []string{"backend", "model", "effort"} {
		if value, present := other[key]; present {
			t.Errorf("other row carries %q = %v; a profile that saves none must leave the key out", key, value)
		}
	}

	advertised := false
	for _, feature := range hivectl.Features() {
		advertised = advertised || feature == hivectl.FeatureHivesListModel
	}
	if !advertised {
		t.Fatalf("hivectl.Features() does not list %q", hivectl.FeatureHivesListModel)
	}
}
