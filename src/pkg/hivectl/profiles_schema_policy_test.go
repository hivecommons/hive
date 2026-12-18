package hivectl

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A profiles.yml written by a NEWER hivectl in the same schema version: every
// level carries a key this hivectl does not know (#24540).
const profilesWithUnknownKeys = `version: 1
active: a
future_top: {mode: strict, weights: [1, 2, 3]}
profiles:
    - name: a
      hub: https://a.example
      registration_token: tok-a
      future_profile: '007'
      selection:
        mode: selected
        repositories: [github/github.com/acme/app]
        future_selection: true
      relays:
        - name: a-second
          backend: claude
          model: opus
          future_relay:
            secret: relay-secret
            nested: [x, {y: z}]
presets:
    - id: p1
      source: https://presets.example/p1.yml
      reviewed_revision: r1
      future_preset: 42
hubs:
    - name: h1
      url: https://hub.example
      follow: "off"
      future_hub: "2026-01-02"
`

// unknownValues decodes a profiles.yml and returns the value of every key
// named future_*, keyed by its path, so the test compares them independently
// of the struct this package decodes into.
func unknownValues(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	out := map[string]any{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch typed := v.(type) {
		case map[string]any:
			for k, child := range typed {
				if strings.HasPrefix(k, "future_") {
					out[path+"/"+k] = child
					continue
				}
				walk(path+"/"+k, child)
			}
		case []any:
			for i, child := range typed {
				walk(path+"/"+strconv.Itoa(i), child)
			}
		}
	}
	walk("", doc)
	return out
}

func TestProfilesSaveKeepsUnknownKeysAtEveryLevel(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	if err := os.WriteFile(store.Path(), []byte(profilesWithUnknownKeys), profilesFileMode); err != nil {
		t.Fatal(err)
	}
	want := unknownValues(t, []byte(profilesWithUnknownKeys))
	for _, path := range []string{"/future_top", "/profiles/0/future_profile", "/profiles/0/selection/future_selection", "/profiles/0/relays/0/future_relay", "/presets/0/future_preset", "/hubs/0/future_hub"} {
		if _, ok := want[path]; !ok {
			t.Fatalf("fixture lacks %s: %v", path, want)
		}
	}

	set, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	// Change known fields at several levels, as an ordinary command would.
	if _, err := set.UpdateRelay("a-second", Relay{Backend: "claude", Model: "sonnet", Effort: "high"}); err != nil {
		t.Fatal(err)
	}
	if err := set.Add(Profile{Name: "b", Hub: "https://b.example", RegistrationToken: "tok-b"}, true); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(set); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	if got := unknownValues(t, saved); !reflect.DeepEqual(got, want) {
		t.Fatalf("unknown keys changed on save:\n got %#v\nwant %#v\nfile:\n%s", got, want, saved)
	}
	// Scalar styles survive, so '007' is still a string and "2026-01-02" is
	// not turned into a timestamp by the next reader.
	for _, literal := range []string{"future_profile: '007'", `future_hub: "2026-01-02"`} {
		if !strings.Contains(string(saved), literal) {
			t.Fatalf("saved file lost %s:\n%s", literal, saved)
		}
	}

	// A second load-and-save round trip is a fixed point.
	again, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(again); err != nil {
		t.Fatal(err)
	}
	resaved, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	if string(resaved) != string(saved) {
		t.Fatalf("second round trip changed the file:\n%s\n---\n%s", saved, resaved)
	}
}

func TestProfilesWithoutUnknownKeysDecodeWithoutUnknownMaps(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	set := &ProfileSet{Version: ProfilesVersion, Profiles: []Profile{{Name: "a", Hub: "https://a.example", Relays: []Relay{{Name: "r", Backend: "claude", Model: "opus"}}}}}
	if err := store.Save(set); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Unknown != nil || loaded.Profiles[0].Unknown != nil || loaded.Profiles[0].Relays[0].Unknown != nil {
		t.Fatalf("unexpected unknown keys: %#v", loaded)
	}
}

func TestRedactedDropsUnknownKeys(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	if err := os.WriteFile(store.Path(), []byte(profilesWithUnknownKeys), profilesFileMode); err != nil {
		t.Fatal(err)
	}
	set, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	original := set.Profiles[0]
	redacted := original.Redacted()
	for _, encode := range []func(any) ([]byte, error){json.Marshal, yaml.Marshal} {
		data, err := encode(redacted)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "future_") || strings.Contains(string(data), "relay-secret") {
			t.Fatalf("redacted profile printed an unknown key: %s", data)
		}
	}
	// Redacting a copy leaves the stored profile's unknown keys alone.
	if original.Unknown == nil || original.Relays[0].Unknown == nil {
		t.Fatal("Redacted mutated the profile it copied")
	}
}

func TestCapabilitiesAdvertisePreserveUnknown(t *testing.T) {
	caps := CurrentCapabilities(context.Background())
	if caps.Schema != CapabilitiesSchema || caps.HivectlVersion == "" {
		t.Fatalf("capabilities header: %#v", caps)
	}
	if caps.Schemas[ProfilesSchema] != ProfilesVersion {
		t.Fatalf("profiles schema version = %d, want %d", caps.Schemas[ProfilesSchema], ProfilesVersion)
	}
	found := false
	for _, feature := range caps.Features {
		found = found || feature == FeatureProfilesPreserveUnknown
	}
	if !found {
		t.Fatalf("features %v lack %s", caps.Features, FeatureProfilesPreserveUnknown)
	}
	signIn := false
	for _, feature := range caps.Features {
		signIn = signIn || feature == "github.sign_in_stdin"
	}
	if !signIn {
		t.Fatalf("features %v lack github.sign_in_stdin", caps.Features)
	}
}
