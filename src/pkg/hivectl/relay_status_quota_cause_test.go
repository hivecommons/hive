package hivectl

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

// `relay status` passes on the state and cause the relay wrote beside its quota,
// and leaves both out for a relay that does not write them.
func TestRelayStatusReportsQuotaStateAndCause(t *testing.T) {
	for _, tt := range []struct{ name, quota, want string }{
		{
			"a signed-out AI tool",
			`{"source":"automatic","left_percent":null,"reserve_percent":null,"state":"unknown","cause":"no_credentials"}`,
			`{"source":"automatic","left_percent":null,"reserve_percent":null,"state":"unknown","cause":"no_credentials"}`,
		},
		{
			"a good reading",
			`{"source":"automatic","left_percent":55,"reserve_percent":20,"state":"available","cause":null}`,
			`{"source":"automatic","left_percent":55,"reserve_percent":20,"state":"available"}`,
		},
		{
			"a relay that predates both",
			`{"source":"automatic","left_percent":55,"reserve_percent":20}`,
			`{"source":"automatic","left_percent":55,"reserve_percent":20}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			withFakeRelayProcess(t, &fakeRelayProcess{alive: true})
			writeInstanceFile(t, dir, "contributor-relay.pid", `{"pid":7,"started_at":"2026-12-16T10:00:00Z"}`)
			writeInstanceFile(t, dir, "relay-status.json", `{"pid":7,"started_at":"2026-12-16T10:00:00Z","quota":`+tt.quota+`}`)
			status := InstanceRelayStatus(context.Background(), "acme", "", NewProfileStore(dir))
			got, err := json.Marshal(status.Quota)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("quota = %s, want %s (state %q, reason %q)", got, tt.want, status.State, status.Reason)
			}
		})
	}
	if !slices.Contains(Features(), "relay.status_quota_cause") {
		t.Errorf("features %v lack relay.status_quota_cause", Features())
	}
}
