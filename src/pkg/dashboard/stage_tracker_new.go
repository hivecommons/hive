package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// StageTrackerNewSlug is the pre-stage slug a brand-new open item wears in
// the Open column before any stage pass has placed it: it has no stage/*
// label and no store record, nothing holds or blocks it, and the only
// thing between it and 010/050 is the next pass of whoever moves it
// (hivecommons/hive#15094). Stage stays 0 so the column keys are unchanged.
const StageTrackerNewSlug = "000-new"

// Next movers of a 000-new item.
const (
	// StageTrackerMoverMaintainer: a human must accept triage first (the
	// reporter-trust gate holds an un-admitted reporter's issue).
	StageTrackerMoverMaintainer = "maintainer"
	// StageTrackerMoverHive: the hive's own stage-label pass places it on
	// its next governor cycle.
	StageTrackerMoverHive = "hive"
	// StageTrackerMoverAuthor: the PR's author must push a new head (the
	// hive's review returned the current one for changes).
	StageTrackerMoverAuthor = "author"
)

// Gate states on a 000-new item.
const (
	StageTrackerGateDone  = "done"
	StageTrackerGateNext  = "next"
	StageTrackerGateLater = "later"
	// StageTrackerGateHumanMerge names the gate a breaking-titled or
	// needs-owner-merge PR ends on: the owner's merge click.
	StageTrackerGateHumanMerge = "human-merge"
)

// StageTrackerGate is one gate ahead of a 000-new item.
type StageTrackerGate struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Text  string `json:"text"`
}

// StageTrackerNew narrates a 000-new item: who moves it next, when that
// pass is due, and the gates between it and a claim.
type StageTrackerNew struct {
	// Since is when the item was opened (the row's since-time).
	Since *time.Time `json:"since,omitempty"`
	// NextMover is maintainer, hive or author; NextMoverText the plain words.
	NextMover     string `json:"next_mover"`
	NextMoverText string `json:"next_mover_text"`
	// NextPassAt / NextPassInSeconds: the governor's next cycle, when the
	// hive is the mover and the governor has published one.
	NextPassAt        *time.Time         `json:"next_pass_at,omitempty"`
	NextPassInSeconds int64              `json:"next_pass_in_s,omitempty"`
	Gates             []StageTrackerGate `json:"gates"`
	// Text is the row caption: "New · waiting for <mover> (next pass in Nm)".
	Text string `json:"text"`
	// AutoMergeOff marks a pull request on a repo whose auto-merge is off
	// (the repo's setting, or the repo's level in force below ACMM L6):
	// no hive pass will stage or merge it, so the narration names a
	// person's merge instead of a stage-label pass that never comes.
	AutoMergeOff bool `json:"auto_merge_off,omitempty"`
}

// stageTrackerIsNew reports whether a finished row is a 000-new item: no
// stage, no record, nothing holding or blocking it, not a draft, and in a
// bucket that means "not placed yet" rather than "placed outside the
// actionable set" (filtered, hive_advisory, claimed, …). An issue the hive
// marked likely done is never new: no stage is derived for it on purpose
// (stageTrackerLikelyDoneIssue, hivecommons/hive#26579).
func stageTrackerIsNew(it StageTrackerItem, hasRec bool) bool {
	if it.Stage != 0 || hasRec || it.Hold != nil || len(it.BlockedOn) > 0 || it.BlockedOnPR != nil || it.LinkedPR > 0 || len(it.LinkedPRs) > 0 {
		return false
	}
	if stageTrackerLikelyDoneIssue(it) {
		return false
	}
	for _, m := range it.Modifiers {
		if m != modNeedsTriage {
			return false
		}
	}
	switch it.Bucket {
	case "", stageengineReporterTriageBucket:
		return true
	case "other":
		return it.BucketReason == forgeUnclassifiedReason || it.BucketReason == webhookUnclassifiedReason
	}
	return false
}

// stageengineReporterTriageBucket mirrors github's workBucketReporterTriage.
const stageengineReporterTriageBucket = "reporter_triage"

