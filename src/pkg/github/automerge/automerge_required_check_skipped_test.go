package automerge

import (
	"context"
	"testing"
	"time"
)

// projectbluefin/utah#1836 (hivecommons/hive#22898): branch protection
// requires `build_main / Check all testing builds successful`, a context the
// reusable workflow behind job build_main reports. On a fork head the
// workflow skips build_main (the fork cannot write the kernel cache), so
// GitHub creates one check run "build_main" concluded skipped and never the
// required context. The lane must say so — required-check-skipped:<ctx>,
// which parks the PR at 085 — instead of required-check-missing:<ctx>, which
// held it at 060 for a week as "CI not triggered yet".
func TestContributorLaneRequiredCheckProducerSkippedOnForkHead(t *testing.T) {
	const check = "build_main / Check all testing builds successful"
	for _, tc := range []struct {
		name      string
		checkRuns []map[string]any
		want      string
	}{
		{
			name: "producing job skipped",
			checkRuns: []map[string]any{
				{"id": 1, "name": "build", "status": "completed", "conclusion": "success"},
				{"id": 2, "name": "kernel_cache", "status": "completed", "conclusion": "success"},
				{"id": 3, "name": "build_main", "status": "completed", "conclusion": "skipped"},
			},
			want: requiredCheckSkippedPrefix + check,
		},
		{
			name: "producing job not reported yet",
			checkRuns: []map[string]any{
				{"id": 1, "name": "build", "status": "completed", "conclusion": "success"},
				{"id": 2, "name": "kernel_cache", "status": "completed", "conclusion": "success"},
			},
			want: requiredCheckMissingPrefix + check,
		},
		{
			name: "an unrelated job skipped",
			checkRuns: []map[string]any{
				{"id": 1, "name": "build", "status": "completed", "conclusion": "success"},
				{"id": 3, "name": "build_mainline", "status": "completed", "conclusion": "skipped"},
			},
			want: requiredCheckMissingPrefix + check,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := validContributorFixture()
			fx.baseRef = "main"
			fx.body = "Part of #42\n\nSome change."
			fx.issueComments = nil
			fx.headRepo = "Karibhou/widget"
			fx.requiredContexts = []string{"ci/build", check}
			fx.checkRuns = tc.checkRuns
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			policy := defaultContributorLanePolicy()
			policy.RegistryTiersSufficient = true
			clock := &contributorLaneClock{at: time.Date(2026, 12, 11, 0, 46, 0, 0, time.UTC)}
			engine := newContributorLaneEngine(api.URL, policy, clock, Options{ContributorRegistryTier: registryTiers(map[string]string{contributorLaneTestAuthor: "trusted"}), ContributorSoak: soakedTracker(clock)})

			_, reason, err := engine.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy)
			if err != nil {
				t.Fatal(err)
			}
			if reason != tc.want {
				t.Fatalf("reason = %q, want %q", reason, tc.want)
			}
			if fx.merges != 0 {
				t.Fatalf("merges = %d, want 0", fx.merges)
			}
		})
	}
}
