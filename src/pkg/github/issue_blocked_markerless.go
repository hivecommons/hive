package github

// The marker-less `blocked` repairs (hivecommons/hive#13364, #15023), moved
// out of issue_blocked.go so that file stays under its
// .go-file-size-ratchet.txt baseline.
//
// A `blocked` label the hive applied with no blocked-on marker, no
// recheck-after deadline and no ops-tracking marker names nothing the sweep
// could watch, so nothing but a person could ever lift it. These repairs
// read the label's actor from the timeline and settle such a block once:
// a review-backlog defect is lifted outright, and a contributor relay's
// marker-less verdict (applied with a hub-minted task token, so its actor is
// the App bot) becomes a needs-human ask instead of an invisible label.

import (
	"context"
	"log/slog"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/writeback"
)

// liftBlockedMarkerless lifts `blocked` from a review-backlog item with no
// blocked-on marker, no recheck-after deadline and no ops-tracking marker
// when the label's most recent application was by this hive
// (hivecommons/hive#13364): the review backlog always writes the marker with
// the label, so such a block is a defect and would otherwise never lift.
// Reports whether the label came off.
//
// The actor alone cannot attribute the block: a contributor relay's
// `blocked` verdict is applied with a hub-minted task token, so its labeled
// event names the same App bot, and it carries no marker by design — lifting
// it is a human's (`/hive approve`, hivecommons/hive#7924 and #12376). Lifting
// those put the issue back in the ready band, the next agent hit the same
// blocker and the relay re-applied the label, daily. So any other issue, or
// one GitHub still reports an open "blocked by" dependency on (#9839), is left
// alone before the timeline is read. A human-applied label, an unreadable
// timeline, or a client with no hive identity configured leaves the issue
// alone too, the last with one WARN so the stuck block is at least visible.
func liftBlockedMarkerless(ctx context.Context, client *Client, t blockedIssueTarget, res *BlockedIssueResult, logger *slog.Logger) bool {
	if !t.reviewBacklog || t.openBlockedBy > 0 {
		return false
	}
	actor, found, err := client.blockedLabelActor(ctx, t.repo, t.number)
	if err != nil {
		res.Errors++
		logger.Warn("blocked sweep: timeline lookup failed; marker-less block left alone", "repo", t.repo, "issue", t.number, "error", err)
		return false
	}
	if !found {
		return false
	}
	if !client.isOwnBotLogin(actor) && !client.IsHiveAuthorLogin(actor) {
		if len(client.hiveBotLogins()) == 0 {
			logger.Warn("blocked sweep: marker-less blocked label with no hive identity to compare against; left alone", "repo", t.repo, "issue", t.number, "actor", actor)
		}
		return false
	}
	if err := client.unblockIssue(ctx, t.repo, t.number); err != nil {
		res.Errors++
		logger.Warn("blocked sweep: unblock failed", "repo", t.repo, "issue", t.number, "error", err)
		return false
	}
	client.postUnblockedNote(ctx, t.repo, t.number, blockedMarkerlessNote, logger)
	res.Unblocked++
	logger.Info("blocked sweep: hive-applied marker-less block lifted", "repo", t.repo, "issue", t.number, "actor", actor)
	return true
}

// blockedMarkerlessNote is the note posted when the sweep lifts a
// hive-applied block that named no PR. Like every unblocked note it says
// "re-triaging", never "actionable again": an issue project.issue_filter
// refuses stays out of the agent queue.
const blockedMarkerlessNote = blockedUnblockedMarker + "\nUnblocked: the `blocked` label was applied by the hive without a blocked-on marker, so nothing could lift it; re-triaging."