// stageTrackerLikelyDoneCaption is the caption of an issue row the hive
// marked likely done and left without a stage on purpose: a merged pull
// request is on record for it and what is left is a person's confirmation
// (hivecommons/hive#26579). The ending is the wording of the same
// issue's withheld pill (stageTrackerWithheldPill).
const stageTrackerLikelyDoneCaption = "Likely done · a merged PR awaits confirmation — close it, or say what is left"

// stageTrackerLikelyDoneVerifyingCaption is the same row while the hive can
// still verify it: the verify-once kick has not made the issue's one
// verification yet, so the row asks nobody and says what the hive is doing
// (hivecommons/hive#27810).
const stageTrackerLikelyDoneVerifyingCaption = "Likely done · the hive is verifying it against the merged pull request"

// stageTrackerVerifyLimit is how long after the covering merge the hive may
// still say it is verifying a likely-done issue. An issue no agent takes (it
// is blocked, filtered out, or no agent serves the repository) is asked about
// after it, never shown as being verified for good.
const stageTrackerVerifyLimit = 24 * time.Hour

// stageTrackerVerifyPending reports whether the one verification a
// likely-done issue gets is still to come: no agent claim on it postdates
// the covering merge (the verify-once gate's own test,
// cmd/hive/verifyonce.go) and the merge is younger than
// stageTrackerVerifyLimit. Past the limit unchecked says how long ago the
// merge was, for the row that then asks. Both are zero when no claims ledger
// runs or the merged-PR context is missing: no verification is coming then,
// so the row keeps its ask instead of waiting on one.
func (s *Server) stageTrackerVerifyPending(repo string, number int, mergedAt, now time.Time) (pending bool, unchecked string) {
	if s == nil || mergedAt.IsZero() {
		return false, ""
	}
	ledger := s.claimsLedger()
	if ledger == nil {
		return false, ""
	}
	if attempt, ok := ledger.LastAttempt(repo, number); ok && attempt.ClaimedAt.After(mergedAt) {
		return false, ""
	}
	if since := now.Sub(mergedAt); since >= stageTrackerVerifyLimit {
		return false, formatSinceWords(since)
	}
	return true, ""
}

// stageTrackerUncheckedSince says what happened to a likely-done issue whose
// verification never came.
func stageTrackerUncheckedSince(since string) string {
	return "No agent has checked this since the pull request merged " + since + " ago"
}

// stageTrackerLikelyDoneIssue reports whether it is an issue row carrying
// the effective hive/likely-done (ownershipLikelyDone: the label without
// hive/verified-open). The stage engine derives no stage for such an issue
// on purpose (stageengine issueStage, "merged PR awaiting confirmation"),
// so no stage-label pass will ever place it. An issue the reporter-trust
// gate still holds (the reporter_triage bucket, or the needs-triage
// modifier) is left to the triage narration, as the ownership decision
// asks for the triage first. A pull request is never likely done.
func stageTrackerLikelyDoneIssue(it StageTrackerItem) bool {
	if it.Kind != "issue" || it.Bucket == stageengineReporterTriageBucket || slices.Contains(it.Modifiers, modNeedsTriage) {
		return false
	}
	return ownershipLikelyDone(labelSet(it.Labels))
}

