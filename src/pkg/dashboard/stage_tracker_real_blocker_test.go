package dashboard

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/evidence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// listPR replaces #number of the lane fixture's status with pr.
func listPR(s *Server, pr ghpkg.PullRequest) *StatusPayload {
	s.statusMu.RLock()
	old := s.status
	s.statusMu.RUnlock()
	status := minimalPayload()
	status.HiveID = old.HiveID
	repo := old.Repos[0]
	repo.OpenPrs = []any{FrontendPR{PullRequest: pr}}
	status.Repos = []FrontendRepo{repo}
	s.UpdateStatus(status)
	return status
}

func realBlockerRow(t *testing.T, s *Server, pr ghpkg.PullRequest, stage stagelabels.Stage, reason string) StageTrackerItem {
	t.Helper()
	pr.Labels = append(pr.Labels, stage.Label())
	status := listPR(s, pr)
	s.stageStore.ObserveHead(stagelabels.Key("hivecommons/hive", pr.Number), pr.HeadSHA, stage, reason)
	return trackerItem(t, s.buildStageTracker(status, s.stageStore, time.Date(2026, 12, 20, 12, 5, 0, 0, time.UTC)), "pr", pr.Number)
}

// The four rows of hivecommons/hive#26372, as the board now words them.
func TestRowsNameTheRealBlocker(t *testing.T) {
	t.Run("returned PR: a fix comes before the next review", func(t *testing.T) {
		out := trackerUnknownActivity("aaa", stageTrackerReviewNoDataCaption("aaa"))
		it := &StageTrackerItem{Kind: "pr", Head: "aaa", Stage: stagelabels.ReturnedToContributor.Number(), CIActivity: &StageTrackerActivity{Head: "aaa", State: "failing"}}
		stageTrackerReviewFallbackState(out, stageTrackerReviewFallbackInputsFor(it, ghpkg.PullRequest{}, true))
		if out.Caption != "Review · not started · a fix is owed first" || strings.Contains(out.Detail, "reviewer is next") {
			t.Fatalf("returned PR reads %q (%s)", out.Caption, out.Detail)
		}
	})
	t.Run("conflicting PR is not ready", func(t *testing.T) {
		s := authorOwnedLaneTestServer(t)
		it := realBlockerRow(t, s, ghpkg.PullRequest{Number: 558, Author: "clubanderson", HeadSHA: "aaa", BaseRef: "main", CIStatus: "success", MergeableState: "dirty", Mergeable: ghpkg.MergeableNo},
			stagelabels.AwaitingMergeAdmission, "ci-failed-run:Link check=cancelled")
		if it.Caption != "Approved, but it conflicts with main; it cannot merge until the conflict is resolved" {
			t.Fatalf("caption = %q", it.Caption)
		}
		if it.MergeGate == nil || it.MergeGate.State == MergeGateStateReady || it.MergeGate.Reason != mergeGateReasonConflicting {
			t.Fatalf("merge gate = %+v, want held on the conflict", it.MergeGate)
		}
		if it.HumanGate == nil || it.HumanGate.WaitingOn == nil || it.HumanGate.WaitingOn.Kind != gateWaitConflict {
			t.Fatalf("waiting on = %+v, want the conflict", it.HumanGate)
		}
	})
	t.Run("an unfinished optional run is named, not ready", func(t *testing.T) {
		s := authorOwnedLaneTestServer(t)
		it := realBlockerRow(t, s, ghpkg.PullRequest{Number: 558, Author: "clubanderson", HeadSHA: "aaa", BaseRef: "main", CIStatus: "success", MergeableState: "clean", Mergeable: ghpkg.MergeableYes},
			stagelabels.AwaitingMergeAdmission, "ci-failed-run:Link check=cancelled")
		if !strings.Contains(it.Caption, "Link check=cancelled") || strings.HasPrefix(it.Caption, "Green") || it.MergeGate == nil || it.MergeGate.State == MergeGateStateReady {
			t.Fatalf("caption = %q, gate %+v", it.Caption, it.MergeGate)
		}
	})
	t.Run("withheld as nothing to change", func(t *testing.T) {
		s := noWorkLaneTestServer(t)
		pr := ghpkg.PullRequest{Number: 25724, Author: "clubanderson", HeadSHA: "aaa", CIStatus: "failure", FailingChecks: []string{"build-and-test"}}
		listPR(s, pr)
		if !s.clankerLaneClaims().recordNoWork("hivecommons/hive", 25724, clankerLaneNoWork{HeadSHA: "aaa", Outcome: clankerLaneOutcomeNoWorkNeeded, Reason: "flaky test in a package this PR does not touch"}) {
			t.Fatal("record refused")
		}
		off := false
		s.deps.Config.AutoMerge.CIRerun.Enabled = &off
		if it := realBlockerRow(t, s, pr, stagelabels.ReturnedToContributor, "check-failure"); !strings.Contains(it.Caption, noChangeWaitPerson) || it.Actor != "maintainer" {
			t.Fatalf("with re-runs switched off: %q, actor %q", it.Caption, it.Actor)
		}
		// Not set is the default, and the re-run a worker asked for is on
		// then (hivecommons/hive#27632).
		s.deps.Config.AutoMerge.CIRerun.Enabled = nil
		it := realBlockerRow(t, s, pr, stagelabels.ReturnedToContributor, "check-failure")
		if !strings.HasPrefix(it.Caption, "Nothing to change at this head") || !strings.Contains(it.Caption, noChangeWaitRerun) || !strings.Contains(it.Caption, "flaky test") {
			t.Fatalf("caption = %q", it.Caption)
		}
		if it.HumanGate == nil || it.HumanGate.WaitingOn == nil || !strings.Contains(it.HumanGate.WaitingOn.Text, noChangeWaitRerun) {
			t.Fatalf("waiting on = %+v", it.HumanGate)
		}
	})
	t.Run("required check that never reports", func(t *testing.T) {
		s := authorOwnedLaneTestServer(t)
		it := realBlockerRow(t, s, ghpkg.PullRequest{Number: 565, Author: "clubanderson", HeadSHA: "aaa", CIStatus: "pending"},
			stagelabels.NeedsDecision, prstage.RequiredCheckNeverReportedPrefix+"build-and-test (20)")
		if !strings.Contains(it.Caption, "build-and-test (20)") || !strings.Contains(it.Caption, "a maintainer must fix the required check name") {
			t.Fatalf("caption = %q", it.Caption)
		}
	})
}

