package automerge

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A failed check read must not move a pull request that already waits on a
// person. Seen on projectbluefin/utah#2294 on 2026-12-23: the read of the
// head's checks was refused at 16:35:52Z while the GitHub API budget was
// below the critical reserve, and the stage pass wanted 060-reviewed for a
// head it had parked at 090-ready-for-human-merge.
func TestKeepStageWhileChecksUnreadable(t *testing.T) {
	const head = "523edc1b34dfbc9f89c24017f74841f0a8e3fca5"
	const older = "0000000000000000000000000000000000000000"
	unreadable := stagelabels.Evidence{Checks: stagelabels.CheckSummary{Known: false}}
	readable := stagelabels.Evidence{Checks: stagelabels.CheckSummary{Known: true}}
	reviewed := stagelabels.Route{Stage: stagelabels.Reviewed, Reasons: []string{"checks could not be read"}}
	parked := stagelabels.Route{Stage: stagelabels.NeedsDecision}
	ready := stagelabels.Record{Stage: stagelabels.ReadyForHumanMerge, ActivityHead: head}
	cases := []struct {
		name    string
		prev    stagelabels.Record
		hadPrev bool
		head    string
		route   stagelabels.Route
		e       stagelabels.Evidence
		want    bool
	}{
		{"090 on the same head, checks unreadable", ready, true, head, reviewed, unreadable, true},
		{"085 on the same head, checks unreadable", stagelabels.Record{Stage: stagelabels.NeedsDecision, ActivityHead: head}, true, head, reviewed, unreadable, true},
		{"090 on the same head, checks readable", ready, true, head, reviewed, readable, false},
		{"090 recorded on an older head", stagelabels.Record{Stage: stagelabels.ReadyForHumanMerge, ActivityHead: older}, true, head, reviewed, unreadable, false},
		{"record without a head", stagelabels.Record{Stage: stagelabels.ReadyForHumanMerge}, true, head, reviewed, unreadable, false},
		{"observation without a head", stagelabels.Record{Stage: stagelabels.ReadyForHumanMerge}, true, "", reviewed, unreadable, false},
		{"no record", stagelabels.Record{}, false, head, reviewed, unreadable, false},
		{"060 on the same head", stagelabels.Record{Stage: stagelabels.Reviewed, ActivityHead: head}, true, head, reviewed, unreadable, false},
		{"route is not 060", ready, true, head, parked, unreadable, false},
	}
	for _, tc := range cases {
		if got := keepStageWhileChecksUnreadable(tc.prev, tc.hadPrev, tc.head, tc.route, tc.e); got != tc.want {
			t.Errorf("%s: keep = %v, want %v", tc.name, got, tc.want)
		}
	}
}
