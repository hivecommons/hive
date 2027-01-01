package config

import "testing"

// The takeover of a contributor's draft needs the offer that hands the hive's
// copy to a worker (hivecommons/hive#27329).
func TestDraftTakeoverFollowsTheOwnDraftOffer(t *testing.T) {
	for _, tc := range []struct {
		name string
		hub  HubConfig
		want bool
	}{
		{"simple workflow", HubConfig{WorkflowMode: WorkflowModeSimple}, true},
		{"simple workflow, offer off", HubConfig{WorkflowMode: WorkflowModeSimple, PRWaitOwnDraftIdle: PRWaitOff}, false},
		{"detailed workflow", HubConfig{WorkflowMode: WorkflowModeDetailed}, true},
		{"detailed workflow, offer off", HubConfig{WorkflowMode: WorkflowModeDetailed, PRWaitOwnDraftIdle: PRWaitOff}, false},
	} {
		if got := tc.hub.DraftTakeoverEnabled(); got != tc.want {
			t.Errorf("%s: DraftTakeoverEnabled = %v, want %v", tc.name, got, tc.want)
		}
	}
}
