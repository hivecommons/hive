package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// The row of a confirmed stall names the check, is not "running", and moves
// only while the hive re-runs the job (hivecommons/hive#29015).
func TestStalledCheckRowTextAndState(t *testing.T) {
	cases := []struct {
		recovery, text string
		state          askpolicy.State
	}{
		{github.CIReportingRecoveryHiveRerun, "the hive re-runs its job", askpolicy.StateMoving},
		{github.CIReportingRecoveryOwner, "only a re-run of it finishes it", askpolicy.StateOutsideWait},
	}
	for _, tc := range cases {
		activity := &StageTrackerActivity{Head: "cafe", State: "running", Active: true, ChecksPending: []string{"tools"}}
		stageTrackerMarkStalledCheck(activity, &github.MergeVerdict{CIReportingStall: &github.CIReportingObservation{
			State: "stalled", HeadSHA: "cafe", Check: "tools", Recovery: tc.recovery}})
		if activity.Active || !strings.HasPrefix(activity.Caption, "CI stuck") || len(activity.ChecksStuck) != 1 {
			t.Fatalf("%s: activity = %+v", tc.recovery, activity)
		}
		got := askpolicy.Resolve(askpolicy.Facts{Kind: askpolicy.KindPR, Author: askpolicy.TrustHive,
			CI: askpolicy.CIPending, StuckCheck: "tools", StuckCheckRerun: activity.stallRerun}, nil)
		if got.State != tc.state || got.Step == nil || !strings.Contains(got.Step.Why, "tools") || !strings.Contains(got.Step.Why, tc.text) {
			t.Fatalf("%s: outcome = %+v step %+v", tc.recovery, got, got.Step)
		}
	}
}

// A blocked head waits on the stalled check too: a person is asked once the
// hive's re-run failed, and not while it is pending.
func TestStalledCheckOnABlockedHead(t *testing.T) {
	pr := ciStallTestPR("stage/060-reviewed")
	pr.MergeableState = "blocked"
	for recovery, want := range map[string]bool{github.CIReportingRecoveryOwner: true, github.CIReportingRecoveryHiveRerun: false} {
		verdict := ciStallWith(func(v *github.MergeVerdict) {
			v.State, v.CIReportingStall.Recovery = github.MergeVerdictBlocked, recovery
		})
		got := decidePROwnershipGated(pr, verdict, false, config.DashboardIssueBandsConfig{}, ownershipEnv11565(5))
		if (got.ReasonCode == OwnershipReasonCIReportingStalled) != want {
			t.Fatalf("%s: ownership = %+v, want asked %v", recovery, got, want)
		}
	}
}
