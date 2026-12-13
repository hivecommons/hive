package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

const reviewChangesHead = "c0ffee0123456789abcdef0123456789abcdef01"

func reviewChangesPR(number int, author string, labels ...string) github.PullRequest {
	return github.PullRequest{
		Repo: cardTestRepo, Number: number, Author: author, HeadSHA: reviewChangesHead, Labels: labels,
		CreatedAt: ownershipNow11565.Add(-96 * time.Hour), UpdatedAt: ownershipNow11565.Add(-time.Hour),
	}
}

// reviewChangesEnv is an ownership env whose review artifact holds a
// changes_requested verdict on the PR's current head, plus the given
// withheld fixes in the review dispatch state.
func reviewChangesEnv(pr github.PullRequest, withheld ...review.WithheldFix) ownershipEnv {
	env := ownershipEnv11565(5)
	env.reviewVerdicts = []review.Aggregate{{
		Repo: pr.Repo, Number: pr.Number, HeadSHA: reviewChangesHead, Verdict: review.VerdictChangesRequested,
		Perspectives: map[review.Perspective]review.Verdict{"correctness": review.VerdictChangesRequested},
		RecordedAt:   ownershipNow11565.Add(-2 * time.Hour),
	}}
	env.reviewSwarm.dispatch.Withheld = withheld
	env.mergeLaneTakesAuthor = func(string, string) bool { return false }
	return env
}

func otherBotWithheld(pr github.PullRequest, head string) review.WithheldFix {
	return review.WithheldFix{
		Repo: pr.Repo, Number: pr.Number, HeadSHA: head, Author: pr.Author,
		Setting: review.WithheldFixBotSetting, SettingEnabled: true,
		Excluded: review.FixDispatchExcludedOtherBotAuthor, Withheld: ownershipNow11565.Add(-2 * time.Hour),
	}
}

// In a repo whose auto-merge is off, a PR the hive's review returned for
// changes on its current head was marked a hand merge ("awaiting review
// approval; ... a person merges it"), so the inbox asked a person to merge
// what the review asked to change. The merge verdict now flags that head
// (ReviewChangesRequested) instead of marking it a hand merge.
func TestReviewChangesRequestedIsNotHandMerge(t *testing.T) {
	notApproved := &github.MergeVerdict{
		State:                  github.MergeVerdictOutstanding,
		Reason:                 "the hive's review did not approve this head (changes requested)",
		ReviewChangesRequested: true,
	}
	// What the classifier wrote before: the same PR, marked a hand merge.
	oldHandMerge := &github.MergeVerdict{
		State:     github.MergeVerdictOutstanding,
		Reason:    "awaiting review approval; " + stageTrackerAutoMergeOffGateText,
		HandMerge: true,
	}
	cases := []struct {
		name     string
		pr       github.PullRequest
		wantBand string
		wantCode string
	}{
		// A person's PR the review returned: it waits on its author.
		{"person PR, changes requested, 071", reviewChangesPR(21, "alice", "stage/071-needs-author", "role/untrusted", "author/human"), cardBandAuthorUpdate, "stage:071:author"},
		// A bot's PR with no withheld-fix record: the card follows the stage.
		{"bot PR without a withheld fix, 050", reviewChangesPR(22, "deps-bot[bot]", "stage/050-review-pending", "stage/stalled"), cardBandWorking, "stage:050:review"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := reviewChangesEnv(tc.pr)
			cfg := config.DashboardIssueBandsConfig{}

			if got := decidePROwnershipGated(tc.pr, oldHandMerge, false, cfg, env); got.ReasonCode != OwnershipReasonHandMerge {
				t.Fatalf("old hand-merge verdict: ownership %+v, want %s (the test must tell the two verdicts apart)", got, OwnershipReasonHandMerge)
			}
			got := decidePROwnershipGated(tc.pr, notApproved, false, cfg, env)
			checkOwnership11565(t, got, notYours11565)

			band := decidePRCard(cardPRRow{repoFull: tc.pr.Repo, pr: tc.pr, verdict: notApproved, ownership: &got}, cardTestInputs(nil))
			if band.Key == cardBandHandMerge || band.Key == cardBandNotWork {
				t.Fatalf("card band = %q (%s), want neither merge-by-hand nor not-work", band.Key, band.ReasonCode)
			}
			if band.Key != tc.wantBand || band.ReasonCode != tc.wantCode {
				t.Errorf("card band %q code %q, want %q %q (reason %q)", band.Key, band.ReasonCode, tc.wantBand, tc.wantCode, band.Reason)
			}

			// The PR band reads the flagged verdict as in review, not as a
			// hand merge kept out of review.
			if _, _, inReview := prBandFlags(tc.pr, notApproved, labelSet(tc.pr.Labels), github.AutoMergeQueuedLabel, nil); !inReview {
				t.Errorf("prBandFlags inReview = false for the flagged verdict")
			}
		})
	}
}

