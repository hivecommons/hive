package commands

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

func TestCapabilitiesCommandListsPreserveUnknown(t *testing.T) {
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
	if err := json.Unmarshal([]byte(out.String()), &report); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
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
