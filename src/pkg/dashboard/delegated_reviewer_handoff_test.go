package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// hivecommons/hive#28783: the delegated decider must see the adjudicator's
// hand-off that still stands for the head — the reviewer-handoff label plus
// a ruling the lane recorded for exactly this head — instead of answering
// the red head with "make CI green".

const handoffTestHead = "1111111111111111111111111111111111111111"
const handoffOldHead = "2222222222222222222222222222222222222222"

func handoffLabels() []string {
	return []string{"needs-human", "reviewer-handoff", "stage/085-needs-decision"}
}

// A ruling the lane recorded on this head, with the label on, is a standing
// hand-off carrying the verdict's named step; a ruling on an older head, a
// label a person took off, an unfinished ruling and no ruling at all are not.
func TestDelegatedReviewerHandoff(t *testing.T) {
	s := localClankerTestServer(t)
	step := "re-run the failed timing job, because the hive was refused"
	s.clankerLaneClaims().recordRuling(adjTestRepo, 130, clankerLaneRuling{
		HeadSHA: handoffTestHead, Outcome: "hand-off", Holder: "alice", NextStep: step,
	})

	if got, confirm, ok := s.delegatedReviewerHandoff(adjTestRepo, 130, handoffTestHead, handoffLabels()); !ok || got != step || confirm {
		t.Fatalf("standing hand-off = (%q, %v, %v), want (%q, false, true)", got, confirm, ok, step)
	}
	// The label spelling is what the forge writes; a person taking it off
	// voids the hand-off wherever the branch is.
	if _, _, ok := s.delegatedReviewerHandoff(adjTestRepo, 130, handoffTestHead, []string{"needs-human"}); ok {
		t.Error("a pull request without the hand-off label must not match")
	}
	if _, _, ok := s.delegatedReviewerHandoff(adjTestRepo, 130, handoffOldHead, handoffLabels()); ok {
		t.Error("a ruling recorded on an older head must not stand for this one")
	}

	// A repair or de-escalation that kept needs-human names the maintainer's
	// confirmation as its step: the one hand-off the delegate can carry out.
	// Only the setting-off code is confirmable — the one kept code whose
	// hold may still be the hive's own; a person's hold, an unreadable
	// applier and a record that predates the code are not.
	s.clankerLaneClaims().recordRuling(adjTestRepo, 131, clankerLaneRuling{
		HeadSHA: handoffTestHead, Outcome: "repair", Holder: "alice", NextStep: "confirm the adjudicator's REPAIR below",
		NeedsHumanKept: adjudicationKeptSettingOff,
	})
	if got, confirm, ok := s.delegatedReviewerHandoff(adjTestRepo, 131, handoffTestHead, handoffLabels()); !ok || got != "confirm the adjudicator's REPAIR below" || !confirm {
		t.Fatalf("confirmable hand-off = (%q, %v, %v), want the repair step, confirmable", got, confirm, ok)
	}
	for name, kept := range map[string]string{
		"a person's hold":          adjudicationKeptPersonApplied,
		"an unreadable hold":       adjudicationKeptApplierUnknown,
		"a record before the code": "",
	} {
		s.clankerLaneClaims().recordRuling(adjTestRepo, 134, clankerLaneRuling{
			HeadSHA: handoffTestHead, Outcome: "de-escalate", Holder: "alice", NextStep: "confirm the adjudicator's DE-ESCALATE below",
			NeedsHumanKept: kept,
		})
		if _, confirm, ok := s.delegatedReviewerHandoff(adjTestRepo, 134, handoffTestHead, handoffLabels()); !ok || confirm {
			t.Errorf("%s: confirmable = (%v, %v), want the hand-off to stand unconfirmed", name, confirm, ok)
		}
	}

	// An unfinished ruling (its labels still to write) and a missing one
	// read as no hand-off: the ordinary rules apply.
	s.clankerLaneClaims().recordRuling(adjTestRepo, 132, clankerLaneRuling{
		HeadSHA: handoffTestHead, Outcome: "hand-off", Holder: "alice", NextStep: step,
		Pending: &clankerLanePendingRuling{AddLabels: []string{"reviewer-handoff"}},
	})
	if _, _, ok := s.delegatedReviewerHandoff(adjTestRepo, 132, handoffTestHead, handoffLabels()); ok {
		t.Error("a pending ruling must not stand as a hand-off")
	}
	if _, _, ok := s.delegatedReviewerHandoff(adjTestRepo, 133, handoffTestHead, handoffLabels()); ok {
		t.Error("a pull request with no recorded ruling must not match")
	}
}