// Another bot's PR whose current head the review returned for changes, and
// whose fix the dispatcher withheld because that bot owns the branch, is the
// repo maintainers' to close or wait out: your turn, on the card's Other row,
// never "Agents are working it". Every other shape keeps its decision.
func TestBotPRReviewChangesIsYourTurn(t *testing.T) {
	const olderHead = "0123456789abcdef0123456789abcdef01234567"
	bot := reviewChangesPR(10, "deps-bot[bot]", "stage/050-review-pending", "stage/stalled")
	adopted := reviewChangesPR(11, "deps-bot[bot]", "stage/074-adopted-by-hive")
	botNeedsAuthor := reviewChangesPR(14, "deps-bot[bot]", "stage/071-needs-author")
	botNeedsAuthor.CIStatus, botNeedsAuthor.FailingChecks = "failure", []string{"ci/test"}
	person := reviewChangesPR(12, "alice", "stage/071-needs-author", "author/human")
	hive := reviewChangesPR(13, "hive-app[bot]", "stage/050-review-pending")
	hive.HiveAgent = "scanner"
	notHive := func(pr github.PullRequest) review.WithheldFix {
		return review.WithheldFix{Repo: pr.Repo, Number: pr.Number, HeadSHA: reviewChangesHead, Author: pr.Author, Setting: review.WithheldFixSetting,
			Excluded: review.FixDispatchExcludedNotHiveAuthored, Withheld: ownershipNow11565.Add(-2 * time.Hour)}
	}
	legacy := otherBotWithheld(bot, reviewChangesHead)
	legacy.Excluded = ""
	legacyAdopted := otherBotWithheld(adopted, reviewChangesHead)
	legacyAdopted.Excluded = ""

	yours := want11565{OwnershipVerbReview, OwnershipReasonBotPRReviewChanges}
	cases := []struct {
		name     string
		pr       github.PullRequest
		withheld []review.WithheldFix
		edit     func(*ownershipEnv)
		want     want11565
		wantBand string
		wantCode string
	}{
		{"bot, other-bot fix withheld on the current head", bot, []review.WithheldFix{otherBotWithheld(bot, reviewChangesHead)}, nil,
			yours, cardBandTurnOther, "ownership:" + OwnershipReasonBotPRReviewChanges},
		{"bot, the same record written before the exclusion code", bot, []review.WithheldFix{legacy}, nil,
			yours, cardBandTurnOther, "ownership:" + OwnershipReasonBotPRReviewChanges},
		// At 070/071 the card's bot-rebase rule would otherwise speak for it.
		{"bot at 071, other-bot fix withheld on the current head", botNeedsAuthor, []review.WithheldFix{otherBotWithheld(botNeedsAuthor, reviewChangesHead)}, nil,
			yours, cardBandTurnOther, "ownership:" + OwnershipReasonBotPRReviewChanges},
		{"bot, other-bot fix withheld on an older head only", bot, []review.WithheldFix{otherBotWithheld(bot, olderHead)}, nil,
			notYours11565, cardBandWorking, "stage:050:review"},
		{"bot, no withheld fix (an operator's bot_authors lets the fixer push)", bot, nil, nil,
			notYours11565, cardBandWorking, "stage:050:review"},
		{"bot adopted in place, no withheld fix", adopted, nil, nil,
			notYours11565, cardBandWorking, "stage:074:adopted"},
		{"bot adopted, a pre-code record citing bot_authors", adopted, []review.WithheldFix{legacyAdopted}, nil,
			notYours11565, cardBandWorking, "stage:074:adopted"},
		// A coded record stays for its head; a later in-place adoption or a
		// pending fix means the hive's fixer does push after all.
		{"bot adopted in place after a coded record", adopted, []review.WithheldFix{otherBotWithheld(adopted, reviewChangesHead)}, nil,
			notYours11565, cardBandWorking, "stage:074:adopted"},
		{"bot, coded record and a pending fix for the head", bot, []review.WithheldFix{otherBotWithheld(bot, reviewChangesHead)}, func(env *ownershipEnv) {
			env.reviewSwarm.dispatch.Fixes = []review.PendingFix{{Repo: bot.Repo, Number: bot.Number, HeadSHA: reviewChangesHead, Agent: "fixer", Dispatched: ownershipNow11565.Add(-time.Hour)}}
		}, notYours11565, cardBandWorking, "stage:050:review"},
		// An answer is never carried out on another bot's branch and a
		// release does not apply to changes_requested: it stays the
		// maintainers' call.
		{"bot, a person answered the head after the verdict", bot, []review.WithheldFix{otherBotWithheld(bot, reviewChangesHead)}, func(env *ownershipEnv) {
			env.reviewSwarm.answer = func(string, int, string) (review.HumanChangeRequest, bool) {
				return review.HumanChangeRequest{HeadSHA: reviewChangesHead, Actor: "alice", RecordedAt: ownershipNow11565.Add(-time.Hour)}, true
			}
		}, yours, cardBandTurnOther, "ownership:" + OwnershipReasonBotPRReviewChanges},
		{"bot, a recorded hold release after the verdict", bot, []review.WithheldFix{otherBotWithheld(bot, reviewChangesHead)}, func(env *ownershipEnv) {
			env.reviewSwarm.releases = map[string]github.ReviewHoldRelease{
				"octo/demo#10": {Via: "review", State: "APPROVED", By: "alice", Person: true, At: ownershipNow11565.Add(-time.Hour), HoldHeadSHA: reviewChangesHead},
			}
		}, yours, cardBandTurnOther, "ownership:" + OwnershipReasonBotPRReviewChanges},
		{"person PR, fix withheld as not hive-authored", person, []review.WithheldFix{notHive(person)}, nil,
			notYours11565, cardBandAuthorUpdate, "stage:071:author"},
		{"hive PR, even with an other-bot record", hive, []review.WithheldFix{otherBotWithheld(hive, reviewChangesHead)}, nil,
			notYours11565, cardBandWorking, "stage:050:review"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := reviewChangesEnv(tc.pr, tc.withheld...)
			if tc.edit != nil {
				tc.edit(&env)
			}
			got := decidePROwnershipGated(tc.pr, nil, false, config.DashboardIssueBandsConfig{}, env)
			checkOwnership11565(t, got, tc.want)
			if tc.want == yours {
				if got.Reason != botPRReviewChangesReason {
					t.Errorf("reason = %q, want %q", got.Reason, botPRReviewChangesReason)
				}
				if strings.ContainsAny(got.Reason, "\u2014\u2013@") {
					t.Errorf("reason has a dash or an at sign: %q", got.Reason)
				}
			}
			band := decidePRCard(cardPRRow{repoFull: tc.pr.Repo, pr: tc.pr, ownership: &got}, cardTestInputs(nil))
			if band.Key != tc.wantBand || band.ReasonCode != tc.wantCode {
				t.Errorf("card band %q code %q, want %q %q (reason %q)", band.Key, band.ReasonCode, tc.wantBand, tc.wantCode, band.Reason)
			}
			if tc.want == yours && band.Group != cardGroupYourTurn {
				t.Errorf("card group = %q, want %q", band.Group, cardGroupYourTurn)
			}
		})
	}

	// Precedence: a sentinel flag and a person's hold still win.
	flagged := reviewChangesPR(10, "deps-bot[bot]", "stage/050-review-pending", config.DefaultSentinelLabel)
	checkOwnership11565(t, decidePROwnershipGated(flagged, nil, false, config.DashboardIssueBandsConfig{}, reviewChangesEnv(flagged, otherBotWithheld(flagged, reviewChangesHead))),
		want11565{OwnershipVerbInspect, OwnershipReasonSentinelFlagged})
	held := reviewChangesPR(10, "deps-bot[bot]", "hold")
	held.HoldSources = []string{github.HoldSourcePerson}
	if got := decidePROwnershipGated(held, nil, true, config.DashboardIssueBandsConfig{}, reviewChangesEnv(held, otherBotWithheld(held, reviewChangesHead))); got.ReasonCode == OwnershipReasonBotPRReviewChanges {
		t.Fatalf("person-held bot PR = %+v, want its hold-source decision", got)
	}
}