// applyStageTrackerLikelyDone captions the one row stageTrackerIsNew stops
// calling new because the hive marked its issue likely done: the row that
// would read 000-new without the label. A held, blocked, covered, staged
// or sidelined row keeps its own caption. The actor is the maintainer:
// closing the issue, or saying what is left, is a person's move, so the
// row also carries the marker (it.likelyDone) the decision dispatch reads
// to give it that lead (decisionForLikelyDoneIssue). While the hive can
// still verify the issue (it.verifyPending) the caption says so instead,
// the actor is the hive, and no marker is set: a merged pull request to
// verify is not an ask (hivecommons/hive#27810).
func applyStageTrackerLikelyDone(it *StageTrackerItem, hasRec bool) {
	if it == nil || !stageTrackerLikelyDoneIssue(*it) {
		return
	}
	unlabelled := *it
	unlabelled.Labels = nil
	if !stageTrackerIsNew(unlabelled, hasRec) {
		return
	}
	if it.verifyPending {
		it.Caption, it.Actor = stageTrackerLikelyDoneVerifyingCaption, StageTrackerMoverHive
		return
	}
	it.Caption, it.Actor = stageTrackerLikelyDoneCaption, StageTrackerMoverMaintainer
	if it.verifyUnchecked != "" {
		it.Caption = "Likely done · " + stageTrackerUncheckedSince(it.verifyUnchecked) + ": close it, or say what is left"
	}
	it.likelyDone = true
}

// applyStageTrackerIssueNew stamps an issue row's pre-stage narration: the
// 000-new state, or the likely-done caption for an issue the hive marked
// likely done (hivecommons/hive#26579). The issue path calls only this,
// so stage_tracker_build.go, which the Go file-size ratchet lists, does not
// grow.
func applyStageTrackerIssueNew(it *StageTrackerItem, hasRec bool, filter *config.IssueFilterConfig, governor FrontendGovernor, sweep automerge.SweepState, now time.Time) {
	applyStageTrackerNew(it, stageTrackerNewState(*it, hasRec, filter, governor, sweep, now))
	applyStageTrackerLikelyDone(it, hasRec)
}

// decisionForLikelyDoneIssue is the popover of the row
// applyStageTrackerLikelyDone captioned (hivecommons/hive#26579): the hive
// marked the issue likely done and left it without a stage on purpose, so
// the maintainer's move — close it, or say what is left — leads, one click,
// exactly as a churn-withheld issue's does (decisionForIssueChurn). It
// lives here, beside the caption it answers, rather than in
// stage_tracker_decision.go, which the Go file-size ratchet would otherwise
// see cross its 800-line limit.
func decisionForLikelyDoneIssue(it StageTrackerItem, held bool) *StageTrackerDecision {
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByHiveAgent, BlockerReason: "label:" + github.LikelyDoneLabel}
	d.Question = "The hive marked this issue likely done: a merged pull request awaits confirmation. Is it finished? Close it, or say what is left."
	if it.verifyUnchecked != "" {
		d.Question = stageTrackerUncheckedSince(it.verifyUnchecked) + ". Is it finished? Close it, or say what is left."
	}
	d.Blocker = "The stage engine leaves the issue without a stage on purpose while a person confirms it, and no agent picks it up while it waits here."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	closeOpt := decisionOption(decisionActionCloseIssue, "Close as completed", true, "")
	closeOpt.Lead = true
	closeOpt.Consequence = "Closes this issue as completed, attributed to you"
	// Every ask offers Let hive decide (hivecommons/hive#27810).
	d.Options = []StageTrackerDecisionOption{closeOpt,
		decisionDelegateOption(held, "The hive decides under its policy, or says why it leaves it to you"),
		decisionOption(decisionActionDirection, "Say what is left…", true, ""), decisionHoldOption(held)}
	return d
}

