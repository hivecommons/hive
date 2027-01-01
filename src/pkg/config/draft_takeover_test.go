package config

import "testing"

// The takeover of a contributor's draft needs the offer that hands the hive's
// copy to a worker (hivecommons/hive#27329).
func TestDraftTakeoverFollowsTheOwnDraftOffer(t *testing.T) {
	off := false
	for _, tc := range []struct {
		name   string
		hub    HubConfig
		rework *bool
		want   bool
	}{
		{"simple workflow", HubConfig{WorkflowMode: WorkflowModeSimple}, nil, true},
		{"simple workflow, offer off", HubConfig{WorkflowMode: WorkflowModeSimple, PRWaitOwnDraftIdle: PRWaitOff}, nil, false},
		{"detailed workflow", HubConfig{WorkflowMode: WorkflowModeDetailed}, nil, true},
		{"detailed workflow, offer off", HubConfig{WorkflowMode: WorkflowModeDetailed, PRWaitOwnDraftIdle: PRWaitOff}, nil, false},
		{"simple workflow, detailed lane off", HubConfig{WorkflowMode: WorkflowModeSimple}, &off, true},
		{"detailed workflow, detailed lane off", HubConfig{WorkflowMode: WorkflowModeDetailed}, &off, false},
	} {
		cfg := Config{Hub: tc.hub, Contribute: ContributeConfig{HiveAuthoredRework: tc.rework}}
		if got := cfg.DraftTakeoverEnabled(); got != tc.want {
			t.Errorf("%s: DraftTakeoverEnabled = %v, want %v", tc.name, got, tc.want)
		}
	}
}