// The gather feeds the standing hand-off to the decider: the same input a
// red worker-facing head used to produce fix-then-merge from now carries
// the maintainer's step instead, and a head the ruling does not cover keeps
// the ordinary rules.
func TestGatherDelegatedRecordedParkReadsTheHandoff(t *testing.T) {
	s := localClankerTestServer(t)
	s.clankerLaneClaims().recordRuling(adjTestRepo, 130, clankerLaneRuling{
		HeadSHA: handoffTestHead, Outcome: "hand-off", Holder: "alice", NextStep: "re-run the failed timing job",
	})

	in := delegatedecision.Input{Repo: adjTestRepo, Number: 130, Kind: delegatedecision.KindPR, Labels: handoffLabels()}
	s.gatherDelegatedRecordedPark(adjTestRepo, 130, handoffTestHead, &in)
	if !in.ReviewerHandoff || in.ReviewerHandoffStep != "re-run the failed timing job" || in.ReviewerHandoffConfirm {
		t.Fatalf("input = handoff:%v step:%q confirm:%v, want the standing step, not confirmable", in.ReviewerHandoff, in.ReviewerHandoffStep, in.ReviewerHandoffConfirm)
	}

	older := delegatedecision.Input{Repo: adjTestRepo, Number: 130, Kind: delegatedecision.KindPR, Labels: handoffLabels()}
	s.gatherDelegatedRecordedPark(adjTestRepo, 130, handoffOldHead, &older)
	if older.ReviewerHandoff {
		t.Error("a head the ruling does not cover must leave the hand-off void")
	}

	issue := delegatedecision.Input{Repo: adjTestRepo, Number: 130, Kind: delegatedecision.KindIssue, Labels: handoffLabels()}
	s.gatherDelegatedRecordedPark(adjTestRepo, 130, handoffTestHead, &issue)
	if issue.ReviewerHandoff {
		t.Error("an issue must not carry a PR hand-off")
	}

	// A confirmable ruling sets the candidate; the live gather attributes
	// the kept hold before the decider acts, and the board's plan — which
	// reads nothing from the forge — clears it, so only that gather's test
	// and the attribution's own below cover the narrowing.
	s.clankerLaneClaims().recordRuling(adjTestRepo, 131, clankerLaneRuling{
		HeadSHA: handoffTestHead, Outcome: "repair", Holder: "alice", NextStep: "confirm the adjudicator's REPAIR below",
		NeedsHumanKept: adjudicationKeptSettingOff,
	})
	candidate := delegatedecision.Input{Repo: adjTestRepo, Number: 131, Kind: delegatedecision.KindPR, Labels: handoffLabels()}
	s.gatherDelegatedRecordedPark(adjTestRepo, 131, handoffTestHead, &candidate)
	if !candidate.ReviewerHandoffConfirm {
		t.Error("a setting-off repair ruling must set the confirm candidate")
	}
}

// The confirmation may lift only the needs-human the hive itself applied —
// the one hold a trusted merger's /hive approve lifts — and only while the
// hold is still on the pull request: a person's hold, an unreadable
// applier and a hold a person already took off by hand all leave the step
// with the person the verdict named.
func TestDelegatedHandoffHoldIsHivesOwn(t *testing.T) {
	for name, tc := range map[string]struct {
		applier adjApplier
		labels  []string
		want    bool
	}{
		"the hive's own hold":   {adjApplier{byHive: true, actor: "hive-bot"}, handoffLabels(), true},
		"a person's hold":       {adjApplier{actor: "maintainer"}, handoffLabels(), false},
		"an unreadable applier": {adjApplier{err: errors.New("timeline unavailable")}, handoffLabels(), false},
	} {
		calls := adjSetApplier(t, tc.applier)
		if got := delegatedHandoffHoldIsHivesOwn(context.Background(), nil, adjTestRepo, 130, tc.labels); got != tc.want {
			t.Errorf("%s: hives own = %v, want %v", name, got, tc.want)
		}
		if *calls != 1 {
			t.Errorf("%s: the applier read ran %d times, want once", name, *calls)
		}
	}
	// A hold a person already took off is not worth a forge read.
	calls := adjSetApplier(t, adjApplier{byHive: true, actor: "hive-bot"})
	if delegatedHandoffHoldIsHivesOwn(context.Background(), nil, adjTestRepo, 130, []string{"reviewer-handoff"}) {
		t.Error("a hold that is off must not read as the hive's own")
	}
	if *calls != 0 {
		t.Fatalf("the applier was read %d times for an absent hold, want none", *calls)
	}
}

