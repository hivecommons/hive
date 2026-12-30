package commands

import (
	"context"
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

// TestCapabilitiesAdvertiseOnlyCommandsThatExist maps each advertised feature
// to the command that provides it, so a feature is never listed for a verb
// this hivectl lacks (#24535, #24536).
func TestCapabilitiesAdvertiseOnlyCommandsThatExist(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTOR_CONFIG_DIR", t.TempDir())
	t.Setenv("HIVE_RELAY_STATUS_FILE", "")
	commandFor := map[string][]string{
		hivectl.FeatureProfilesPreserveUnknown: {"hives", "list"},
		hivectl.FeatureAILoginClaude:           {"ai-login", "claude"},
		hivectl.FeatureAILoginStatus:           {"ai-login", "status"},
		hivectl.FeatureBackendsCheck:           {"backends", "check"},
		hivectl.FeatureHivesRelayBackend:       {"hives", "relay", "edit"},
		hivectl.FeatureHivesSetAITool:          {"hives", "set"},
		hivectl.FeatureGitHubSignInStdin:       {"contribute", "github-sign-in"},
		hivectl.FeatureResult:                  {"hives", "use"},
		hivectl.FeatureRelayStatus:             {"relay", "status"},
		hivectl.FeatureRelayStatusQuota:        {"relay", "status"},
		"relay.status_quota_cause":             {"relay", "status"},
		hivectl.FeatureRelayStatusImagePull:    {"relay", "status"},
		hivectl.FeatureRelayLoginHold:          {"relay", "status"},
		hivectl.FeatureRelayLoginHoldGitHub:    {"relay", "status"},
		hivectl.FeatureRelayQuotaUnmeasurable:  {"relay", "status"},
		hivectl.FeatureRelayStop:               {"relay", "stop"},
		hivectl.FeatureRelayDrain:              {"relay", "drain"},
		hivectl.FeatureRelayResume:             {"relay", "resume"},
		hivectl.FeatureRelayStart:              {"relay", "start"},
		hivectl.FeatureRelayCopies:             {"relay", "stop"},
		hivectl.FeatureHivesShares:             {"hives", "strategy"},
		hivectl.FeatureHivesJSON:               {"hives", "repos"},
		hivectl.FeatureHivesListModel:          {"hives", "list"},
		hivectl.FeatureHivesRelayEdit:          {"hives", "relay", "edit"},
		hivectl.FeatureHivesAuditJSON:          {"hives", "audit"},
		hivectl.FeatureHivesAuditCost:          {"hives", "audit"},
		hivectl.FeatureHivesStats:              {"hives", "stats"},
		hivectl.FeatureHivesLeaderboardOptOut:  {"hives", "optout"},
		hivectl.FeatureHivesWaiting:            {"hives", "waiting"},
		hivectl.FeatureRelayPause:              {"relay", "pause"},
		hivectl.FeatureRelayHandBack:           {"relay", "hand-back"},
		hivectl.FeatureRelayStatusHolds:        {"relay", "status"},
		hivectl.FeatureRelayIntake:             {"relay", "intake"},
		hivectl.FeatureRelayStatusTasks:        {"relay", "status"},
		hivectl.FeatureRelayTaskControl:        {"relay", "task"},
		hivectl.FeatureRelayBudgetDeclaration:  {"hives", "relay", "edit"},
		hivectl.FeatureHivesModelServer:        {"hives", "relay", "edit"},
		hivectl.FeatureRelayTaskPark:           {"relay", "task", "park"},
		hivectl.FeatureRelayPermit:             {"relay", "permit"},
	}
	root := NewRootCommand(strings.NewReader(""), &strings.Builder{}, &strings.Builder{})
	for _, feature := range hivectl.Features() {
		path, ok := commandFor[feature]
		if !ok {
			t.Errorf("feature %q has no command mapped in this test; add it", feature)
			continue
		}
		cmd, rest, err := root.Find(path)
		if err != nil || len(rest) != 0 || cmd.Name() != path[len(path)-1] {
			t.Errorf("feature %q: command %q not found (%v)", feature, strings.Join(path, " "), err)
		}
	}
	for _, want := range []string{hivectl.FeatureResult, hivectl.FeatureRelayDrain, hivectl.FeatureRelayResume} {
		found := false
		for _, feature := range hivectl.Features() {
			found = found || feature == want
		}
		if !found {
			t.Errorf("features %v lack %s", hivectl.Features(), want)
		}
	}
	schemas := hivectl.CurrentCapabilities(context.Background()).Schemas
	if schemas[hivectl.ResultSchema] != 1 || schemas[hivectl.RelayStatusSchema] != 1 {
		t.Fatalf("schemas = %v, want hive.result and hive.relay.status at 1", schemas)
	}
	if resultSchema != hivectl.ResultSchema+"/v1" || hivectl.RelayStatusSchemaV1 != hivectl.RelayStatusSchema+"/v1" {
		t.Fatalf("advertised schema names drifted from the objects written")
	}
}
