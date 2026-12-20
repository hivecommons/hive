package github

import "testing"

// A relay that opens its PR with the hive's app token has the bot as the PR
// author, so the cover preemption took the relay's own task away
// (hivecommons/hive#25665). Such a PR must cover nothing; one by the hive's
// own agents, or by a person who copied the footer, still must.
func TestRelayOwnAppTokenPRDoesNotCoverItsTask(t *testing.T) {
	c, _ := setupWebhookCacheTest(t)
	c.SetAppBotLogin("hive[bot]")
	var got []PRClaimDelivery
	SetPRClaimsHook(func(d PRClaimDelivery) { got = append(got, d) })
	t.Cleanup(func() { SetPRClaimsHook(nil) })

	footer := func(agent string) string {
		return "Fixes #7\n\n---\n🐝 **Hive Agent**: `" + agent + "` | **SHA:** `abc123`\n"
	}
	for _, tc := range []struct {
		name, author, body string
		want               int
	}{
		{"scanner's PR", "hive[bot]", footer("scanner"), 1},
		{"bot PR with no footer", "hive[bot]", "Fixes #7", 1},
		{"person who copied the footer", "alice", footer("contributor"), 1},
		{"relay's own PR", "hive[bot]", footer("contributor"), 0},
	} {
		got = nil
		if _, err := c.HandleWebhookEvent("pull_request", webhookPRPayload("opened", webhookPRObject(9, tc.body, tc.author, "open"))); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 {
			t.Fatalf("%s: hook calls = %d, want 1", tc.name, len(got))
		}
		if claimed := got[0].ClaimedIssues(); len(claimed) != 1 || claimed[0] != 7 {
			t.Fatalf("%s: ClaimedIssues = %v, want [7]", tc.name, claimed)
		}
		if n := len(got[0].CoveringClaims()); n != tc.want {
			t.Fatalf("%s: covering claims = %d, want %d", tc.name, n, tc.want)
		}
	}
}