// askHumanBlockedMarkerless turns a `blocked` the hive applied with nothing
// naming what the issue waits on into a needs-human ask. A contributor
// relay's blocked verdict is applied with a hub-minted task token (so the
// label's actor is the App bot) and carries no marker when the verdict named
// no issue or PR (#15023 records one when it does). Lifting such a block put
// the issue back in the queue and the next relay re-blocked it, daily
// (projectbluefin/utah#771: 19 label events in 11 days); leaving it made the
// issue invisible, "labelled blocked — the label records no reason" in no
// inbox (projectbluefin/testsuite#908, projectbluefin/utah#1002, blocked 30s
// after a footer-only relay comment). needs-human keeps every agent off it
// and puts it in the maintainer inbox with the question. Only a hive-applied
// label with no open native "blocked by" link is converted; a person's
// marker-less block is theirs. Reports whether the issue was converted.
//
// The write-back gate is asked as blocked_repair with the fact established
// here, that the label is the hive's (Item.HiveAppliedBlock). The hive has
// already written to such an issue, so the gate does not hold the repair back
// for the issue predating the hive's write access or lacking the opt-in
// label; while it was asked as gate_comment both did, every sweep, and the
// issue stayed in the invisible state above for days. A pause, the repo mode
// and the kind's minimum level still refuse it.
//
// A worker may have named the blocker in a verdict the gate refused to record
// as gate_comment. Then that blocker is recorded under the same allowance, and
// nobody is asked.
func askHumanBlockedMarkerless(ctx context.Context, client *Client, t blockedIssueTarget, res *BlockedIssueResult, logger *slog.Logger) bool {
	if t.reviewBacklog || t.openBlockedBy > 0 {
		forgetBlockedRepairHeld(client, t)
		return false
	}
	actor, found, err := client.blockedLabelActor(ctx, t.repo, t.number)
	if err != nil {
		res.Errors++
		logger.Warn("blocked sweep: timeline lookup failed; marker-less block left alone", "repo", t.repo, "issue", t.number, "error", err)
		return false
	}
	if !found || (!client.isOwnBotLogin(actor) && !client.IsHiveAuthorLogin(actor)) {
		forgetBlockedRepairHeld(client, t)
		return false
	}
	item, err := client.WritebackItemForNumber(ctx, t.repo, t.number)
	if err != nil {
		res.Errors++
		logger.Warn("blocked sweep: item lookup failed; marker-less block left alone", "repo", t.repo, "issue", t.number, "error", err)
		return false
	}
	item.HiveAppliedBlock = true
	gateRepo := client.blockedRepairRepo(t.repo)
	preview := blockedMarkerlessAskNote
	blocker, named := refusedVerdictBlocker(gateRepo, t.number)
	if named {
		preview = "blocked on " + blocker.String()
	}
	if d := client.WritebackAllowed(gateRepo, item, writeback.KindBlockedRepair, preview); !d.Allowed {
		// The burst hold lets a couple of asks per repo through per sweep,
		// and a failed write's retry is a duplicate for same_item_ttl; both
		// clear on a later sweep. Say so rather than fall through silently,
		// but once per issue and reason: the sweep asks again every few
		// minutes, and a hold that lasts (a pause, the repo mode, the level)
		// would repeat the line each time. Repeats go to the debug log.
		level := slog.LevelDebug
		if client.WritebackGate().NoteHeld(gateRepo, t.number, writeback.KindBlockedRepair, d.Reason) {
			level = slog.LevelInfo
		}
		logger.Log(ctx, level, "blocked sweep: needs-human ask held by writeback gate", "repo", t.repo, "issue", t.number, "reason", d.Reason, "detail", d.Detail)
		return false
	}
	forgetBlockedRepairHeld(client, t)
	if named && recordRefusedVerdictBlocker(ctx, client, t, blocker, logger) {
		return true
	}
	// A worker that reported a block without naming one has not asked a
	// person anything: under the one rule (hivecommons/hive#27691) the block
	// is lifted and the issue is offered again.
	parkCtx, _, asks := client.ParkForPerson(ctx, t.repo, t.number, ParkIntent{
		Producer: "blocked-markerless",
		Facts:    askpolicy.Facts{Kind: askpolicy.KindIssue, WorkerFailed: true},
	})
	if asks && !issueHasLabel(t.labels, issueNeedsHumanLabel) {
		if err := client.AddLabels(parkCtx, t.repo, t.number, []string{issueNeedsHumanLabel}); err != nil { // writeback:gated
			res.Errors++
			logger.Warn("blocked sweep: needs-human not added; marker-less block left alone", "repo", t.repo, "issue", t.number, "error", err)
			return false
		}
	}
	if err := client.unblockIssue(ctx, t.repo, t.number); err != nil {
		res.Errors++
		logger.Warn("blocked sweep: unblock failed", "repo", t.repo, "issue", t.number, "error", err)
		return false
	}
	if !asks {
		logger.Info("blocked sweep: marker-less hive-applied block lifted; the issue is on offer again", "repo", t.repo, "issue", t.number, "actor", actor)
		return true
	}
	client.postUnblockedNote(ctx, t.repo, t.number, blockedMarkerlessAskNote, logger)
	res.AskedHuman++
	logger.Info("blocked sweep: marker-less hive-applied block turned into a needs-human ask", "repo", t.repo, "issue", t.number, "actor", actor)
	return true
}

// blockedMarkerlessAskNote is the note posted when a marker-less block
// becomes a needs-human ask. It says what was missing and the two ways out.
const blockedMarkerlessAskNote = blockedUnblockedMarker + "\n" +
	"Needs a maintainer: a contributor's agent reported this issue blocked but named no issue or pull request it waits on, so the `blocked` label could never be lifted and the issue showed in no inbox. " +
	"Hive replaced `blocked` with `needs-human`. Either name the dependency (a GitHub \"blocked by\" link, or re-add `blocked` with a `<!-- hive:blocked-on pr=owner/repo#N -->` comment; Hive lifts it when that closes) or remove `needs-human` to put the issue back in the queue."
