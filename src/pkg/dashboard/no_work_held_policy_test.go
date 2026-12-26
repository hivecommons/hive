package dashboard

import (
	"slices"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The hive parks a pull request with needs-human after a worker reports
// "nothing to change". That label alone turns native-queue-policy red, and the
// new red used to lift the very report the park was about, so the head went
// back to the workers.
func TestParkLabelDoesNotLiftTheNoWorkRecord(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before []string
		after  []string
		label  bool
		stands bool
	}{
		{"red head, the label adds its own red", []string{"docker (hive)"}, []string{"docker (hive)", "native-queue-policy"}, true, true},
		{"green head, the label adds its own red", nil, []string{"native-queue-policy"}, true, true},
		{"another check fails too", []string{"docker (hive)"}, []string{"docker (hive)", "lint", "native-queue-policy"}, true, false},
		{"the policy check fails without the label", []string{"docker (hive)"}, []string{"docker (hive)", "native-queue-policy"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := noWorkLaneTestServer(t)
			pr := ghpkg.PullRequest{Number: 25724, Author: "clubanderson", HeadSHA: "aaa", CIStatus: "success",
				Labels: []string{"stage/072-returned-to-contributor", "author/clanker"}}
			if len(tc.before) > 0 {
				pr.CIStatus, pr.FailingChecks = "failure", tc.before
			}
			listPR(s, pr)
			seen := clankerLaneHeadSignalsOf(pr)
			if !s.clankerLaneClaims().recordNoWork("hivecommons/hive", 25724, clankerLaneNoWork{HeadSHA: "aaa", Outcome: clankerLaneOutcomeNoWorkNeeded, Seen: &seen}) {
				t.Fatal("setup: record refused")
			}
			parked := pr
			parked.CIStatus, parked.FailingChecks = "failure", tc.after
			if tc.label {
				parked.Labels = append(slices.Clone(pr.Labels), "needs-human")
			}
			listPR(s, parked)
			if _, held := s.standingNoWork(s.clankerLaneClaims(), "hivecommons/hive", 25724, "aaa"); held != tc.stands {
				t.Fatalf("record stands = %v, want %v", held, tc.stands)
			}
		})
	}
}