// The same bot's PR whose required check failed on its current head (a
// registry flake before any build step) asks for a re-run, not a close,
// and while a required check on the head is queued or running (a person's
// re-run included) it is CI's turn, not yours. Only a failed or timed-out
// required check counts: a green head, a red check the base does not
// require and a cancelled run keep the close row.
func TestBotPRReviewRerunOnFailedRequiredCheck(t *testing.T) {
	const required, optional = "PR image build", "lint"
	const runLink = "https://github.com/octo/demo/actions/runs/4242/job/99"
	// Every check started ten minutes ago unless a case ages it; stale is
	// just past the stage tracker's stuck threshold.
	fresh, stale := ownershipNow11565.Add(-10*time.Minute), ownershipNow11565.Add(-trackerCheckStuckAfter()-time.Minute)
	check := func(name, state, conclusion, url string) github.PRActivityCheck {
		return github.PRActivityCheck{Name: name, State: state, Conclusion: conclusion, URL: url, ID: 99, Head: reviewChangesHead, Since: &fresh}
	}
	since := func(c github.PRActivityCheck, at *time.Time) github.PRActivityCheck {
		c.Since = at
		return c
	}
	withChecks := func(checks ...github.PRActivityCheck) github.PullRequest {
		pr := reviewChangesPR(10, "deps-bot[bot]", "stage/050-review-pending", "stage/stalled")
		pr.URL = "https://github.com/octo/demo/pull/10"
		pr.CIActivity = &github.PRCIActivity{Head: reviewChangesHead, Source: "github-check-runs", RequiredKnown: true, Required: []string{required}, Checks: checks}
		return pr
	}
	// The base's policy could not be read: the required set is the
	// operator's auto_merge.required_checks list.
	fromConfig := withChecks(check(required, "completed", "failure", runLink))
	fromConfig.CIActivity.RequiredKnown, fromConfig.CIActivity.RequiredSource = false, "config"
	// Two required checks: one stuck past the threshold, one failed.
	twoRequired := withChecks(since(check(required, "in_progress", "", runLink), &stale), check("e2e", "completed", "failure", runLink))
	twoRequired.CIActivity.Required = []string{"e2e", required}
	// A required commit status that errored (read as failure); its target
	// is not an Actions run, so there is no command.
	status := check(required, "completed", "failure", "https://ci.example.com/job/1")
	status.Kind = "commit_status"
	// The policy pins the required check to one App; a failure of the same
	// name from another App is not the required check.
	actionsApp, otherApp := int64(15368), int64(999)
	pinnedGreen, pinnedRed := check(required, "completed", "success", runLink), check(required, "completed", "failure", runLink)
	pinnedGreen.AppID, pinnedRed.AppID = &actionsApp, &otherApp
	pinned := withChecks(pinnedGreen, pinnedRed)
	pinned.CIActivity.RequiredChecks = []github.PRRequiredCheck{{Name: required, AppID: &actionsApp, AppKnown: true}}
	green := check(optional, "completed", "success", "")
	rerun := want11565{OwnershipVerbReview, OwnershipReasonBotPRReviewRerun}
	closeIt := want11565{OwnershipVerbReview, OwnershipReasonBotPRReviewChanges}
	otherHead := withChecks(check(required, "completed", "failure", runLink))
	otherHead.CIActivity.Head = "0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		name       string
		pr         github.PullRequest
		want       want11565
		wantReason string
	}{
		{"required check failed", withChecks(check(required, "completed", "failure", runLink), green), rerun,
			"Hive's review on this bot's PR waits on the required check `PR image build`, which failed. If the failure isn't caused by the change, re-run it (`gh run rerun 4242 --failed -R octo/demo`); otherwise close it or wait for the bot's next version."},
		{"required check timed out", withChecks(check(required, "completed", "timed_out", runLink)), rerun,
			"Hive's review on this bot's PR waits on the required check `PR image build`, which failed. If the failure isn't caused by the change, re-run it (`gh run rerun 4242 --failed -R octo/demo`); otherwise close it or wait for the bot's next version."},
		// A link outside the PR's repository names no run the command may use.
		{"required check failed, link elsewhere", withChecks(check(required, "completed", "failure", "https://ci.example.com/actions/runs/7")), rerun,
			"Hive's review on this bot's PR waits on the required check `PR image build`, which failed. If the failure isn't caused by the change, re-run it; otherwise close it or wait for the bot's next version."},
		{"required check re-run queued", withChecks(check(required, "queued", "", runLink), green), notYours11565, ""},
		{"required check running", withChecks(check(required, "in_progress", "", runLink)), notYours11565, ""},
		// A check that never leaves pending (no runner takes the job, a
		// context that never reports) or waits on a deployment approval
		// does not hide the PR for good.
		{"required check running past the stuck threshold", withChecks(since(check(required, "in_progress", "", runLink), &stale)), closeIt, botPRReviewChangesReason},
		{"required check queued with no start time", withChecks(since(check(required, "queued", "", runLink), nil)), closeIt, botPRReviewChangesReason},
		{"required check waiting on a deployment approval", withChecks(check(required, "waiting", "", runLink)), closeIt, botPRReviewChangesReason},
		{"one required check stuck, another failed", twoRequired, rerun,
			"Hive's review on this bot's PR waits on the required check `e2e`, which failed. If the failure isn't caused by the change, re-run it (`gh run rerun 4242 --failed -R octo/demo`); otherwise close it or wait for the bot's next version."},
		{"required set from the operator's config", fromConfig, rerun,
			"Hive's review on this bot's PR waits on the required check `PR image build`, which failed. If the failure isn't caused by the change, re-run it (`gh run rerun 4242 --failed -R octo/demo`); otherwise close it or wait for the bot's next version."},
		{"required commit status failed", withChecks(status), rerun,
			"Hive's review on this bot's PR waits on the required check `PR image build`, which failed. If the failure isn't caused by the change, re-run it; otherwise close it or wait for the bot's next version."},
		{"failure from an App the policy does not pin", pinned, closeIt, botPRReviewChangesReason},
		{"required check green", withChecks(check(required, "completed", "success", runLink), green), closeIt, botPRReviewChangesReason},
		{"only a check the base does not require failed", withChecks(check(required, "completed", "success", runLink), check(optional, "completed", "failure", "")), closeIt, botPRReviewChangesReason},
		{"required check cancelled", withChecks(check(required, "completed", "cancelled", runLink)), closeIt, botPRReviewChangesReason},
		{"failed check evidence for another head", otherHead, closeIt, botPRReviewChangesReason},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := reviewChangesEnv(tc.pr, otherBotWithheld(tc.pr, reviewChangesHead))
			got := decidePROwnershipGated(tc.pr, nil, false, config.DashboardIssueBandsConfig{}, env)
			checkOwnership11565(t, got, tc.want)
			if tc.want == notYours11565 {
				if got.WaitingElsewhere {
					t.Errorf("got %+v, want not your turn and not waiting on a person", got)
				}
				band := decidePRCard(cardPRRow{repoFull: tc.pr.Repo, pr: tc.pr, ownership: &got}, cardTestInputs(nil))
				if band.Key != cardBandWorking || band.ReasonCode != "stage:050:review" {
					t.Errorf("card band %q code %q, want %q stage:050:review", band.Key, band.ReasonCode, cardBandWorking)
				}
				return
			}
			if got.Reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", got.Reason, tc.wantReason)
			}
			if strings.ContainsAny(got.Reason, "\u2014\u2013@") {
				t.Errorf("reason has a dash or an at sign: %q", got.Reason)
			}
			band := decidePRCard(cardPRRow{repoFull: tc.pr.Repo, pr: tc.pr, ownership: &got}, cardTestInputs(nil))
			if band.Key != cardBandTurnOther || band.ReasonCode != "ownership:"+tc.want.code || band.Group != cardGroupYourTurn {
				t.Errorf("card band %q code %q group %q, want %q %q in Your turn", band.Key, band.ReasonCode, band.Group, cardBandTurnOther, "ownership:"+tc.want.code)
			}
		})
	}
}