func TestCancelledRunReasonNamesTheRun(t *testing.T) {
	got := humanizeStageReason(prstage.StageReasonCIRerunCancelledPrefix + "Link check")
	if !strings.HasPrefix(got, "Link check was cancelled") || !strings.Contains(got, "a maintainer must re-run it") {
		t.Fatalf("caption clause = %q", got)
	}
}

func TestFrontLeftReasonNamesNoPullRequest(t *testing.T) {
	if got := humanizeStageReason(prstage.StageReasonBaseRefreshFrontLeft); got != "the PR ahead of it merged or closed; next in line for a base refresh" {
		t.Fatalf("caption clause = %q", got)
	}
}

// hivecommons/hive#26368: what lifts a nothing-to-change record while the head
// stands still, and what does not.
func TestNoChangeRecordLiftsOnNewInformation(t *testing.T) {
	base := ghpkg.PullRequest{Number: 25724, Author: "clubanderson", HeadSHA: "aaa", CIStatus: "failure", FailingChecks: []string{"build-and-test"},
		Labels: []string{"stage/072-returned-to-contributor", "author/clanker"}}
	for _, tc := range []struct {
		name   string
		change func(*ghpkg.PullRequest)
		stands bool
	}{
		{"nothing new", func(*ghpkg.PullRequest) {}, true},
		{"CI re-running", func(pr *ghpkg.PullRequest) { pr.CIStatus, pr.CIChecksRunning, pr.FailingChecks = "pending", true, nil }, true},
		{"another check fails", func(pr *ghpkg.PullRequest) { pr.FailingChecks = []string{"lint"} }, false},
		{"conflict with the base", func(pr *ghpkg.PullRequest) { pr.MergeableState = "dirty" }, false},
		{"a reviewer asks for changes", func(pr *ghpkg.PullRequest) {
			pr.Protection = &ghpkg.ProtectionFacts{ChangesRequestedBy: []string{"castrojo"}}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := noWorkLaneTestServer(t)
			listPR(s, base)
			if noWork := noWorkRelease(t, s, 25724, map[string]any{"outcome": "no_work_needed", "reason": "flaky"}); noWork["withheld"] != true {
				t.Fatalf("no_work = %v", noWork)
			}
			if !ghpkg.NoChangeReportedAt("hivecommons/hive", 25724, "aaa") {
				t.Fatal("the stage pass does not see the report")
			}
			pr := base
			tc.change(&pr)
			listPR(s, pr)
			if _, held := s.laneNoWorkWithheld(s.clankerLaneClaims(), "hivecommons/hive", 25724, "aaa", "", ""); held != tc.stands {
				t.Fatalf("withheld = %v, want %v", held, tc.stands)
			}
			if got := ghpkg.NoChangeReportedAt("hivecommons/hive", 25724, "aaa"); got != tc.stands {
				t.Fatalf("published = %v, want %v", got, tc.stands)
			}
		})
	}
}

