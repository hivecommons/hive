package commands

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

func TestCapabilitiesCommandListsPreserveUnknown(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTOR_CONFIG_DIR", t.TempDir())
	t.Setenv("HIVE_RELAY_STATUS_FILE", "")
	var out, errOut strings.Builder
	root := NewRootCommand(strings.NewReader(""), &out, &errOut)
	root.SetArgs([]string{"capabilities", "-o", "json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("capabilities: %v (stderr: %s)", err, errOut.String())
	}
	var report struct {
		Schema         string         `json:"schema"`
		HivectlVersion string         `json:"hivectl_version"`
		Schemas        map[string]int `json:"schemas"`
		Features       []string       `json:"features"`
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(out.String()), &report); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	if err := json.Unmarshal([]byte(out.String()), &raw); err != nil {
		t.Fatal(err)
	}
	if value, ok := raw["contributor_protocol_version"]; !ok || value != nil {
		t.Fatalf("contributor_protocol_version = %v (present = %t), want null without a live relay", value, ok)
	}
	if report.Schema != hivectl.CapabilitiesSchema || report.HivectlVersion == "" {
		t.Fatalf("report header: %+v", report)
	}
	if report.Schemas[hivectl.ProfilesSchema] != hivectl.ProfilesVersion {
		t.Fatalf("schemas: %v", report.Schemas)
	}
	found := false
	for _, feature := range report.Features {
		found = found || feature == hivectl.FeatureProfilesPreserveUnknown
	}
	if !found {
		t.Fatalf("features %v lack %s", report.Features, hivectl.FeatureProfilesPreserveUnknown)
	}
}

func TestCapabilitiesCommandTableShowsOneRowPerField(t *testing.T) {
	var out, errOut strings.Builder
	root := NewRootCommand(strings.NewReader(""), &out, &errOut)
	root.SetArgs([]string{"capabilities", "-o", "table"})
	if err := root.Execute(); err != nil {
		t.Fatalf("capabilities: %v (stderr: %s)", err, errOut.String())
	}
	rows := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		key, value, _ := strings.Cut(line, " ")
		rows[key] = strings.TrimSpace(value)
	}
	if rows["schema"] != hivectl.CapabilitiesSchema {
		t.Fatalf("schema row = %q, want %q (table output:\n%s)", rows["schema"], hivectl.CapabilitiesSchema, out.String())
	}
	if !strings.Contains(rows["features"], hivectl.FeatureProfilesPreserveUnknown) {
		t.Fatalf("features row = %q lacks %s", rows["features"], hivectl.FeatureProfilesPreserveUnknown)
	}
	if _, ok := rows["hivectl_version"]; !ok {
		t.Fatalf("no hivectl_version row in table output:\n%s", out.String())
	}
}
