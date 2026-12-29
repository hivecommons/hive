package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

// A not_writable report speaks for the worker that made it. Observed
// 2026-12-29 on hivecommons/hive#27983 (hive v6): another login's lane worker
// reported that it would not push to the author's branch, and the hive took the
// pull request from every worker and asked the owner, while the author's relays
// were connected and could push it (hivecommons/hive#27988).
func TestNotWritableReportBindsOnlyItsReporter(t *testing.T) {
	for _, tc := range []struct {
		name, holder, outcome string
		want                  fixTake
	}{
		{"another login could not push", "farm#w1", clankerLaneOutcomeNotWritable, fixTakeLent},
		{"this login could not push", "reader#w1", clankerLaneOutcomeNotWritable, fixTakeNo},
		{"another login says superseded", "farm#w1", clankerLaneOutcomeSuperseded, fixTakeNo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lp := newLentPushHub(t, config.FixLentPushAlways)
			it := fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", OpenedAt: time.Now().Add(-time.Hour)}
			if !lp.srv.clankerLaneClaims().recordNoWork(it.Repo, it.Number, clankerLaneNoWork{Outcome: tc.outcome, Holder: tc.holder, HeadSHA: it.HeadSHA}) {
				t.Fatal("not recorded")
			}
			if got := lp.hub.takeableFixes(lp.reader, []fixqueue.Item{it})[it.Key()]; got != tc.want {
				t.Fatalf("take = %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("the owner is not asked while the author's relay is connected", func(t *testing.T) {
		hub, s, _ := reworkHub(t)
		it := findingPR()
		it.Author = "alice"
		claims := s.clankerLaneClaims()
		if !claims.recordNoWork(it.Repo, it.Number, clankerLaneNoWork{Outcome: clankerLaneOutcomeNotWritable, Holder: "farm#w1", HeadSHA: it.Head}) {
			t.Fatal("not recorded")
		}
		if got := s.simplePRFinding(it, claims); got == "" {
			t.Fatal("with the author away the owner must be asked")
		}
		fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
		if got := s.simplePRFinding(it, claims); got != "" {
			t.Fatalf("with the author's relay connected: finding = %q, want none", got)
		}
	})
}