// stageTrackerNewState builds the 000-new narration for it, or nil when
// the row is not new. filter is the project's issue filter (nil-safe);
// governor carries the next cycle when published.
func stageTrackerNewState(it StageTrackerItem, hasRec bool, filter *config.IssueFilterConfig, governor FrontendGovernor, sweep automerge.SweepState, now time.Time) *StageTrackerNew {
	if !stageTrackerIsNew(it, hasRec) {
		return nil
	}
	n := &StageTrackerNew{Since: it.CreatedAt}
	if n.Since == nil {
		n.Since = it.UpdatedAt
	}
	triageLabels := []string{config.DefaultUntrustedRequireLabels[0]}
	if filter != nil {
		if l := filter.ReporterTrustRequiredLabelsForNotice(); len(l) > 0 {
			triageLabels = l
		}
	}
	// The labels are the newer fact: once a maintainer's triage label is on
	// (the row menu's Accept triage, or applied by hand) the reporter-trust
	// gate admits the issue on its next poll, so the row waits on the hive
	// even while the bucket still says reporter_triage.
	triageAccepted := it.Kind == "issue" && stageTrackerHasAnyLabel(it.Labels, triageLabels)
	triagePending := it.Kind == "issue" && !triageAccepted && (it.Bucket == stageengineReporterTriageBucket || slices.Contains(it.Modifiers, modNeedsTriage))
	// Which pass moves this row depends on the kind. A pull request is placed
	// by the automerge lanes' stage pass, whose own next full pass the sweep
	// clock publishes (automerge.SweepState.NextFloorAt); an issue is
	// triaged and claimed on the governor's kick. Naming the governor's kick
	// for a PR counted down to a pass that does not stage PRs — the caption
	// said "next pass in 5m" for days on a repo no stage pass reached
	// (hivecommons/hive#25848), so a PR prefers the stage pass's clock and
	// falls back to the governor's only before that clock has started.
	nextAt, nextOK := parseGovernorNextKick(governor.NextKickAt)
	if it.Kind == "pr" && !sweep.NextFloorAt.IsZero() {
		nextAt, nextOK = sweep.NextFloorAt.UTC(), true
	}
	if nextOK {
		n.NextPassAt = &nextAt
		if left := nextAt.Sub(now); left > 0 {
			n.NextPassInSeconds = int64(left / time.Second)
		}
	}
	var pass string
	switch {
	case n.NextPassAt != nil && n.NextPassInSeconds > 0:
		pass = "next pass in " + formatETA(time.Duration(n.NextPassInSeconds)*time.Second)
	case n.NextPassAt != nil:
		pass = "next pass due now"
	}
	switch {
	case triagePending:
		n.NextMover = StageTrackerMoverMaintainer
		labels := triageLabels
		n.NextMoverText = "a maintainer's triage (add `" + strings.Join(labels, "` or `") + "`)"
		n.Gates = []StageTrackerGate{
			{Name: "triage", State: StageTrackerGateNext, Text: "a maintainer accepts triage (" + strings.Join(labels, " / ") + ")"},
			{Name: "actionable", State: StageTrackerGateLater, Text: "the stage-label pass marks it 010 actionable"},
			{Name: "claimed", State: StageTrackerGateLater, Text: "the scanner claims it (020)"},
		}
	case it.Kind == "pr":
		n.NextMover = StageTrackerMoverHive
		n.NextMoverText = "the stage-label pass (→ 050 review pending)"
		n.Gates = []StageTrackerGate{
			{Name: "review", State: StageTrackerGateNext, Text: "the stage-label pass places it at 050 review pending"},
			{Name: "merge-gate", State: StageTrackerGateLater, Text: "reviews and checks admit it to the merge queue"},
		}
		// A ⚠️-titled or needs-owner-merge PR ends at 090, not in the
		// merge queue: the owner merges it (hivecommons/hive#15442). The
		// row knows the default rule only; the lanes apply the configured one.
		if ok, _ := (stageengineprstage.HumanMergeRule{}).RequiresHumanMerge(it.Title, it.Labels); ok {
			n.Gates[1] = StageTrackerGate{Name: "merge-gate", State: StageTrackerGateLater, Text: "reviews and checks park it at 090 Ready for human merge"}
			text := stageengineprstage.CauseHumanMergeRequired
			if stageengineprstage.HumanMergeLabelOnly(it.Title, it.Labels) {
				// needs-owner-merge alone: the human-merge-path rule's
				// label, or a person's, so no breaking-change claim.
				text = stageengineprstage.CauseHumanMergeLabel
			}
			n.Gates = append(n.Gates, StageTrackerGate{Name: StageTrackerGateHumanMerge, State: StageTrackerGateLater, Text: text})
		}
	default:
		n.NextMover = StageTrackerMoverHive
		n.NextMoverText = "the stage-label pass (→ 010 actionable), then the scanner"
		triageGate := "reporter admitted; no triage label needed"
		if triageAccepted {
			triageGate = "triage accepted (" + strings.Join(stageTrackerLabelsOn(it.Labels, triageLabels), " / ") + ")"
		}
		n.Gates = []StageTrackerGate{
			{Name: "triage", State: StageTrackerGateDone, Text: triageGate},
			{Name: "actionable", State: StageTrackerGateNext, Text: "the stage-label pass marks it 010 actionable"},
			{Name: "claimed", State: StageTrackerGateLater, Text: "the scanner claims it (020)"},
		}
	}
	n.Text = "New · waiting for " + n.NextMoverText
	if triagePending {
		n.Text = stageTrackerTriageNeededCaption
	} else if pass != "" && n.NextMover == StageTrackerMoverHive {
		n.Text += " (" + pass + ")"
	} else if pass != "" {
		n.Text += fmt.Sprintf("; the hive's %s", pass)
	}
	return n
}