// A PR with no stage whose head the review returned for changes waits on its
// author when a person or a contributor agent opened it: the card says Author
// to update the PR, and on a repo whose auto-merge is off the new-PR
// narration names the author as the next mover. A hive PR and a bot PR keep
// their earlier placement.
func TestNoStageReviewChangesWaitsOnAuthor(t *testing.T) {
	flagged := &github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: "CI failing: build", ReviewChangesRequested: true}
	person := reviewChangesPR(31, "alice")
	clanker := reviewChangesPR(32, "alice")
	clanker.HiveAttributed = true
	hive := reviewChangesPR(33, "hive-app[bot]")
	hive.HiveAgent = "scanner"
	bot := reviewChangesPR(34, "deps-bot[bot]")
	cases := []struct {
		name     string
		pr       github.PullRequest
		verdict  *github.MergeVerdict
		wantBand string
		wantCode string
	}{
		{"person", person, flagged, cardBandAuthorUpdate, "flags:no_stage:review_changes"},
		{"contributor agent", clanker, flagged, cardBandAuthorUpdate, "flags:no_stage:review_changes"},
		{"person, no flag", person, &github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: "awaiting review approval"}, cardBandWorking, "flags:no_stage:open"},
		{"hive", hive, flagged, cardBandWorking, "flags:no_stage:open"},
		{"bot", bot, flagged, cardBandWorking, "flags:no_stage:open"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			band := decidePRCard(cardPRRow{repoFull: tc.pr.Repo, pr: tc.pr, verdict: tc.verdict}, cardTestInputs(nil))
			if band.Key != tc.wantBand || band.ReasonCode != tc.wantCode {
				t.Errorf("card band %q code %q, want %q %q (reason %q)", band.Key, band.ReasonCode, tc.wantBand, tc.wantCode, band.Reason)
			}
		})
	}

	fresh := func() *StageTrackerNew {
		return &StageTrackerNew{NextMover: StageTrackerMoverHive, NextMoverText: "the stage-label pass", Text: "New"}
	}
	got := stageTrackerAutoMergeOffNew(fresh(), flagged, authorKindHuman)
	if got.NextMover != StageTrackerMoverAuthor || !strings.Contains(got.Text, "asked for changes") || !strings.Contains(got.NextMoverText, "author") {
		t.Fatalf("person: mover %q text %q next %q, want the author as next mover", got.NextMover, got.Text, got.NextMoverText)
	}
	if strings.ContainsAny(got.Text+got.NextMoverText, "\u2014\u2013@") {
		t.Errorf("narration has a dash or an at sign: %q / %q", got.Text, got.NextMoverText)
	}
	it := StageTrackerItem{Author: "alice"}
	applyStageTrackerNew(&it, got)
	if it.Actor != "alice" {
		t.Errorf("actor = %q, want the author's login", it.Actor)
	}
	if got := stageTrackerAutoMergeOffNew(fresh(), flagged, authorKindClanker); got.NextMover != StageTrackerMoverAuthor {
		t.Errorf("contributor agent: mover %q, want author", got.NextMover)
	}
	for _, kind := range []string{authorKindHive, ""} {
		if got := stageTrackerAutoMergeOffNew(fresh(), flagged, kind); got.NextMover != StageTrackerMoverHive {
			t.Errorf("author kind %q: mover %q, want hive", kind, got.NextMover)
		}
	}
}

