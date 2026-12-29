package dashboard

import "testing"

// The hive writes nothing to a paused repository, so a stage label there can
// outlive what it was waiting for. Such a row is paused from the dashboard,
// not "No rule matched". A row that already has a band keeps it.
func TestOverviewCardPausedRepoIsNotUnexplained(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stage  string
		paused bool
		want   string
	}{
		{"running repo", "stage/085-needs-decision", false, cardBandUnexplained},
		{"paused repo", "stage/085-needs-decision", true, cardBandHumanHold},
		{"paused repo, row with a band", "stage/050-review-pending", true, cardBandWorking},
	} {
		pr := cardPR(953, "alice", tc.stage)
		repo := FrontendRepo{Full: cardTestRepo, Name: "demo", Paused: tc.paused, OpenPrs: []any{pr}}
		res := overviewCardClassify(&StatusPayload{Repos: []FrontendRepo{repo}}, cardTestInputs(nil))
		got, ok := res.band(ownershipKindPR, cardTestRepo, pr.Number)
		if !ok || got.Key != tc.want {
			t.Errorf("%s: band %q, want %q", tc.name, got.Key, tc.want)
		}
	}
}