// stageTrackerHasAnyLabel reports whether labels carries any of want
// (case-insensitive, trimmed).
func stageTrackerHasAnyLabel(labels, want []string) bool {
	return len(stageTrackerLabelsOn(labels, want)) > 0
}

// stageTrackerLabelsOn returns the members of want that labels carries, in
// want's order.
func stageTrackerLabelsOn(labels, want []string) []string {
	var on []string
	for _, w := range want {
		for _, l := range labels {
			if strings.EqualFold(strings.TrimSpace(l), strings.TrimSpace(w)) {
				on = append(on, strings.TrimSpace(w))
				break
			}
		}
	}
	return on
}

// parseGovernorNextKick reads FrontendGovernor.NextKickAt (RFC3339).
func parseGovernorNextKick(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// applyStageTrackerNew stamps the 000-new state on a finished row: slug,
// caption, actor and since-time all read from it.
func applyStageTrackerNew(it *StageTrackerItem, n *StageTrackerNew) {
	if n == nil {
		return
	}
	it.New = n
	it.StageSlug = StageTrackerNewSlug
	it.Caption = n.Text
	it.Actor = n.NextMover
	if n.NextMover == StageTrackerMoverAuthor && strings.TrimSpace(it.Author) != "" {
		it.Actor = it.Author
	}
	if n.Since != nil && it.StageSince == nil {
		it.StageSince = n.Since
	}
	// A reporter-trust hold is "Triage needed" whether or not the awaiting
	// label has landed yet: the gate decided it, the stage-label pass only
	// writes it down later. The same modifier the `needs-triage` label
	// yields drives the Open chevron word, the pill and Accept triage.
	if n.TriagePending() && !slices.Contains(it.Modifiers, modNeedsTriage) {
		it.Modifiers = append(it.Modifiers, modNeedsTriage)
		slices.SortFunc(it.Modifiers, func(a, b string) int {
			return slices.Index(stageTrackerModifierOrder, a) - slices.Index(stageTrackerModifierOrder, b)
		})
	}
}

// TriagePending reports whether the 000-new row waits on a maintainer's
// triage: the triage gate is the next one.
func (n *StageTrackerNew) TriagePending() bool {
	if n == nil || n.NextMover != StageTrackerMoverMaintainer {
		return false
	}
	for _, g := range n.Gates {
		if g.Name == "triage" && g.State == StageTrackerGateNext {
			return true
		}
	}
	return false
}

// issueFilterConfig is the project's issue filter, or nil without deps.
func (s *Server) issueFilterConfig() *config.IssueFilterConfig {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return nil
	}
	return &s.deps.Config.Project.IssueFilter
}

// stageTrackerAutoMergeOffGateText is the merge gate of a 000-new pull
// request on a repo whose auto-merge is off. Below the L6 level in force
// for the repository every repo reads off (config.RepoAutoMergeEnabled),
// and the sentence says so.
const stageTrackerAutoMergeOffGateText = "auto-merge is off for this repo (its auto-merge setting, or the repo's level in force is below ACMM L6) — a person merges it"

