package github

import "testing"

// An agent that rewrites its PR body drops the footer that marks the PR as a
// relay's own. The PR must stay the relay's own (hivecommons/hive#25677),
// while a PR that never had the footer still covers its issue.
func TestRelayOwnPRStaysOwnAfterBodyEdit(t *testing.T) {
	c, _ := setupWebhookCacheTest(t)
	c.SetAppBotLogin("hive[bot]")
	var got []PRClaimDelivery
	SetPRClaimsHook(func(d PRClaimDelivery) { got = append(got, d) })
	t.Cleanup(func() { SetPRClaimsHook(nil) })

	const footer = "\n\n---\n🐝 **Hive Agent**: `contributor` | **SHA:** `abc123`\n"
	for _, tc := range []struct {
		name, action, body string
		pr, want           int
	}{
		{"opened with the footer", "opened", "Fixes #7" + footer, 9, 0},
		{"ready after the footer was edited away", "ready_for_review", "Fixes #7", 9, 0},
		{"edited without the footer", "edited", "Fixes #7", 9, 0},
		{"another bot PR that never had the footer", "edited", "Fixes #7", 8, 1},
	} {
		got = nil
		if _, err := c.HandleWebhookEvent("pull_request", webhookPRPayload(tc.action, webhookPRObject(tc.pr, tc.body, "hive[bot]", "open"))); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 {
			t.Fatalf("%s: hook calls = %d, want 1", tc.name, len(got))
		}
		if n := len(got[0].CoveringClaims()); n != tc.want {
			t.Fatalf("%s: covering claims = %d, want %d", tc.name, n, tc.want)
		}
	}
}
