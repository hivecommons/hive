package github

import "testing"

// A draft or do-not-merge PR can never deliver the work, so the webhook
// preemption lane must not treat it as a cover and yank in-flight contributor
// tasks (hivecommons/hive#25907).
func TestWebhookNeverMergePRDoesNotCover(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(pr map[string]any)
		want   int
	}{
		{"ready PR covers", func(map[string]any) {}, 1},
		{"draft PR covers nothing", func(pr map[string]any) { pr["draft"] = true }, 0},
		{"do-not-merge label covers nothing", func(pr map[string]any) {
			pr["labels"] = []any{map[string]any{"name": "do-not-merge/work-in-progress"}}
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := setupWebhookCacheTest(t)
			c.SetHiveIdentity(HiveIdentity{AppLogin: "hive-app[bot]"})
			var got []PRClaimDelivery
			SetPRClaimsHook(func(d PRClaimDelivery) { got = append(got, d) })
			t.Cleanup(func() { SetPRClaimsHook(nil) })
			pr := webhookPRObject(9, "Fixes #7", "hive-app[bot]", "open")
			tc.mutate(pr)
			if _, err := c.HandleWebhookEvent("pull_request", webhookPRPayload("opened", pr)); err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 {
				t.Fatalf("hook calls = %d, want 1", len(got))
			}
			if n := len(got[0].CoveringClaims()); n != tc.want {
				t.Fatalf("covering claims = %d, want %d", n, tc.want)
			}
			if n := len(webhookPRCoverIssues(got[0])); n != tc.want {
				t.Fatalf("cover issues = %d, want %d", n, tc.want)
			}
		})
	}
}