// A trusted bot's PR whose review verdict the merge sweeps read as advisory
// (auto_merge.trusted_bot_skip_review) is not parked on the owner for a
// changes_requested verdict (hivecommons/hive#23644).
func TestBotPRReviewChangesAdvisoryVerdictParksNothing(t *testing.T) {
	bot := reviewChangesPR(10, "deps-bot[bot]", "stage/050-review-pending")
	env := reviewChangesEnv(bot, otherBotWithheld(bot, reviewChangesHead))
	cfg := config.DashboardIssueBandsConfig{}

	checkOwnership11565(t, decidePROwnershipGated(bot, nil, false, cfg, env),
		want11565{OwnershipVerbReview, OwnershipReasonBotPRReviewChanges})

	env.trustedBotReviewAdvisory = func(repo, author string) bool { return author == "deps-bot[bot]" }
	if got := decidePROwnershipGated(bot, nil, false, cfg, env); got.ReasonCode == OwnershipReasonBotPRReviewChanges {
		t.Fatalf("advisory trusted-bot verdict = %+v, want no bot_pr_review_changes row", got)
	}

	env.trustedBotReviewAdvisory = func(string, string) bool { return false }
	checkOwnership11565(t, decidePROwnershipGated(bot, nil, false, cfg, env),
		want11565{OwnershipVerbReview, OwnershipReasonBotPRReviewChanges})
}