// A record written before the hive kept what it saw takes its first settled
// reading as the one to compare with.
func TestNoChangeRecordWithoutABaselineLearnsOne(t *testing.T) {
	s := noWorkLaneTestServer(t)
	pr := ghpkg.PullRequest{Number: 25724, Author: "clubanderson", HeadSHA: "aaa", CIStatus: "failure", FailingChecks: []string{"build-and-test"}}
	listPR(s, pr)
	s.clankerLaneClaims().recordNoWork("hivecommons/hive", 25724, clankerLaneNoWork{HeadSHA: "aaa", Outcome: clankerLaneOutcomeNoWorkNeeded})
	held := func() bool {
		_, ok := s.laneNoWorkWithheld(s.clankerLaneClaims(), "hivecommons/hive", 25724, "aaa", "", "")
		return ok
	}
	if !held() {
		t.Fatal("an old record lifted with nothing new")
	}
	pr.FailingChecks = []string{"lint"}
	listPR(s, pr)
	if held() {
		t.Fatal("a changed check did not lift the record")
	}
}

func TestReviewerVerdictNewerThanTheRecordAsksForChanges(t *testing.T) {
	at := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	bundle := func(verdict string, recorded time.Time) *evidence.Bundle {
		return &evidence.Bundle{Verdicts: []evidence.Verdict{{Perspective: "style", Verdict: verdict, RecordedAt: recorded}}}
	}
	if !bundleAsksForChangesSince(bundle("changes_requested", at.Add(time.Minute)), at) {
		t.Fatal("a newer changes_requested verdict was missed")
	}
	if bundleAsksForChangesSince(bundle("changes_requested", at.Add(-time.Minute)), at) || bundleAsksForChangesSince(bundle("approve", at.Add(time.Minute)), at) {
		t.Fatal("an older or approving verdict lifted the record")
	}
}

// hivecommons/hive#27632: the row promises the hive's re-run only where it will
// happen. The setting decides first; then the write-back gate is asked what the
// re-run itself asks it. A worker asked for the re-run, so it needs no opt-in
// label on somebody else's pull request, but it does need the level.
func TestNoChangeRerunIsPromisedOnlyWhereItHappens(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	s.deps.GHClient = ghpkg.NewClientForTest("http://127.0.0.1:0", "hivecommons", []string{"hive"}, slog.New(slog.DiscardHandler))
	it := StageTrackerItem{Kind: "pr", Repo: "hivecommons/hive", Number: 25725, Author: "sam-contributor"}
	gate := func(level int) {
		s.deps.GHClient.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{LevelFor: func(string) int { return level }}, ""))
	}
	const below, enough = 5, 6
	gate(enough)
	if !s.noChangeRerunAllowed(it) {
		t.Fatal("setting not set, level 6, no opt-in label: the re-run is not promised")
	}
	gate(below)
	if s.noChangeRerunAllowed(it) {
		t.Fatal("level 5: the row promises a re-run the gate refuses")
	}
	gate(enough)
	off := false
	s.deps.Config.AutoMerge.CIRerun.Enabled = &off
	if s.noChangeRerunAllowed(it) {
		t.Fatal("auto_merge.ci_rerun.enabled: false: the row still promises the re-run")
	}
}
