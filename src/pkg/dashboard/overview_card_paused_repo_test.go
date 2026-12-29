package dashboard

import "testing"

// The hive writes nothing to a paused repository, so a stage label there can
// outlive what it was waiting for. Such a row is paused from the dashboard,
// not "No rule matched".
func TestOverviewCardPausedRepoIsNotUnexplained(t *testing.T) {
	pr := cardPR(953, "alice", "stage/085-needs-decision")
	for _, tc := range []struct {
		name   string
		paused bool
		want   string
	}{
		{"running repo", false, cardBandUnexplained},
		{"paused repo", true, cardBandHumanHold},
	} {
		repo := FrontendRepo{Full: cardTestRepo, Name: "demo", Paused: tc.paused, OpenPrs: []any{pr}}
		res := overviewCardClassify(&StatusPayload{Repos: []FrontendRepo{repo}}, cardTestInputs(nil))
		got, ok := res.band(ownershipKindPR, cardTestRepo, pr.Number)
		if !ok || got.Key != tc.want {
			t.Errorf("%s: band %q, want %q", tc.name, got.Key, tc.want)
		}
	}
}