// stageTrackerAutoMergeOffNew rewrites the 000-new narration of a pull
// request on a repo whose auto-merge is off. Every merge lane skips such a
// repo before it records anything, so no stage-label pass ever places the
// PR: the "waiting for the stage-label pass (next pass due now)" caption
// and its countdown were never true there (projectbluefin/server#626 read
// it for four days). The narration drops the countdown, names the person's
// merge as the last gate and carries the governor's merge verdict.
//
// next_mover is the maintainer only when the verdict is a hand merge
// (outstanding: GitHub would take the merge and only the repo switch, or a
// hive-side gate on top of it, holds it); the row then carries a decision
// whose lead is Merge PR… (decisionForAutoMergeOffNew). Any
// other PR is still in CI / review, and the hive stays the next mover as
// before, without the false promise of a stage pass, except a person's or a
// contributor agent's PR whose head the hive's review returned for changes
// (authorKind; the verdict's ReviewChangesRequested): its author is next.
func stageTrackerAutoMergeOffNew(n *StageTrackerNew, verdict *github.MergeVerdict, authorKind string) *StageTrackerNew {
	if n == nil {
		return nil
	}
	out := *n
	out.AutoMergeOff = true
	out.NextPassAt, out.NextPassInSeconds = nil, 0
	reason := ""
	if verdict != nil {
		reason = strings.TrimSpace(verdict.Reason)
	}
	mergeGate := StageTrackerGate{Name: StageTrackerGateHumanMerge, State: StageTrackerGateLater, Text: stageTrackerAutoMergeOffGateText}
	for _, g := range n.Gates {
		// A breaking-titled or needs-owner-merge PR keeps that rule beside
		// the switch (hivecommons/hive#15442).
		if g.Name == StageTrackerGateHumanMerge && g.Text != "" {
			mergeGate.Text = g.Text + "; " + stageTrackerAutoMergeOffGateText
		}
	}
	if verdict != nil && verdict.HandMerge && verdict.State == github.MergeVerdictOutstanding {
		out.NextMover = StageTrackerMoverMaintainer
		out.NextMoverText = "a person's merge (" + stageTrackerAutoMergeOffGateText + ")"
		mergeGate.State = StageTrackerGateNext
		verdictText := "GitHub would accept the merge"
		if reason != "" {
			verdictText += "; hive's merge verdict: " + reason
		}
		out.Gates = []StageTrackerGate{{Name: "merge-verdict", State: StageTrackerGateDone, Text: verdictText}, mergeGate}
		out.Text = "New · auto-merge off — a person merges it"
		return &out
	}
	if verdict != nil && verdict.ReviewChangesRequested && (authorKind == authorKindHuman || authorKind == authorKindClanker) {
		// The hive's review returned the head of a person's or a contributor
		// agent's PR for changes: its author moves it next, not the hive.
		out.NextMover = StageTrackerMoverAuthor
		out.NextMoverText = "the PR's author: the hive's review asked for changes on this head"
		reviewText := "the hive's review asked for changes on this head"
		if reason != "" {
			reviewText += "; hive's merge verdict: " + reason
		}
		out.Gates = []StageTrackerGate{{Name: "review", State: StageTrackerGateNext, Text: reviewText}, mergeGate}
		out.Text = "New · not staged (auto-merge off) · the hive's review asked for changes; waiting for the author to push"
		return &out
	}
	out.NextMover = StageTrackerMoverHive
	out.NextMoverText = "CI and review; no hive pass stages or merges it here"
	reviewText := "CI and review run on the head"
	if reason != "" {
		reviewText += "; hive's merge verdict: " + reason
	}
	out.Gates = []StageTrackerGate{{Name: "review", State: StageTrackerGateNext, Text: reviewText}, mergeGate}
	out.Text = "New · not staged (auto-merge off) — waiting for CI and review; a person merges it"
	return &out
}