// The verdict comment's first line after the hand-off prefix is the
// maintainer's step the ruling records; a verdict that lifted needs-human
// posts no step.
func TestAdjudicationVerdictNextStep(t *testing.T) {
	for _, tc := range []struct {
		name, comment, want string
	}{
		{"a hand-off", "**Next step for a maintainer:** re-run the failed timing job\n\nReviewer adjudication: HAND-OFF — evidence: x", "re-run the failed timing job"},
		{"a repair awaiting confirmation", "**Next step for a maintainer:** confirm the adjudicator's REPAIR below, then reply /hive approve to return this pull request to the automated lane.\n\nReviewer adjudication: REPAIR (awaiting a maintainer's confirmation) — evidence: x", "confirm the adjudicator's REPAIR below, then reply /hive approve to return this pull request to the automated lane."},
		{"a verdict that lifted needs-human", "Reviewer adjudication: DE-ESCALATE — evidence: x", ""},
		{"an empty comment", "", ""},
	} {
		if got := adjudicationVerdictNextStep(tc.comment); got != tc.want {
			t.Errorf("%s: next step = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A delivered hand-off verdict records its named step in the ruling, so the
// delegate can show the step the adjudicator wrote.
func TestAdjudicationRulingRecordsNextStep(t *testing.T) {
	s, _ := adjudicationTestServer(t, adjRowAt(130, handoffTestHead))
	adjSetForge(t, handoffTestHead)
	adjClaim(t, s, 130)
	rec := adjPost(t, s, "release", "alice", 130, map[string]any{
		"outcome": "hand-off", "reason": "the timing job only a maintainer can re-run", "next_step": "re-run the failed timing job",
	})
	if rec.Code != 200 {
		t.Fatalf("verdict = %d %s", rec.Code, rec.Body.String())
	}
	ruling, ok := s.clankerLaneClaims().ruling(adjTestRepo, 130)
	if !ok || ruling.NextStep != "re-run the failed timing job" {
		t.Fatalf("ruling = %+v ok=%v, want the named step recorded", ruling, ok)
	}
}

// The prefix the extraction reads is the one the lane posts with; a rename
// in the scheduler contract must not silently break the ruling's step.
func TestAdjudicationNextStepPrefixMatchesLane(t *testing.T) {
	if got := adjudicationVerdictNextStep(scheduler.ReviewerHandoffNextStepPrefix + " x"); got != "x" {
		t.Fatalf("extracted %q from the lane's own prefix", got)
	}
}

// The relayed read accepts the prefix only from the adjudicator's own
// verdict: the relay quotes it in every other lane's body (pkg/github, the
// same gate the adjudication marker has), so a non-reviewer agent cannot
// forge a hand-off the delegate would answer. The sanitizer is what pins
// the github mirror of the prefix against the scheduler constant this
// reader extracts: if either side drifted, the quoted body would read as a
// hand-off again and this test fails.
func TestDelegatedHandoffPrefixCannotBeForgedThroughTheRelay(t *testing.T) {
	genuine := scheduler.ReviewerHandoffNextStepPrefix + " re-run the timing job only a maintainer can"
	if step := adjudicationVerdictNextStep(genuine); step != "re-run the timing job only a maintainer can" {
		t.Fatalf("the lane's own prefix must still read as a hand-off, got %q", step)
	}
	quoted := ghpkg.SanitizeWorkerSuppliedText(genuine)
	if step := adjudicationVerdictNextStep(quoted); step != "" {
		t.Fatalf("a quoted body read as the adjudicator's hand-off: %q", step)
	}
	if !strings.Contains(quoted, "(quoted):") {
		t.Fatalf("the quoted body does not name its quote: %q", quoted)
	}
}

// A repair that kept needs-human records why it kept it on the completed
// ruling, so the delegate can refuse a confirmation whose hold the verdict
// does not leave the hive's own.
func TestAdjudicationRulingRecordsNeedsHumanKept(t *testing.T) {
	s, _ := adjudicationTestServer(t, adjRowAt(135, handoffTestHead))
	adjSetForge(t, handoffTestHead)
	adjClaim(t, s, 135)
	rec := adjPost(t, s, "release", "alice", 135, map[string]any{
		"outcome": "repair", "reason": "fixed the nil check; go test passes",
	})
	if rec.Code != 200 {
		t.Fatalf("verdict = %d %s", rec.Code, rec.Body.String())
	}
	ruling, ok := s.clankerLaneClaims().ruling(adjTestRepo, 135)
	if !ok || ruling.NeedsHumanKept != adjudicationKeptSettingOff {
		t.Fatalf("ruling = %+v ok=%v, want the kept code recorded (the switch is off by default)", ruling, ok)
	}
}

// The click confirms the hand-off only when the kept hold is the hive's
// own: the needs-human the hive applied is lifted with the /hive approve
// transition, while a person's hold is answered with the deferred
// recommendation and no write touches the pull request — exactly what a
// trusted merger's /hive approve would leave behind.
func TestDelegatedDecisionConfirmsOnlyTheHivesOwnHandoffHold(t *testing.T) {
	for name, tc := range map[string]struct {
		applier  string
		wantRule string
	}{
		"the hive's own hold": {"hive[bot]", delegatedecision.RuleReviewerHandoffConfirmed},
		"a person's hold":     {"maintainer", delegatedecision.RuleReviewerHandoff},
	} {
		mock := &repoItemDecisionMock{prLabels: []string{"needs-human", "reviewer-handoff"},
			timeline: []map[string]any{{"event": "labeled", "label": map[string]any{"name": "needs-human"},
				"actor":      map[string]any{"login": tc.applier, "type": "User"},
				"created_at": "2026-12-30T10:00:00Z"}}}
		srv := newDelegatedServer(t, mock)
		srv.clankerLaneClaims().recordRuling(srv.canonicalLaneRepo("testorg/testrepo"), 8, clankerLaneRuling{
			HeadSHA: delegatedOrderingHead, Outcome: "repair", Holder: "alice",
			NextStep: "confirm the adjudicator's REPAIR below", NeedsHumanKept: adjudicationKeptSettingOff,
		})

		w := postDelegated(t, srv, 8, "writer", `{"type":"pr"}`, map[string]string{"X-Hive-Role": config.RoleMerger})
		job := decodeDelegatedJob(t, w)
		if w.Code != http.StatusOK || job.Status != delegatedJobStatusDone || job.Decision == nil {
			t.Fatalf("%s: code=%d job=%+v", name, w.Code, job)
		}
		if job.Decision.Rule != tc.wantRule {
			t.Fatalf("%s: rule = %s, want %s", name, job.Decision.Rule, tc.wantRule)
		}
		added, removed := strings.Join(mock.added, ","), strings.Join(mock.removed, ",")
		if tc.wantRule == delegatedecision.RuleReviewerHandoffConfirmed {
			if !strings.Contains(added, delegatedecision.LabelReviewerPassed) ||
				!strings.Contains(removed, delegatedecision.LabelReviewerHandoff) ||
				!strings.Contains(removed, "needs-human") {
				t.Fatalf("%s: the confirmation's transition = added %v removed %v, want reviewer-passed on and reviewer-handoff with the hive's own needs-human off", name, mock.added, mock.removed)
			}
		} else if len(mock.added) != 0 || len(mock.removed) != 0 {
			t.Fatalf("%s: a person's hold must see no label writes: added %v removed %v", name, mock.added, mock.removed)
		}
	}
}

// A sentinel-alert head never earns the confirmation, even when the ruling
// is confirmable and the hold is the hive's own: the sentinel label is
// cleared only by a person, and the executor defers a confirmation's
// approval on such a head while its label actions would still run — voiding
// reviewer-handoff with no release and no retry. The hand-off defers to the
// maintainer instead, and no write touches the pull request.
func TestDelegatedDecisionNeverConfirmsOverASentinelAlert(t *testing.T) {
	mock := &repoItemDecisionMock{prLabels: []string{"needs-human", "reviewer-handoff", "sentinel-alert"},
		timeline: []map[string]any{{"event": "labeled", "label": map[string]any{"name": "needs-human"},
			"actor":      map[string]any{"login": "hive[bot]", "type": "User"},
			"created_at": "2026-12-30T10:00:00Z"}}}
	srv := newDelegatedServer(t, mock)
	srv.clankerLaneClaims().recordRuling(srv.canonicalLaneRepo("testorg/testrepo"), 8, clankerLaneRuling{
		HeadSHA: delegatedOrderingHead, Outcome: "repair", Holder: "alice",
		NextStep: "confirm the adjudicator's REPAIR below", NeedsHumanKept: adjudicationKeptSettingOff,
	})

	w := postDelegated(t, srv, 8, "writer", `{"type":"pr"}`, map[string]string{"X-Hive-Role": config.RoleMerger})
	job := decodeDelegatedJob(t, w)
	if w.Code != http.StatusOK || job.Status != delegatedJobStatusDone || job.Decision == nil {
		t.Fatalf("code=%d job=%+v", w.Code, job)
	}
	if job.Decision.Rule != delegatedecision.RuleReviewerHandoff || !job.Decision.KeepsPark {
		t.Fatalf("rule = %s keepsPark=%v, want the deferred recommendation", job.Decision.Rule, job.Decision.KeepsPark)
	}
	if len(mock.added) != 0 || len(mock.removed) != 0 {
		t.Fatalf("a sentinel-alert head must see no label writes: added %v removed %v", mock.added, mock.removed)
	}
}

// The confirmation writes its label transition only after re-reading the
// pull request it is about to release: a head that moved since the
// decision's gather fails the whole confirmation before any write, so the
// hand-off label survives for the next decision instead of being voided
// with no retry — on a head that has since gone red that would be
// fix-then-merge sending a worker, the exact behaviour #28783 ends. The
// guard holds for every caller role, not only the merger's.
func TestDelegatedHandoffConfirmationWritesNothingOnAMovedHead(t *testing.T) {
	for name, mergerRole := range map[string]bool{"the merger role": true, "a read-write role": false} {
		prev := repoItemDecisionChangeRequests
		t.Cleanup(func() { repoItemDecisionChangeRequests = prev })
		path := filepath.Join(t.TempDir(), "approvals.json")
		repoItemDecisionChangeRequests = func() review.HumanChangeRequestStore { return review.NewHumanChangeRequests(path) }
		// The mock serves PR #8 at feedface…; the decision was gathered on a
		// head the branch has since been pushed past.
		mock := &repoItemDecisionMock{prLabels: []string{"needs-human", "reviewer-handoff"}}
		s := newDelegatedServer(t, mock)
		in := delegatedecision.Input{Repo: "testorg/testrepo", Number: 8, Kind: delegatedecision.KindPR,
			HeadSHA: "0123456789abcdef0123456789abcdef01234567", Author: "hive[bot]", HiveAuthored: true,
			Labels: []string{"needs-human", "reviewer-handoff"}}
		d := delegatedecision.Decision{Verdict: delegatedecision.VerdictApprove, Rule: delegatedecision.RuleReviewerHandoffConfirmed, Text: "approve",
			Actions: []delegatedecision.Action{
				{Kind: delegatedecision.ActionCommentDecision},
				{Kind: delegatedecision.ActionLabelsAdd, Labels: []string{delegatedecision.LabelReviewerPassed}},
				{Kind: delegatedecision.ActionLabelsRemove, Labels: []string{delegatedecision.LabelReviewerHandoff}},
				{Kind: delegatedecision.ActionApproveReview},
			}}
		if _, err := s.executeDelegatedDecision(context.Background(), in, d, "writer", mergerRole); err == nil {
			t.Fatalf("%s: a head that moved since the gather must fail the confirmation", name)
		}
		if len(mock.added) != 0 || len(mock.removed) != 0 {
			t.Fatalf("%s: a moved head must see no label writes: added %v removed %v", name, mock.added, mock.removed)
		}
		if _, ok := repoItemDecisionChangeRequests().For("testorg/testrepo", 8, in.HeadSHA); ok {
			t.Fatalf("%s: the approval was recorded although the target had moved", name)
		}
		all := strings.Join(mock.comments, "\n")
		if strings.Contains(all, "/lgtm") || strings.Contains(all, "/approve") {
			t.Fatalf("%s: approval commands were posted on a moved head: %v", name, mock.comments)
		}
	}
}

// The confirmation applies its label transition before the approval lifts
// needs-human (the failure ordering of releaseHiveNeedsHumanOnPR): a label
// write that fails leaves the park standing and nothing approved, so the
// next decision retries the whole transition. Both guards run for every
// caller role — the confirmation is not the merger's alone.
func TestDelegatedHandoffConfirmationWritesLabelsBeforeTheApproval(t *testing.T) {
	for name, mergerRole := range map[string]bool{"the merger role": true, "a read-write role": false} {
		prev := repoItemDecisionChangeRequests
		t.Cleanup(func() { repoItemDecisionChangeRequests = prev })
		path := filepath.Join(t.TempDir(), "approvals.json")
		repoItemDecisionChangeRequests = func() review.HumanChangeRequestStore { return review.NewHumanChangeRequests(path) }
		// removeError refuses the reviewer-handoff removal, the second label
		// write of the transition, after reviewer-passed was added.
		mock := &repoItemDecisionMock{removeError: http.StatusForbidden, prLabels: []string{"needs-human", "reviewer-handoff"}}
		s := newDelegatedServer(t, mock)
		in := delegatedecision.Input{Repo: "testorg/testrepo", Number: 8, Kind: delegatedecision.KindPR,
			HeadSHA: delegatedOrderingHead, Author: "hive[bot]", HiveAuthored: true,
			Labels: []string{"needs-human", "reviewer-handoff"}}
		d := delegatedecision.Decision{Verdict: delegatedecision.VerdictApprove, Rule: delegatedecision.RuleReviewerHandoffConfirmed, Text: "approve",
			Actions: []delegatedecision.Action{
				{Kind: delegatedecision.ActionCommentDecision},
				{Kind: delegatedecision.ActionLabelsAdd, Labels: []string{delegatedecision.LabelReviewerPassed}},
				{Kind: delegatedecision.ActionLabelsRemove, Labels: []string{delegatedecision.LabelReviewerHandoff}},
				{Kind: delegatedecision.ActionApproveReview},
			}}
		if _, err := s.executeDelegatedDecision(context.Background(), in, d, "writer", mergerRole); err == nil {
			t.Fatalf("%s: a failed label write must fail the confirmation", name)
		}
		if len(mock.added) != 1 || mock.added[0] != delegatedecision.LabelReviewerPassed {
			t.Fatalf("%s: reviewer-passed was not applied first: %v", name, mock.added)
		}
		if _, ok := repoItemDecisionChangeRequests().For("testorg/testrepo", 8, delegatedOrderingHead); ok {
			t.Fatalf("%s: the approval was recorded although the label transition failed", name)
		}
		all := strings.Join(mock.comments, "\n")
		if strings.Contains(all, "/lgtm") || strings.Contains(all, "/approve") {
			t.Fatalf("%s: approval commands were posted over a failed label transition: %v", name, mock.comments)
		}
	}
}

// The in-pod adjudicator's hand-off never reaches the ledger: the reviewer
// lane's kick contract has it post the verdict through the relay and apply
// the reviewer-handoff label itself, so delegatedReviewerHandoff reads no
// ruling for it. The relayed review is the record the live gather reads
// instead — the hive's own adjudicator identity, the hand-off prefix opening
// it, at exactly this head — so a red head is answered with the
// maintainer's step rather than fix-then-merge, the exact behaviour #28783
// ends. A review on an older head, a person's review, or one that opens
// with anything else reads as no hand-off: the ordinary rules apply again.
func TestDelegatedDecisionAnswersTheInPodHandoff(t *testing.T) {
	step := "re-run the timing job only a maintainer can"
	relayReview := func(author, typ, commit, body string) string {
		b, err := json.Marshal([]map[string]any{{
			"user":         map[string]any{"login": author, "type": typ},
			"commit_id":    commit,
			"state":        "COMMENTED",
			"submitted_at": "2026-12-30T10:00:00Z",
			"body":         body,
		}})
		if err != nil {
			t.Fatalf("marshal review: %v", err)
		}
		return string(b)
	}
	handoff := "**Next step for a maintainer:** " + step +
		"\n\nReviewer adjudication: HAND-OFF — evidence: the timing job only a maintainer can re-run"
	for name, tc := range map[string]struct {
		prReviews string
		wantRule  string
	}{
		"the relayed hand-off at this head":       {relayReview("hive[bot]", "Bot", delegatedOrderingHead, handoff), delegatedecision.RuleReviewerHandoff},
		"a relayed hand-off on an older head":     {relayReview("hive[bot]", "Bot", handoffOldHead, handoff), "fix-then-merge"},
		"a person's review with the prefix":       {relayReview("maintainer", "User", delegatedOrderingHead, handoff), "fix-then-merge"},
		"a review that opens with something else": {relayReview("hive[bot]", "Bot", delegatedOrderingHead, "Reviewer adjudication: HAND-OFF — evidence: x"), "fix-then-merge"},
	} {
		// "blocked", not the mock's clean default: a clean mergeable_state
		// asserts a green head without reading its checks, so the red CI
		// these heads carry would never be read (delegatedHeadCI).
		mock := &repoItemDecisionMock{prLabels: []string{"needs-human", "reviewer-handoff"}, prMergeState: "blocked", prRedCI: true, prReviews: tc.prReviews}
		srv := newDelegatedServer(t, mock)
		w := postDelegated(t, srv, 8, "writer", `{"type":"pr"}`, map[string]string{"X-Hive-Role": config.RoleMerger})
		job := decodeDelegatedJob(t, w)
		if w.Code != http.StatusOK || job.Status != delegatedJobStatusDone || job.Decision == nil {
			t.Fatalf("%s: code=%d job=%+v", name, w.Code, job)
		}
		if job.Decision.Rule != tc.wantRule {
			t.Fatalf("%s: rule = %s, want %s", name, job.Decision.Rule, tc.wantRule)
		}
		if tc.wantRule != delegatedecision.RuleReviewerHandoff {
			continue
		}
		if !strings.Contains(strings.Join(mock.comments, "\n"), step) {
			t.Fatalf("%s: the recommendation does not name the adjudicator's step: %v", name, mock.comments)
		}
		if len(mock.added) != 0 || len(mock.removed) != 0 {
			t.Fatalf("%s: the park must stand: added %v removed %v", name, mock.added, mock.removed)
		}
	}
}

// The confirmation is carried out whatever role asked for the decision: a
// read-write click gets the same moved-head guard, the same
// label-before-approval ordering and the same /hive approve transition, with
// the /lgtm + /approve path as its approval — so the hand-off label is never
// voided unguarded and the posted comment never claims a confirmation that
// did not happen (hivecommons/hive#28783).
func TestDelegatedDecisionConfirmsTheHandoffWithoutTheMergerRole(t *testing.T) {
	mock := &repoItemDecisionMock{prLabels: []string{"needs-human", "reviewer-handoff"},
		timeline: []map[string]any{{"event": "labeled", "label": map[string]any{"name": "needs-human"},
			"actor":      map[string]any{"login": "hive[bot]", "type": "Bot"},
			"created_at": "2026-12-30T10:00:00Z"}}}
	srv := newDelegatedServer(t, mock)
	srv.clankerLaneClaims().recordRuling(srv.canonicalLaneRepo("testorg/testrepo"), 8, clankerLaneRuling{
		HeadSHA: delegatedOrderingHead, Outcome: "repair", Holder: "alice",
		NextStep: "confirm the adjudicator's REPAIR below", NeedsHumanKept: adjudicationKeptSettingOff,
	})

	w := postDelegated(t, srv, 8, "writer", `{"type":"pr"}`, map[string]string{"X-Hive-Role": config.RoleReadWrite})
	job := decodeDelegatedJob(t, w)
	if w.Code != http.StatusOK || job.Status != delegatedJobStatusDone || job.Decision == nil ||
		job.Decision.Rule != delegatedecision.RuleReviewerHandoffConfirmed {
		t.Fatalf("code=%d job=%+v", w.Code, job)
	}
	added, removed := strings.Join(mock.added, ","), strings.Join(mock.removed, ",")
	if !strings.Contains(added, delegatedecision.LabelReviewerPassed) ||
		!strings.Contains(removed, delegatedecision.LabelReviewerHandoff) ||
		!strings.Contains(removed, "needs-human") {
		t.Fatalf("the read-write confirmation = added %v removed %v, want reviewer-passed on and reviewer-handoff with the hive's own needs-human off", mock.added, mock.removed)
	}
	all := strings.Join(mock.comments, "\n")
	if !strings.Contains(all, "/lgtm") || !strings.Contains(all, "/approve") {
		t.Fatalf("the read-write confirmation's approval commands were not posted: %v", mock.comments)
	}
}
