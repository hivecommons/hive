package stagelabels

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// DefaultStateDir matches the review swarm's durable data dir (the PVC on a
// hosted spoke) so stage timing survives a pod restart.
const DefaultStateDir = "/data"

// StateFile is the persisted stage-timing file name.
const StateFile = "stage-labels.json"

// StatePath is where the shared Store persists. A var so tests and the
// operator can redirect it.
var StatePath = filepath.Join(DefaultStateDir, StateFile)

// Record is what the hive remembers about one item's stage: when it entered
// the stage and when it last saw activity (for stalled detection, kept
// locally so no GitHub timeline GET is needed), its recent transitions and
// any unresolved regression (narrated in a comment, no longer a label).
type Record struct {
	Stage     Stage     `json:"stage"`
	EnteredAt time.Time `json:"entered_at"`
	// RegressedFrom is the stage the item fell back from; None when the item
	// has not regressed or has since recovered.
	RegressedFrom Stage     `json:"regressed_from,omitempty"`
	RegressedAt   time.Time `json:"regressed_at,omitempty"`
	// RegressionCommented records that the one-line regression comment for
	// the current regression was posted, so it is never posted twice.
	RegressionCommented bool `json:"regression_commented,omitempty"`
	// RegressionCommentHead is the head SHA the last regression comment was
	// posted for. Unlike RegressionCommented it survives a recover→regress
	// flap, so a gate flapping on one head posts at most one regression
	// comment for it (hivecommons/hive#12557). Empty for items without a head.
	RegressionCommentHead string `json:"regression_comment_head,omitempty"`
	// StallCommented records that the stall note for the current stage
	// visit was posted (stages with StallNote only).
	StallCommented bool `json:"stall_commented,omitempty"`
	// Reason is the lane/CI/verdict reason behind the current stage.
	Reason string `json:"reason,omitempty"`
	// ReasonChangedAt is when Reason last changed meaning: stage entry, or
	// a pass that observed a different reason class (ReasonClass) at the
	// same stage. The dashboard ages the row's hive note from it rather
	// than from LastSeen, so a pass that re-reads the same reason does not
	// read as a fresh note (hivecommons/hive#15729). Zero on records
	// written before it existed; NoteChangedAt falls back to EnteredAt.
	ReasonChangedAt time.Time `json:"reason_changed_at,omitempty"`
	// StallReason, StallHead, StallCycles, StallAction and StallAt are the
	// stall-budget ledger (pkg/stallfallback): the reason class whose cycle
	// budget was spent, the head it counted on, the cycle count at the time,
	// the fallback that ran and when. The scalar fields describe the LATEST
	// fallback; a new reason or head replaces them. StallAction
	// "needs-human" is terminal: no stage pass falls back on that reason and
	// head again.
	StallReason string    `json:"stall_reason,omitempty"`
	StallHead   string    `json:"stall_head,omitempty"`
	StallCycles int       `json:"stall_cycles,omitempty"`
	StallAction string    `json:"stall_action,omitempty"`
	StallAt     time.Time `json:"stall_at,omitempty"`
	// StallOutcome is the worker report's outcome a simple-workflow
	// StallAction "needs-human" park asked about, as the dashboard's
	// clankerLaneOutcome* value the park recorded with itself. The settled
	// lift reads it to tell a finding a new green head answers (no work
	// needed, unmoved, not writable, blocked on red checks alone) from one
	// only a person can (superseded, blocked). Empty on every other fallback and on records written before
	// the field existed.
	StallOutcome string `json:"stall_outcome,omitempty"`
	// StallActionsByReason maps every reason class that has already spent
	// its fallback on StallHead to the action it ran, so alternating reasons
	// on one commit cannot re-run a finished handoff. It lives for the
	// current StallHead only: a head change drops every entry, because a new
	// revision restarts every stall budget. The scalar fields above still
	// describe the latest entry and let upgraded stores read a legacy record
	// written before this map existed.
	StallActionsByReason map[string]string `json:"stall_actions_by_reason,omitempty"`
	// UnblockedAt is when the blocked sweep last lifted the item's block
	// (hivecommons/hive#15779). A blocked issue has no stage, so the lift
	// leaves a stage-less record carrying only this time until the next
	// stage-label pass stages the issue; the dashboard ages the row from
	// StageSinceAt so "since" restarts at the lift, not at issue creation.
	UnblockedAt time.Time `json:"unblocked_at,omitempty"`
	// BlockerClosedAt is when a block here was last answered: a blocker closed
	// (hivecommons/hive#26805), a recheck-after date passed or the hive took a
	// step (NoteBlockerClosed). It outlives the stage like UnblockedAt.
	BlockerClosedAt time.Time `json:"blocker_closed_at,omitempty"`
	// Author is the item's author login, lower-cased, as the lane saw it
	// (hivecommons/hive#12502). It lets the dashboard answer "which of this
	// contributor's PRs are returned to them" from the store alone, with no
	// GitHub call. Empty for records written before the field existed.
	Author string `json:"author,omitempty"`
	// NudgeHead, NudgeCount and LastNudgeAt track the stage-072 contributor
	// nudge: the head the nudges were for, how many were posted for it
	// (cap 2) and when the last one went out.
	NudgeHead   string    `json:"nudge_head,omitempty"`
	NudgeCount  int       `json:"nudge_count,omitempty"`
	LastNudgeAt time.Time `json:"last_nudge_at,omitempty"`
	// FirstNudgeAt is when the first nudge for NudgeHead went out: the
	// adoption grace (online 2h / offline 15m) counts from here.
	FirstNudgeAt time.Time `json:"first_nudge_at,omitempty"`
	// NudgeOnline records whether the author's relay was online at the first
	// nudge for NudgeHead (selects the online vs offline grace).
	NudgeOnline bool `json:"nudge_online,omitempty"`
	// NudgeReason, NudgeReasonCount and NudgeReasonAt are the per-reason
	// nudge ledger (hivecommons/hive#17067): the reason class the one
	// nudge comment on the PR currently explains, how many nudges that
	// class has had (cap 2, counted across heads) and when the last one
	// went out. A new head red for the same class rewrites the comment
	// without counting; a new class restarts the count.
	NudgeReason      string    `json:"nudge_reason,omitempty"`
	NudgeReasonCount int       `json:"nudge_reason_count,omitempty"`
	NudgeReasonAt    time.Time `json:"nudge_reason_at,omitempty"`
	// NudgeWithheldHead is the head whose nudge comment was withheld
	// because the hive is going to adopt it anyway (hivecommons/hive#18872):
	// the nudge is recorded (the adoption clock runs) but the author hears
	// only the adoption note. When adoption turns out blocked or the author
	// reappears the withheld nudge is posted.
	NudgeWithheldHead string `json:"nudge_withheld_head,omitempty"`
	// NudgeCIChecks, NudgeCIHead, NudgeCIAt, NudgeCIAttempts and NudgeMode
	// are the CI-failure nudge ledger (hivecommons/hive#17328): the sorted
	// failing check names the one nudge comment currently lists, the head
	// they were last seen on, when that set was last counted as a nudge
	// (the ci_failure_cooldown clock), how many red heads the set has been
	// seen on since, and the relay delivery mode of the last dispatch
	// (reused by a same-head rewrite that does not re-dispatch).
	NudgeCIChecks   []string  `json:"nudge_ci_checks,omitempty"`
	NudgeCIHead     string    `json:"nudge_ci_head,omitempty"`
	NudgeCIAt       time.Time `json:"nudge_ci_at,omitempty"`
	NudgeCIAttempts int       `json:"nudge_ci_attempts,omitempty"`
	NudgeMode       string    `json:"nudge_mode,omitempty"`
	// AdoptedHead / AdoptedBy / AdoptedAt record the stage-074 adoption: the
	// contributor head the hive adopted, the superseding App PR's number
	// (0 while the attempt is recorded but no PR exists) and when. One
	// attempt per head.
	AdoptedHead string `json:"adopted_head,omitempty"`
	// AdoptedIntentHead is the contributor's head an in-place adoption
	// started from. Every hive push is judged against the PR's diff at this
	// head, never against the previous hive head, so a refused push cannot
	// become the baseline for the next one and a chain of small cuts cannot
	// erode the change (IntentBaseHead).
	AdoptedIntentHead string `json:"adopted_intent_head,omitempty"`
	// AdoptedForReview says an in-place adoption took the PR over for the
	// review swarm's requested changes, with CI not red. Such a fix may
	// rightly drop part of the PR's change (the review asked for it), so a
	// hive push the intent check refuses is released once the reviewer
	// approves that exact head (hivecommons/hive#16816 follow-up,
	// projectbluefin/utah-packages#943). An adoption for red CI never sets it.
	AdoptedForReview bool      `json:"adopted_for_review,omitempty"`
	AdoptedBy        int       `json:"adopted_by,omitempty"`
	AdoptedAt        time.Time `json:"adopted_at,omitempty"`
	// DuplicateHold is the one-PR-per-issue hold (duplicate_hold.go).
	DuplicateHold DuplicateHold `json:"duplicate_hold,omitzero"`
	// AdoptCheckedAt is the last time the superseding PR's state was polled.
	AdoptCheckedAt time.Time `json:"adopt_checked_at,omitempty"`
	// SupersededBy / SupersededAt record that the superseding App PR merged
	// and the close note was posted on the original (hivecommons/hive#14471).
	// Set once per adoption: the settle pass never re-posts, and the
	// dashboard stage tracker drops the row even when the close itself was
	// refused (a fork PR the App may not close). SupersededOpen is true when
	// the original could not be closed and is left open with the note.
	SupersededBy   int       `json:"superseded_by,omitempty"`
	SupersededAt   time.Time `json:"superseded_at,omitempty"`
	SupersededOpen bool      `json:"superseded_open,omitempty"`
	// ReauthorIssue / ReauthorHead / ReauthorAttempts / ReauthoredAt record
	// that the hive re-authored this PR itself after its fixer gave up on
	// ReauthorHead (hivecommons/hive: "we should not need a re-author pill
	// on a hive agent's PR"): the PR was closed as superseded and a fresh
	// hive PR for ReauthorIssue is opened from the current base. One
	// record per issue — the dashboard reads the fresh PR's lineage from
	// it and the engine refuses a second automatic re-author.
	ReauthorIssue    int       `json:"reauthor_issue,omitempty"`
	ReauthorHead     string    `json:"reauthor_head,omitempty"`
	ReauthorAttempts int       `json:"reauthor_attempts,omitempty"`
	ReauthoredAt     time.Time `json:"reauthored_at,omitempty"`
	// ReauthorNoted is true once the close note was posted on the
	// re-authored PR; the close itself may be retried, the note never.
	ReauthorNoted bool `json:"reauthor_noted,omitempty"`
	// SupersededClosedFirst is true while the original was closed at
	// adoption time, before its copy merged (close-first supersession,
	// hivecommons/hive#15135). The reconciler keeps polling the copy
	// (CloseFirstPollDue): merged clears the flag and the record reads as
	// an ordinary supersession; closed unmerged, red across two heads, or a
	// branch that cannot be pushed reopens the original
	// (MarkAdoptionReopened). AdoptCopyRedHeads are the copy heads seen red
	// so far; AdoptReopenedAt / AdoptReopenedFrom record the last reopen
	// and the copy that failed, so one original is reopened at most once
	// per AdoptionReopenWindow.
	SupersededClosedFirst bool      `json:"superseded_closed_first,omitempty"`
	AdoptCopyRedHeads     []string  `json:"adopt_copy_red_heads,omitempty"`
	AdoptReopenedAt       time.Time `json:"adopt_reopened_at,omitempty"`
	AdoptReopenedFrom     int       `json:"adopt_reopened_from,omitempty"`
	// CloseFirstHeld is true while a close-first close is owed: the
	// write-back gate held it for a content reason (burst, duplicate, rate
	// cap), so the original is still open and a later pass may ask again.
	CloseFirstHeld bool `json:"close_first_held,omitempty"`
	// AdoptCopyConflicting is set when the hive's copy (AdoptedBy) opened
	// conflicting with its base because the contributor head could not be
	// replayed onto it and the fixer's rebase-resolve episode owns the
	// conflict (hivecommons/hive#15307); cleared when the copy reads
	// mergeable again. The tracker row reads "Adopting · fixer resolving
	// conflicts" while it is set.
	AdoptCopyConflicting bool `json:"adopt_copy_conflicting,omitempty"`
	// SupersederMergedNotedHead is the original's head for which the
	// "superseder merged but this PR has moved on" note was posted, so a
	// diverged original is told once per head rather than every poll.
	SupersederMergedNotedHead string `json:"superseder_merged_noted_head,omitempty"`
	// MentionCause is the cause (ReasonClass) the author was last
	// @-mentioned for in the hive status comment. In quiet notification
	// mode a person is mentioned once per distinct cause, not once per
	// head: a mention is an email, and the same cause on a new head is the
	// same ask.
	MentionCause string `json:"mention_cause,omitempty"`
	// ForkGuardChecks are the checks last seen refusing this PR only
	// because it is from a fork (hgithub.PullRequest.ForkGuardChecks,
	// hivecommons/hive#14273). They outlive the head: the policy answers
	// only for the head the last CI-enriched enumeration saw, and a fork
	// guard refuses every head of the PR, so the stage pass reads a later
	// head red on nothing else as the same guard instead of handing it back
	// to its author (projectbluefin/utah-packages#862, #869).
	ForkGuardChecks []string `json:"fork_guard_checks,omitempty"`
	// MergeKind is what a merge lane named when it left MergeKindHead to a
	// person as a kind the hive may not merge by itself
	// (hivecommons/hive#27747). Display evidence only: the tracker reads it
	// for the head it was named on.
	MergeKind     string `json:"merge_kind,omitempty"`
	MergeKindHead string `json:"merge_kind_head,omitempty"`
	// DCOHead, DCOTotal and DCOUnsigned cache the commit check for one head
	// (hivecommons/hive#12542): how many non-merge commits the PR carried
	// and how many lacked a Signed-off-by trailer. DCOUnsignedHive /
	// DCOUnsignedOther split the unsigned ones into those GitHub links to
	// the App bot (the hive's own to rewrite with sign-off) and the rest
	// (re-home); records cached before the split existed have neither (see
	// Record.DCOSplitKnown). One commits GET per head, never per cycle.
	DCOHead              string `json:"dco_head,omitempty"`
	DCOTotal             int    `json:"dco_total,omitempty"`
	DCOUnsigned          int    `json:"dco_unsigned,omitempty"`
	DCOUnsignedHive      int    `json:"dco_unsigned_hive,omitempty"`
	DCOUnsignedOther     int    `json:"dco_unsigned_other,omitempty"`
	DCOSquashUnsafeHive  int    `json:"dco_squash_unsafe_hive,omitempty"`
	DCOSquashUnsafeKnown bool   `json:"dco_squash_unsafe_known,omitempty"`
	// FirstCommitAt is when the PR's earliest commit was authored, from the
	// same commits GET; it outlives the head, which it does not depend on.
	FirstCommitAt time.Time `json:"first_commit_at,omitzero"`
	// DCOSplitHiveIdentity marks a split computed with the hive's own
	// identities (project.ai_author) counted as the hive's; records cached
	// before that (hivecommons/hive#16701) lack it and are read again once.
	DCOSplitHiveIdentity bool `json:"dco_split_hive_identity,omitempty"`
	// DCOSignoffHead, DCOSquashUnsafeOther and DCOMismatchedSignoff cache
	// the sign-off attribution split for one head (hivecommons/hive#24908):
	// how many signed commits are self-signed by an author other than the
	// PR author (a maintainer's fix on someone else's PR — merge-commit
	// material), and how many are signed by neither the PR author nor their
	// own author (no merge method repairs those). Carried under its own head
	// marker so records cached before the split existed read as unknown,
	// never as zero, and the commits are read again once.
	DCOSignoffHead       string `json:"dco_signoff_head,omitempty"`
	DCOSquashUnsafeOther int    `json:"dco_squash_unsafe_other,omitempty"`
	DCOMismatchedSignoff int    `json:"dco_mismatched_signoff,omitempty"`
	// DCOHiveCommitsHead, DCOHiveCommits and DCOHiveCommitsFirst cache, for
	// one head, the SHAs counted in DCOSquashUnsafeHive (oldest first) and
	// whether every other commit comes after them (hivecommons/hive#27633).
	// Set only when there are such commits; own head marker as above.
	DCOHiveCommitsHead  string   `json:"dco_hive_commits_head,omitempty"`
	DCOHiveCommits      []string `json:"dco_hive_commits,omitempty"`
	DCOHiveCommitsFirst bool     `json:"dco_hive_commits_first,omitempty"`
	// EntryCommented records that the stage's entry comment (085 "needs a
	// decision", 090 "ready for a human merge") was posted for the current
	// stage visit; reset on every stage change so each transition explains
	// itself exactly once (hivecommons/hive#12528).
	EntryCommented bool `json:"entry_commented,omitempty"`
	// EntryCommentedHead / EntryCommentedStage are the head and stage of the
	// last entry comment posted. Unlike EntryCommented they survive stage
	// changes, so a same-head flap back into the same stage does not repost a
	// byte-identical comment (hivecommons/hive#12878).
	EntryCommentedHead  string `json:"entry_commented_head,omitempty"`
	EntryCommentedStage Stage  `json:"entry_commented_stage,omitempty"`
	// EntryCommentedCauses are the cause digests (EntryCause) of every
	// entry comment posted for EntryCommentedStage/EntryCommentedHead. A
	// parked PR whose decision cause changes on the same head — sentinel
	// alert cleared, workflow-path fence now the blocker — gets each distinct
	// cause explained once, not a byte-identical repost and not silence.
	EntryCommentedCauses []string `json:"entry_commented_causes,omitempty"`
	// EntryCommentedDecisionKey is the writeback.DecisionKey of the last 085
	// entry comment: the superseding PR the reviewer named, or the
	// normalised question. It survives heads and stage flaps, so the same
	// question re-asked on a merge-from-base head is not re-posted
	// (hivecommons/hive#15499).
	EntryCommentedDecisionKey string `json:"entry_commented_decision_key,omitempty"`
	// History is the item's recent stage transitions, oldest first, capped
	// at HistoryLimit: each entry is the stage entered, when, and the reason
	// at entry. The dashboard's Hive activity monitor renders it as the
	// item's tracker trail; nothing in the reconciler reads it back.
	History []Hop `json:"history,omitempty"`
	// AdoptMode is how the hive adopted the PR: AdoptModeSupersede (an App
	// PR from hive/adopt-<n> carries the head) or AdoptModeInPlace (the
	// hive's fix lane pushes to the PR's own branch, maintainer_can_modify).
	// Empty on records written before in-place adoption existed, which were
	// all supersessions.
	AdoptMode string `json:"adopt_mode,omitempty"`
	// AdoptReason is why the hive adopted ("contributor-offline",
	// "contributor-unregistered", "grace-elapsed").
	AdoptReason string `json:"adopt_reason,omitempty"`
	// AdoptDiffFence is the contributor lane's diff-fence reason
	// ("contributor-lane:tests-removed", "contributor-lane:workflow-path")
	// the adopted head tripped when the hive took it over. Adoption is not
	// a merge, so the fence does not refuse it; it is carried on the record
	// (and into the superseding PR's body) so the merge stays a person's
	// whichever lane evaluates the head. Empty when the diff read clean.
	AdoptDiffFence string `json:"adopt_diff_fence,omitempty"`
	// YieldedHead is the contributor head the hive yielded an in-place
	// adoption on (the author pushed again); the yield note is posted once
	// per head.
	YieldedHead string `json:"yielded_head,omitempty"`
	// HivePushedHeads are heads the hive recorded pushing to this adopted PR.
	// They are trusted local evidence for in-place adoption attribution when
	// the later GitHub commit object cannot link the commit to the App.
	HivePushedHeads []string `json:"hive_pushed_heads,omitempty"`
	// CoveringPR is the store key ("owner/repo#n") of the open pull request
	// that put an issue at 040-covered-by-pr, as the last derivation knew
	// it; empty at any other stage or when the covering PR was not named.
	// An out-of-cycle fact (a claim, its release, a start mark) consults it
	// so a PR that still covers the issue is not forgotten between sweeps.
	CoveringPR string `json:"covering_pr,omitempty"`
	// DirectionAt is when the owner direction standing on this issue was
	// recorded (the hive's accepted `/hive decision` / `/hive approve`
	// reply), as the last issue stage sweep read it; zero when the issue
	// carries none. DirectionAnsweredAt is the DirectionAt a pull request
	// opened after it has since covered: that direction is spent, and only
	// a newer one makes the issue work again (StandingDirectionAt,
	// hivecommons/hive#25980). DirectionAnsweredAt outlives the stage, so a
	// claim or churn record ageing out of the ledger cannot re-offer a
	// direction that was already worked.
	DirectionAt         time.Time `json:"direction_at,omitempty"`
	DirectionAnsweredAt time.Time `json:"direction_answered_at,omitempty"`
	// TriageClearedAt is when the hive's stage write last took the
	// reporter-trust awaiting label (`needs-triage`) off this issue once
	// its stage settled triage (hivecommons/hive#14586). Zero when the hive
	// never removed it.
	TriageClearedAt time.Time `json:"triage_cleared_at,omitempty"`
	// TriageClearYielded is set once the awaiting label was seen back on
	// the issue after the hive removed it: another writer (a repository's
	// own triage tooling, a person) owns it there, so the hive never
	// removes it from this issue again (hivecommons/hive#18387). Sticky for
	// the life of the record: the other writer re-adds within seconds, so
	// a reset on a read that finds the label briefly absent would restart
	// the remove / re-add loop.
	TriageClearYielded bool `json:"triage_clear_yielded,omitempty"`
	// OpenPRLabelClearedAt is when the hive's stage write last took
	// `has-open-pr` off this issue because no open PR links it any more.
	// Zero when the hive never removed it, or since a linking PR was seen
	// beside the label again (ResetOpenPRLabelClear).
	OpenPRLabelClearedAt time.Time `json:"open_pr_label_cleared_at,omitempty"`
	// OpenPRLabelClearYielded is set once `has-open-pr` was seen back on
	// the issue, with no open PR linking it, after the hive removed it:
	// another writer owns it there, so the hive leaves it until a linking
	// PR is seen beside it again.
	OpenPRLabelClearYielded bool `json:"open_pr_label_clear_yielded,omitempty"`
	// AdoptedHeadAt is when AdoptedHead last moved under a live in-place
	// adoption: the adoption itself, then each hive push. Zero only on
	// records written before it existed (hivecommons/hive#13040); the
	// reconciler stamps those on first sight (StampAdoptedHeadAt) rather
	// than reading the dwell from AdoptedAt, which may be a head or more
	// behind. AdoptedHeadSince resolves it.
	AdoptedHeadAt time.Time `json:"adopted_head_at,omitempty"`
	// FixerQueuedHead / FixerQueuedSeenAt record that the fixer queue last
	// listed the adopted PR at this head for work the hive can push, and
	// when. FixerAttemptedHead / FixerAttemptedAt record when a fixer kick
	// first carried that row. Together they let the 074 dwell wait while a
	// busy fixer has not reached the head (hivecommons/hive#15036); a new
	// head matches neither, so both reset on their own.
	FixerQueuedHead    string    `json:"fixer_queued_head,omitempty"`
	FixerQueuedSeenAt  time.Time `json:"fixer_queued_seen_at,omitempty"`
	FixerAttemptedHead string    `json:"fixer_attempted_head,omitempty"`
	FixerAttemptedAt   time.Time `json:"fixer_attempted_at,omitempty"`
	// AdoptEscalatedHead / AdoptEscalatedReason record that the adoption
	// sits at this head past the 074 dwell with nothing the hive can push
	// and is a person's (stage 085) for that lane reason. The escalation
	// holds while the reason holds: ClearAdoptionEscalation releases it
	// when the blocker clears or the head moves.
	AdoptEscalatedHead   string `json:"adopt_escalated_head,omitempty"`
	AdoptEscalatedReason string `json:"adopt_escalated_reason,omitempty"`
	// AdoptEscalationNotedHead / AdoptEscalationNotedReasons are the head
	// the escalation note was posted for and every escalation reason a note
	// explained on it. They are written only once GitHub accepted the post,
	// so a failed one is retried on a later sweep, and they survive
	// ClearAdoptionEscalation so a blocker that flaps on one head is noted
	// once per reason. A head with no reasons is a record from before the
	// reasons were kept; AdoptionEscalationNoted reads it as noted for any.
	AdoptEscalationNotedHead    string   `json:"adopt_escalation_noted_head,omitempty"`
	AdoptEscalationNotedReasons []string `json:"adopt_escalation_noted_reasons,omitempty"`
	// AdoptDecisionLapseHead / AdoptDecisionLapseAt are the head and the
	// time of the person's decision whose lapse was last noted on it: a
	// return of an escalated adopted head that had its full dwell with
	// nothing pushed, so the same stall parked the PR again. Written only
	// once GitHub accepted the note, so it posts once per (head, decision)
	// and a failed post is retried; a new head or a newer decision notes
	// again.
	AdoptDecisionLapseHead string    `json:"adopt_decision_lapse_head,omitempty"`
	AdoptDecisionLapseAt   time.Time `json:"adopt_decision_lapse_at,omitzero"`
	// Hold is who set the `hold` label the item wears and why, read by the
	// stage-label pass from the label event and the hive's notice comment
	// (hivecommons/hive#15020); nil when the item is not held or nothing
	// about the hold could be read.
	Hold *HoldProvenance `json:"hold,omitempty"`
	// SoakHead / SoakStartedAt / SoakWindowSeconds record the soak the lane
	// is holding this PR for: the head that must sit unchanged, when it was
	// first seen green, and the window it must sit for. Written by the pass
	// whether the lane admitted the head (095) or trust still blocks it
	// (060, RouteHuman's "soak Nm remaining"), so the dashboard counts the
	// same clock down in both places and notices a head that moved on.
	// Cleared when the head is not soaking.
	SoakHead          string    `json:"soak_head,omitempty"`
	SoakStartedAt     time.Time `json:"soak_started_at,omitempty"`
	SoakWindowSeconds int64     `json:"soak_window_s,omitempty"`
	// AdoptBlockedHead / AdoptBlockedBy / AdoptBlockedAt record that
	// adoption came due at this head and the engine held it for a reason a
	// person must settle (AdoptBlockedAuthorMaintainer: the author
	// maintains the repository under maintainer_policy: ask —
	// hivecommons/hive#14524). The activity monitor reads it to say why a
	// nudged PR is not adopted and to offer Adopt; adoption or a new nudge
	// head clears it.
	AdoptBlockedHead string    `json:"adopt_blocked_head,omitempty"`
	AdoptBlockedBy   string    `json:"adopt_blocked_by,omitempty"`
	AdoptBlockedAt   time.Time `json:"adopt_blocked_at,omitempty"`
	// AdmittedHead / AdmittedBy / AdmittedAt record a person's trust
	// override for one head (hivecommons/hive#15136): an owner or trusted
	// merger approved the PR from the dashboard (or `/hive decision
	// approve`), so for THAT head the contributor lane treats the author
	// as trusted and the adoption engine does not take the PR over.
	// AdmittedBy is "operator-approval:<login>". A new head drops it:
	// the person approved what they read, not what came after.
	AdmittedHead string    `json:"admitted_head,omitempty"`
	AdmittedBy   string    `json:"admitted_by,omitempty"`
	AdmittedAt   time.Time `json:"admitted_at,omitempty"`
	// ApprovedHead / ApprovedBy record the trusted merger whose GitHub
	// approval the stage pass found on a head (a lane noted it, or the
	// 085 route read it, hivecommons/hive#18849). It is display evidence
	// only, not a trust override like AdmittedBy: the Activity monitor reads
	// it at 085, where the stage reason carries no `:human-approved@`
	// suffix, so the row does not ask for the approval again. A new head
	// makes it stale; HeadApprover checks the head.
	ApprovedHead string `json:"approved_head,omitempty"`
	ApprovedBy   string `json:"approved_by,omitempty"`
	// TrustedAuthorMergesHead / TrustedAuthorHoldLabel record the head the
	// stage pass routed as a requires_human 085 the trusted-author lane
	// merges anyway (Route.TrustedAuthorMerges), and the label that stops
	// it; TrustedAuthorMergesAt is the pass that last said so. Display
	// evidence only, like ApprovedHead: the Activity monitor's decision
	// popover and the PR's "Your move" section read it so they do not say
	// the hive will not merge the PR (hivecommons/hive#19421). The pass
	// clears it when its route for the head says otherwise; a new head, or
	// no pass renewing it within TrustedAuthorMergesMaxAge, makes it stale
	// (TrustedAuthorMergesOn).
	TrustedAuthorMergesHead string    `json:"trusted_author_merges_head,omitempty"`
	TrustedAuthorHoldLabel  string    `json:"trusted_author_hold_label,omitempty"`
	TrustedAuthorMergesAt   time.Time `json:"trusted_author_merges_at,omitempty"`
	// LaneAuthorHead / LaneAuthorLane record the head whose author a merge
	// lane accepted, and that lane; LaneAuthorAt is the pass that last said
	// so. It is the lane's own answer to "may this author's pull request
	// merge with nobody asked", and the Activity monitor reads it instead of
	// working trust out again (hivecommons/hive#27991). It opens no merge
	// gate. A new head, or no pass renewing it within LaneAuthorMaxAge,
	// makes it stale (LaneAcceptsAuthor).
	LaneAuthorHead string    `json:"lane_author_head,omitempty"`
	LaneAuthorLane string    `json:"lane_author_lane,omitempty"`
	LaneAuthorAt   time.Time `json:"lane_author_at,omitempty"`
	// EntryCommentedTrustedMerges records whether the 085 entry comment
	// was last rendered saying the trusted-author lane will still merge the
	// PR (Route.TrustedAuthorMerges). The causes already explained do not
	// tell the two wordings apart, so the comment is rewritten in place
	// whenever the current route's wording differs (hivecommons/hive#19421).
	EntryCommentedTrustedMerges bool `json:"entry_commented_trusted_merges,omitempty"`
	// Human071TrustedMerges is the same for the trusted human's 071 note on
	// NudgeHead: whether it was last written saying the PR will still merge.
	// No 071 note says so any more (a requires_human verdict on a person's
	// PR is the 085 decision, hivecommons/hive#20750); the field stays so
	// records stored with it still read.
	Human071TrustedMerges bool `json:"human_071_trusted_merges,omitempty"`
	// Human071NoteRetired records that the trusted human's 071 note was
	// taken down after the PR left 071: the status card's human-071-note
	// section removed and any comment of its own marked superseded. A new
	// 071 note clears it.
	Human071NoteRetired bool `json:"human_071_note_retired,omitempty"`
	// DecisionCommentRetired records that the 085 entry comment was edited
	// to say it is superseded after the PR left 085. A new 085 entry
	// rewrites the comment and clears it.
	DecisionCommentRetired bool `json:"decision_comment_retired,omitempty"`
	// AdoptForcedBy / AdoptForcedAt record an operator's "Adopt now": the
	// login that forced adoption and when, or one of the hive's own markers
	// (AdoptForcedByPersonTimer, AdoptForcedByAbandoned,
	// AdoptForcedByGraceElapsed) when the hive recorded the mark itself. The
	// next sweep adopts by supersession at once, regardless of the author's
	// presence and of maintainer_policy; the attempt clears it (MarkAdopted).
	AdoptForcedBy string    `json:"adopt_forced_by,omitempty"`
	AdoptForcedAt time.Time `json:"adopt_forced_at,omitempty"`
	// AdoptForcedNote is the operator's Adopt now comment, recorded on the
	// hive's copy as a change request when the copy opens. Cleared with the
	// forced mark.
	AdoptForcedNote string `json:"adopt_forced_note,omitempty"`
	// RerouteTo / RerouteBy / RerouteAt / RerouteReason record an
	// operator's "Reroute to another clanker": the PR's follow-up work was
	// offered to RerouteTo's queue instead of waiting on the author.
	// RerouteHead is the head the reroute was issued for; a new head (the
	// target or the author pushed) ends the reroute. RerouteFallbackAt is
	// when the pickup window lapsed and the hive fell back to Adopt now.
	RerouteTo         string    `json:"reroute_to,omitempty"`
	RerouteBy         string    `json:"reroute_by,omitempty"`
	RerouteAt         time.Time `json:"reroute_at,omitempty"`
	RerouteReason     string    `json:"reroute_reason,omitempty"`
	RerouteHead       string    `json:"reroute_head,omitempty"`
	RerouteFallbackAt time.Time `json:"reroute_fallback_at,omitempty"`
	// ReroutedAt is when an operator last rerouted this PR's work. Unlike
	// RerouteAt it survives ClearReroute, so the fork escalation can tell
	// that someone other than the author was asked to carry the work.
	ReroutedAt time.Time `json:"rerouted_at,omitempty"`
	// DCORepairHead is the in-place-adopted head whose unsigned hive
	// commits the hive last rewrote with its sign-off on the contributor
	// branch (hivecommons/hive#14666); one attempt per head.
	DCORepairHead string `json:"dco_repair_head,omitempty"`
	// AdoptRecoveryAttempt is the "<head>@<base tip>" pair the hive last
	// tried to recover a stale-red in-place adoption on (update-branch or a
	// re-run of the failed jobs, hivecommons/hive#14500); one attempt per
	// pair. AdoptRecoveryCount counts attempts across heads for the
	// adoption so a base that keeps moving under a red head cannot churn
	// update-branch commits forever; both reset with the adoption.
	AdoptRecoveryAttempt string `json:"adopt_recovery_attempt,omitempty"`
	AdoptRecoveryCount   int    `json:"adopt_recovery_count,omitempty"`
	// AdoptOrphanedBy / AdoptOrphanedAt / AdoptOrphanCount record that a
	// supersede-mode adoption's hive copy was closed without merging
	// (hivecommons/hive#15052: the duplicate-fix sweep closed #14977 under
	// #14947). The reconciler re-adopts from the same head; the count and
	// time let it stop when the fresh copy is closed again within
	// AdoptionOrphanLoopWindow (reason LaneReasonAdoptionChildClosedTwice).
	// All three reset with the adoption.
	AdoptOrphanedBy  int       `json:"adopt_orphaned_by,omitempty"`
	AdoptOrphanedAt  time.Time `json:"adopt_orphaned_at,omitempty"`
	AdoptOrphanCount int       `json:"adopt_orphan_count,omitempty"`
	// AdoptMarkerScanHead is the head at which the reconciler last read the
	// PR's comments for an adoption marker the store no longer carries (a
	// record that forgot its adoption, or a store rebuilt from scratch);
	// one read per head.
	AdoptMarkerScanHead string `json:"adopt_marker_scan_head,omitempty"`
	// MergeCommitNotedHead is the head the `merge-method/merge` note was
	// posted for, so the lane explains the merge method once per head.
	MergeCommitNotedHead string `json:"merge_commit_noted_head,omitempty"`
	// SignoffAttributionNotedHead is the head the 085 maintainer note for
	// hive-caused sign-off attribution was posted for, once per head.
	SignoffAttributionNotedHead string `json:"signoff_attribution_noted_head,omitempty"`
	// ForkRehomeRefusedHead is the head of a fork PR the hive declined to
	// move into a branch of the base repository (supersede / re-home).
	ForkRehomeRefusedHead string `json:"fork_rehome_refused_head,omitempty"`
	// AuthorRepliedHead / AuthorRepliedAt record that automatic adoption
	// came due at this head after the PR's author had replied on the PR
	// since the nudge, and when the hive held it for that: the PR waits at
	// 085 (AuthorRepliedReason) until a person answers. AuthorRepliedChangesBy
	// is the person whose change request stood on the head then ("" when
	// none). The replies are read once per head; a new head no longer
	// matches.
	AuthorRepliedHead      string    `json:"author_replied_head,omitempty"`
	AuthorRepliedAt        time.Time `json:"author_replied_at,omitzero"`
	AuthorRepliedChangesBy string    `json:"author_replied_changes_by,omitempty"`
	// AuthorRepliedApprovedBy / AuthorRepliedApprovedAt record a trusted
	// merger's GitHub approval of the held head submitted after the hold:
	// the review's changes request is answered for this head, read once
	// and kept here so every pass sees it, whichever lane noted the
	// verdict.
	AuthorRepliedApprovedBy string    `json:"author_replied_approved_by,omitempty"`
	AuthorRepliedApprovedAt time.Time `json:"author_replied_approved_at,omitzero"`
	// AuthorReplyCheckedHead / AuthorReplyCheckedAt / AuthorReplyReviewsAt
	// record that the author-reply check read the head's replies and found
	// none after the nudge, and when: the PR's comments and review-thread
	// comments (re-read later only from then on) and its reviews (which
	// cannot be listed "since", so re-read in full only after a while). A
	// due adoption that keeps deferring further down does not re-read every
	// list in full each sweep; a new head no longer matches.
	AuthorReplyCheckedHead string    `json:"author_reply_checked_head,omitempty"`
	AuthorReplyCheckedAt   time.Time `json:"author_reply_checked_at,omitzero"`
	AuthorReplyReviewsAt   time.Time `json:"author_reply_reviews_at,omitzero"`
	// AuthorUpdateOwedHead / AuthorUpdateOwedAt record the head of an
	// agent author's fork PR that was sent back at 072 for a branch update
	// the App could not push (fork-workflow-update), and when that stage was
	// written for that head. The clock is cleared when the head leaves 072
	// for anything else and restarts on a new head; after the 072 dwell the
	// PR goes back to the 085 hand-off.
	AuthorUpdateOwedHead string    `json:"author_update_owed_head,omitempty"`
	AuthorUpdateOwedAt   time.Time `json:"author_update_owed_at,omitzero"`
	// TrustAnnouncedAt is set on a TrustPromotionKey record when the
	// contributor lane posted its one "now trusted for contributor-lane
	// merging in this hive" comment for the author
	// (hivecommons/hive#15443). Zero while the author is promoted but no
	// comment has landed yet.
	TrustAnnouncedAt time.Time `json:"trust_announced_at,omitempty"`
	// LastSeen is the last cycle the item was observed; stale records are
	// pruned by Prune so a closed item does not live in the file forever.
	LastSeen time.Time `json:"last_seen"`
	// LastActivityAt is when somebody other than the hive last touched the
	// item as far as the reconciler can tell (hivecommons/hive#12534): a new
	// head, a comment, a review/verdict, a CI state change or a non-hive
	// label change. Stalled measures quiet time from here, never from the
	// PR's updated_at (which the hive's own writes bump).
	LastActivityAt time.Time `json:"last_activity_at,omitempty"`
	// ActivityHead, ActivityComments, ActivityReviews and ActivityDigest are
	// the last observed activity inputs; a change in any of them is
	// activity. ActivityComments counts the hive's own comments too, so the
	// reconciler adds the ones it posts (CountOwnComments) and they never
	// read as someone else acting. ActivityReviews counts review
	// submissions by people (not the hive app), with or without inline
	// comments: a body-only Approve / Request-changes is activity too.
	ActivityHead     string `json:"activity_head,omitempty"`
	ActivityComments int    `json:"activity_comments,omitempty"`
	ActivityReviews  int    `json:"activity_reviews,omitempty"`
	ActivityDigest   string `json:"activity_digest,omitempty"`
	// WaitingOnHive records that, at the last observation, the item was
	// waiting on the hive (required checks running, reviewer verdict
	// pending for the head): it cannot stall, whatever the quiet time.
	WaitingOnHive bool `json:"waiting_on_hive,omitempty"`
	// HiveHeldWarned is set once the hive-side alert for an item held by
	// the hive past its dwell has been logged; activity resets it.
	HiveHeldWarned bool `json:"hive_held_warned,omitempty"`
	// WaitingPushSince is when the current waiting-on-push state began
	// (hivecommons/hive#15784): entry to 071 / 072, or a head the sweep
	// evaluated and still routed back to the author. The dashboard ages
	// the "waiting on @author to push" pill from it. Zero outside those
	// stages.
	WaitingPushSince time.Time `json:"waiting_push_since,omitempty"`
	// LastPushAt / LastPushSha record the last head change seen while the
	// item sat in the CI / Review column: from the webhook re-read of a
	// `pull_request` synchronize delivery (NotePush) or, as the fallback,
	// from the head change the next enumerate observed (NoteActivity). A
	// new waiting-on-push state clears them; leaving the column clears
	// them too.
	LastPushAt  time.Time `json:"last_push_at,omitempty"`
	LastPushSha string    `json:"last_push_sha,omitempty"`
	// HeadChangedAt is when NoteActivity last saw the head change, at any
	// stage; unlike LastPushAt nothing clears it. LastHeadChange reads both.
	HeadChangedAt time.Time `json:"head_changed_at,omitzero"`
	// ReworkAskedAt / ReworkPushedHead / ReworkPushedAt remember the
	// author's answer to a 071 / 072 ask across the re-ask on the head
	// they pushed (hivecommons/hive#16021): when the hive first asked them
	// to push in this run of asks, and the latest head seen after it with
	// when it landed. A new head red again re-enters 071 within one sweep,
	// which restarts the waiting-on-push state and re-nudges for the new
	// head — the two fields the dashboard's rework chip read — so the
	// row said "no response" to an author who had just pushed. Cleared
	// when the pushed head settles in the CI / Review column without a
	// re-ask, and when the item leaves the column.
	ReworkAskedAt    time.Time `json:"rework_asked_at,omitempty"`
	ReworkPushedHead string    `json:"rework_pushed_head,omitempty"`
	ReworkPushedAt   time.Time `json:"rework_pushed_at,omitempty"`
	// LabelsSuppressed is set when the write-back gate kept the stage
	// labels off the item on GitHub (a contributor PR without the opt-in
	// label): the stage lives in this record only, so a label-less item
	// is not evidence that a park lifted (hivecommons/hive#15541 rows read
	// "PR in progress" while the record said 085).
	LabelsSuppressed bool `json:"labels_suppressed,omitempty"`
	// LabelsSuppressedReason is the write-back gate's reason for the last
	// refusal ("needs-opt-in-label — #N carries none of …"), "" otherwise.
	LabelsSuppressedReason string `json:"labels_suppressed_reason,omitempty"`
	// TrainEjectedWhy / TrainEjectedHead / TrainEjectedAt record the merge
	// train's last ejection of this PR (hivecommons/hive#15825): the head
	// it was ejected at, why (head-moved, ci-pending, ci-red,
	// verdict-owed, conflicting, …) and when. The tracker's gray pill
	// carries the lineage ("left merge train · pushed 3m ago") while the
	// row sits back in the CI / Review column; re-admission clears it.
	TrainEjectedWhy  string    `json:"train_ejected_why,omitempty"`
	TrainEjectedHead string    `json:"train_ejected_head,omitempty"`
	TrainEjectedAt   time.Time `json:"train_ejected_at,omitempty"`
	// AbandonedAt / AbandonedBlocker / AbandonedIdleSince record that a
	// contributor PR parked at 071 or at an adoption-stalled 085 sat idle
	// past governor.labels.stage.abandon_after (see abandon.go): when the
	// flag was set, the blocker the park was for (the reason without its
	// adoption-stalled: prefix) and when the idle clock started. The stage
	// and Reason are unchanged; the flag only changes how the row reads
	// ("abandoned 9d: check-failing:unit") and routes it to the "close or
	// take over" review group. Outside activity clears all three. Every
	// abandon field is omitzero, so a hive with the setting off persists
	// exactly the bytes it did before.
	AbandonedAt        time.Time `json:"abandoned_at,omitzero"`
	AbandonedBlocker   string    `json:"abandoned_blocker,omitempty"`
	AbandonedIdleSince time.Time `json:"abandoned_idle_since,omitzero"`
	// AbandonActivityAt is the idle clock's own outside-activity anchor:
	// the last head push that was not the hive's, or a rise in the comment
	// or (people's) review count. Unlike LastActivityAt it ignores the
	// verdict / CI / label digest, which flips on every 085 <-> 074 hop, so
	// the hive's own churn never restarts the clock. Written only while the
	// clock runs for the PR (Activity.TrackIdle); seeded from LastActivityAt
	// the first time.
	AbandonActivityAt time.Time `json:"abandon_activity_at,omitzero"`
	// AbandonMaintainerSeen is set once the stage pass saw the PR as the
	// hive's own or its author as a maintainer (an owner, a trusted author
	// or merger, a trusted bot, an OWNER / MEMBER / COLLABORATOR
	// association, or write / maintain / admin on the repository when the
	// trusted contributor timer reads it) while an idle clock was on. Sticky for the
	// life of the record: a later pass that misses the signal never flags
	// or closes the PR.
	AbandonMaintainerSeen bool `json:"abandon_maintainer_seen,omitempty"`
	// AbandonTrustedSeen is set once the stage pass saw the PR's author as
	// trusted: role/trusted or a trusted registry tier with no maintainer
	// signal, a trusted contributor. Sticky: the PR stays on
	// governor.labels.stage.abandon_after_trusted (AbandonTrustedTimer)
	// when a later pass's role falls back. Records from before
	// abandon_after_trusted have it set for maintainers too; the pass marks
	// AbandonMaintainerSeen from the maintainer signals before it picks a
	// threshold, and the trusted timer reads the repository permission
	// before it flags.
	AbandonTrustedSeen bool `json:"abandon_trusted_seen,omitempty"`
	// AbandonCheckedAt is when the one confirming read (comments and
	// reviews since the idle clock started) last ran for this PR, so a
	// failed read backs off instead of repeating every sweep.
	AbandonCheckedAt time.Time `json:"abandon_checked_at,omitzero"`
	// AbandonNoticeAt is when the auto-close warning was posted
	// (governor.labels.stage.abandon_close_repos); AbandonClosedAt is when
	// the hive closed the PR after the grace; AbandonCloseTriedAt is the
	// last close attempt GitHub refused, so a refusal backs off.
	// AbandonNoticeResetAt is when a hold or keep-open label last cancelled
	// the countdown, so a notice posted before it never counts again. All
	// clear with the flag.
	AbandonNoticeAt      time.Time `json:"abandon_notice_at,omitzero"`
	AbandonClosedAt      time.Time `json:"abandon_closed_at,omitzero"`
	AbandonCloseTriedAt  time.Time `json:"abandon_close_tried_at,omitzero"`
	AbandonNoticeResetAt time.Time `json:"abandon_notice_reset_at,omitzero"`
	// PersonNoticeAt / PersonNoticeResetAt / PersonTakeoverAt are the
	// opt-in timer for a person's sent-back PR (governor.labels.stage.
	// adoption.person_after, person_takeover.go): when the hive posted its
	// one takeover notice, when a hold, a keep-open label, activity or the
	// PR leaving 071 / 072 last cancelled that countdown (so a notice
	// posted before it never counts again), and when the timer handed the
	// PR to the Adopt now path. PersonCheckedAt is when the read before
	// the notice last found a person's change request or failed, so it
	// backs off (AbandonRecheckEvery) instead of repeating every sweep. The
	// timer shares the idle anchor (AbandonActivityAt) with abandon_after.
	// All omitzero, so a hive with the timer off persists exactly the bytes
	// it did before.
	PersonNoticeAt      time.Time `json:"person_notice_at,omitzero"`
	PersonNoticeResetAt time.Time `json:"person_notice_reset_at,omitzero"`
	PersonTakeoverAt    time.Time `json:"person_takeover_at,omitzero"`
	PersonCheckedAt     time.Time `json:"person_checked_at,omitzero"`
	// ReworkRequeue is the hub's budget for requeueing this PR's stage-072
	// rework after its fix-pr delivery was lost (SetReworkRequeue,
	// hivecommons/hive#24092). omitzero, so a PR never requeued persists
	// exactly the bytes it did before.
	ReworkRequeue ReworkRequeue `json:"rework_requeue,omitzero"`
	// QueueRelease is an operator's "Release to the fix queue" and what
	// became of it (queue_release.go, hivecommons/hive#26254).
	QueueRelease QueueRelease `json:"queue_release,omitzero"`
	// LentPushRefusedHead is the head at which a push with a key the hub
	// lent for this PR's rework was refused (SetLentPushRefusedHead,
	// hivecommons/hive#25022): the hub lends no key for the PR again until
	// its head changes. omitempty, so a PR never lent persists exactly the
	// bytes it did before.
	LentPushRefusedHead string `json:"lent_push_refused_head,omitempty"`
	// LentPushWorkflows is a worker's report that the fix for one head
	// changes a workflow file, which a lent key cannot push
	// (SetLentPushWorkflows, hivecommons/hive#28151). omitzero, as above.
	LentPushWorkflows LentPushWorkflows `json:"lent_push_workflows,omitzero"`
	// WorkerTakeover counts the takeovers of a head its workers gave up on
	// (NoteWorkerTakeover, hivecommons/hive#28269). omitzero, as above.
	WorkerTakeover WorkerTakeover `json:"worker_takeover,omitzero"`
	// CopyOutcome is why the engine opened no copy of a head no worker may push
	// the fix to (hivecommons/hive#28951).
	CopyOutcome CopyOutcome `json:"copy_outcome,omitzero"`
	// FixAttempts are the workers' turns on this pull request, over every head
	// it had, newest last (EditFixAttempts, hivecommons/hive#28269).
	FixAttempts []FixAttempt `json:"fix_attempts,omitempty"`
	// RedDropped counts the red pushes cut from FixAttempts by FixAttemptsMax
	// since the last fixed one, so the run of red commits is not capped with
	// the list (hivecommons/hive#28269). RedDroppedAt is when the newest of
	// them ended, so a person's later decision can leave them out
	// (RedDroppedSince).
	RedDropped   int       `json:"red_dropped,omitempty"`
	RedDroppedAt time.Time `json:"red_dropped_at,omitzero"`
	// AuthorDirection is the hub's budget for handing a recorded author
	// direction to the author's relay while the PR is parked at
	// 085-needs-decision (SetAuthorDirection, hivecommons/hive#24343). It is
	// what stops a healthy relay from being handed the same direction twice
	// and what bounds a relay that keeps coming back. omitzero, so a PR with
	// no direction persists exactly the bytes it did before.
	AuthorDirection AuthorDirection `json:"author_direction,omitzero"`
	// AdoptAskedHead / AdoptAskedAt / AdoptAskAnswered are the question
	// maintainer_policy: ask puts to the owner about this head, when it was
	// put, and whether the owner answered with something other than Adopt
	// (adoption_ask.go, hivecommons/hive#27329).
	AdoptAskedHead   string    `json:"adopt_asked_head,omitempty"`
	AdoptAskedAt     time.Time `json:"adopt_asked_at,omitzero"`
	AdoptAskAnswered bool      `json:"adopt_ask_answered,omitempty"`
	// DraftTakeoverHead is the head of a contributor's draft the takeover
	// clock ran out on (draft_takeover.go, hivecommons/hive#27329).
	// DraftMovedAt is when that draft last moved, and DraftAuthorOnline
	// whether its author's relay was online when the clock ran out. They are
	// not the Nudge* fields because nobody was nudged; read either through
	// TakeoverClock.
	DraftTakeoverHead string    `json:"draft_takeover_head,omitempty"`
	DraftMovedAt      time.Time `json:"draft_moved_at,omitzero"`
	DraftAuthorOnline bool      `json:"draft_author_online,omitempty"`
}

// Activity is what the reconciler observed this cycle that a person (or
// CI) could have changed; see Store.NoteActivity.
type Activity struct {
	// Head is the current head SHA ("" for an issue).
	Head string
	// Comments is the issue + review comment count, or -1 when unknown
	// (the lane did not fetch the PR this cycle).
	Comments int
	// OwnComments is how many comments the hive posted on the item after
	// Comments was fetched this cycle. They are added to the stored count
	// but never compared, so the next fetch (which includes them) does not
	// read them as a person acting.
	OwnComments int
	// Reviews is the number of review submissions by people (the hive
	// app's own reviews excluded), or -1 when unknown (the lane did not
	// list reviews this cycle). It catches a body-only Approve or
	// Request-changes, which Comments (inline comments only) misses.
	Reviews int
	// Digest summarises the verdict, CI state and non-hive labels; any
	// change is activity.
	Digest string
	// At, when non-zero, is the real timestamp of the activity when the
	// caller has one; zero means "now" (the cycle that first observed it,
	// which is what the PR reconciler passes: the list payload carries no
	// commit or comment timestamps).
	At time.Time
	// WaitingOnHive says the item is waiting on the hive (checks running,
	// verdict pending): it must not stall.
	WaitingOnHive bool
	// TrackIdle keeps Record.AbandonActivityAt for the stale contributor
	// PR idle clock (governor.labels.stage.abandon_after on, contributor
	// PR) and for the person-PR takeover timer (adoption.person_after on
	// for the PR's repository and kind). Off, the field is cleared (and so
	// never written), and the next tracked pass reseeds it from
	// LastActivityAt.
	TrackIdle bool
}

// QuietSince is when the item's current quiet period began: the later of
// entering the stage and the last activity.
func (r Record) QuietSince() time.Time {
	if r.LastActivityAt.After(r.EnteredAt) {
		return r.LastActivityAt
	}
	return r.EnteredAt
}

// QuietFor is how long the item has been quiet at now (0 if unknown).
func (r Record) QuietFor(now time.Time) time.Duration {
	since := r.QuietSince()
	if since.IsZero() || !now.After(since) {
		return 0
	}
	return now.Sub(since)
}

// Hop is one stage entry in a Record's History: the stage entered, where
// it came from (None on the first observation), when and why. It is also
// the record of backward moves now that the stage/regressed label is
// retired.
type Hop struct {
	From   Stage     `json:"from,omitempty"`
	Stage  Stage     `json:"stage"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason,omitempty"`
	// Head is the revision the hop was observed on ("" for issues, and for
	// hops recorded before the field existed). The stall-budget counter
	// (pkg/stallfallback) restarts at a new head, so the reason's cycle
	// count is per revision, not per item.
	Head string `json:"head,omitempty"`
	// Regressed marks a backward hop (IsRegression); it replaces the
	// retired stage/regressed label as the record of the move.
	Regressed bool `json:"regressed,omitempty"`
}

// HistoryLimit bounds Record.History so the store file stays small for an
// item that flaps between stages. The move log (moves.go) keeps every move.
const HistoryLimit = 8

// appendHop appends h to history, dropping the oldest entries past
// HistoryLimit. The result never aliases history's backing array when it
// grows, so a Record copy held by a caller is not mutated.
func appendHop(history []Hop, h Hop) []Hop {
	out := make([]Hop, 0, len(history)+1)
	out = append(out, history...)
	out = append(out, h)
	if len(out) > HistoryLimit {
		out = out[len(out)-HistoryLimit:]
	}
	return out
}

// DCOFor returns the cached commit check for head: total non-merge commits,
// how many are unsigned, and whether the cache is for this head at all.
func (r Record) DCOFor(head string) (total, unsigned int, ok bool) {
	if head == "" || r.DCOHead != head {
		return 0, 0, false
	}
	return r.DCOTotal, r.DCOUnsigned, true
}

// MergeKindFor returns the merge kind a lane named for head, "" for none.
func (r Record) MergeKindFor(head string) string {
	if head == "" || r.MergeKindHead != head {
		return ""
	}
	return r.MergeKind
}

// SetMergeKind records the merge kind a lane named for key's head; "" clears
// it. A missing record is left missing.
func (s *Store) SetMergeKind(key, head, kind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.MergeKindFor(head) == kind {
		return
	}
	r.MergeKind, r.MergeKindHead = kind, head
	s.items[key] = r
	s.dirty = true
}

// DCOSignoffFor returns the cached sign-off attribution split for head: how
// many signed commits are self-signed by an author other than the PR author,
// how many are signed by neither the PR author nor their own author, and
// whether the cache is for this head at all.
func (r Record) DCOSignoffFor(head string) (squashUnsafeOther, mismatched int, ok bool) {
	if head == "" || r.DCOSignoffHead != head {
		return 0, 0, false
	}
	return r.DCOSquashUnsafeOther, r.DCOMismatchedSignoff, true
}

// DCOHiveCommitsFor returns the cached SHAs of the commits on head signed off
// by the hive rather than the PR author (oldest first), whether every other
// commit comes after them, and whether the cache is for this head at all.
func (r Record) DCOHiveCommitsFor(head string) (commits []string, first, ok bool) {
	if head == "" || r.DCOHiveCommitsHead != head {
		return nil, false, false
	}
	return slices.Clone(r.DCOHiveCommits), r.DCOHiveCommitsFirst, true
}

// DCOSplitKnown reports whether the cached commit check for head carries
// the hive/other ownership split of its unsigned commits (false for a
// signed head, a different head, or a record cached before the split).
func (r Record) DCOSplitKnown(head string) bool {
	_, unsigned, ok := r.DCOFor(head)
	return ok && unsigned > 0 && r.DCOUnsignedHive+r.DCOUnsignedOther == unsigned
}

// DCO is the cached verdict for head (DCOUnknown when not cached).
func (r Record) DCO(head string) DCOState {
	total, unsigned, ok := r.DCOFor(head)
	switch {
	case !ok || total == 0:
		return DCOUnknown
	case unsigned > 0:
		return DCONo
	}
	return DCOYes
}

// Regressed reports whether the item carries an unresolved regression.
func (r Record) Regressed() bool { return r.RegressedFrom != None }

// RegressionHop is the backward hop that opened the current regression:
// the latest History entry that fell from RegressedFrom. ok is false when
// the item is not regressed or the hop has aged out of History (the caller
// falls back to RegressedAt and the current stage).
func (r Record) RegressionHop() (hop Hop, ok bool) {
	if !r.Regressed() {
		return Hop{}, false
	}
	for i := len(r.History) - 1; i >= 0; i-- {
		if h := r.History[i]; h.Regressed && h.From == r.RegressedFrom {
			return h, true
		}
	}
	return Hop{}, false
}

// RegressionCommentDue reports whether the regression comment for the
// current regression still needs posting on head: not when it was already
// posted for this regression, nor when one was already posted for the same
// non-empty head SHA in an earlier recover→regress cycle.
func (r Record) RegressionCommentDue(head string) bool {
	if r.RegressionCommented {
		return false
	}
	head = strings.TrimSpace(head)
	return head == "" || !strings.EqualFold(r.RegressionCommentHead, head)
}

// Transition is what Observe reports about one stage update.
type Transition struct {
	Prev, Next Stage
	// Changed is true when the stage differs from the previous record.
	Changed bool
	// Regressed is true when this observation moved the stage backwards
	// (a new regression, which deserves a comment).
	Regressed bool
	// Recovered is true when a prior regression cleared because the stage
	// reached or passed the point it fell from.
	Recovered bool
	// Suppressed is true when the transition dampener refused this stage change.
	Suppressed bool
}

// dampenerMove tracks one stage transition for dampening flaps per (key, head).
type dampenerMove struct {
	from Stage
	to   Stage
	at   time.Time
}

// transitionDampenerWindow is how long stage transitions are remembered by the dampener.
const transitionDampenerWindow = 30 * time.Minute

// transitionDampenerMaxFlaps is the maximum number of transitions allowed between two stages within transitionDampenerWindow.
const transitionDampenerMaxFlaps = 3

// Store is the persisted per-item stage memory. One Store is shared
// process-wide (Shared) because the automerge sweep builds a fresh engine
// per tick.
type Store struct {
	mu    sync.Mutex
	path  string
	now   func() time.Time
	items map[string]Record
	dirty bool
	// moves waits for the next save to go into the move log, movesPruned is
	// when old months were last looked for (moves.go).
	moves       []Move
	movesPruned time.Time
	// seenSaved is each record's LastSeen as last written to (or read
	// from) the file; ObserveProgress dirties the store for a LastSeen-only
	// move once the saved value is LastSeenPersistEvery old.
	seenSaved map[string]time.Time

	// dampener tracks recent stage transitions per (key, head) (#16974).
	// The history is deliberately in-memory only and is not persisted with
	// the Record: the window is a short 30 minutes, so a restart merely
	// resets suppression and at worst allows a few extra flaps (#16978).
	dampenerHead map[string]string
	dampener     map[string][]dampenerMove
}

// NewStore returns an empty in-memory store that persists to path ("" =
// never persists; tests use this).
func NewStore(path string, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{
		path:         path,
		now:          now,
		items:        map[string]Record{},
		seenSaved:    map[string]time.Time{},
		dampenerHead: map[string]string{},
		dampener:     map[string][]dampenerMove{},
	}
}

// markSeenSaved notes the LastSeen the file now holds for every record.
// Keys that have left the store keep their tombstone (see dropTombstone),
// so a peer pod's stale copy of a record this process dropped is not
// adopted back by the next merge. Tombstones live in memory only: they are
// needed for the length of one rollout overlap, not across restarts, and
// they are replaced the moment the key returns. Caller holds s.mu.
func (s *Store) markSeenSaved() {
	seen := make(map[string]time.Time, len(s.items)+len(s.seenSaved))
	for k, at := range s.seenSaved {
		if _, live := s.items[k]; !live {
			seen[k] = at
		}
	}
	for k, r := range s.items {
		seen[k] = r.LastSeen
	}
	s.seenSaved = seen
}

var (
	sharedOnce  sync.Once
	sharedStore *Store
)

// Shared returns the process-wide store backed by StatePath, loading it on
// first use. A missing or unreadable file starts empty, which resets every
// persisted per-item state the record carries — stall and quiet clocks,
// regression/stall/entry comment deduplication, nudge counts and caps,
// adoption and supersession marks, sticky yield flags — not just the stall
// timers; a torn file is usually a sign two pods wrote it at once, which
// Save no longer allows (hivecommons/hive#25959).
func Shared() *Store {
	sharedOnce.Do(func() {
		sharedStore = NewStore(StatePath, nil)
		_ = sharedStore.Load()
	})
	return sharedStore
}

// Key is the store key for repo#number. repo is owner/repo.
func Key(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + fmt.Sprint(number)
}

// Load replaces the in-memory items with the persisted file. A missing
// file is not an error.
func (s *Store) Load() error {
	if s == nil || s.path == "" {
		return nil
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var items map[string]Record
	if err := json.Unmarshal(data, &items); err != nil {
		return fmt.Errorf("decoding %s: %w", s.path, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if items == nil {
		items = map[string]Record{}
	}
	s.items = items
	s.markSeenSaved()
	s.dirty = false
	return nil
}

// Save writes the store if anything changed since the last Save/Load.
//
// The write is safe across a hosted-spoke rolling update
// (hivecommons/hive#25959): a rollout runs two pods over one ReadWriteMany
// /data, so Save first takes a best-effort cross-process lock on the
// store's lock file, then re-reads the file and merges whatever the other
// pod persisted since this process's last write (mergeFromDiskLocked), then
// replaces the file through pkg/atomicfile — a unique temp name, fsync,
// rename and a directory sync, where the old fixed path+".tmp" let two pods
// rename each other's partial write into place and publish torn JSON.
func (s *Store) Save() error {
	if s == nil || s.path == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty {
		return nil
	}
	if unlock := s.lockStore(); unlock != nil {
		defer unlock()
	}
	s.mergeFromDiskLocked()
	data, err := json.MarshalIndent(s.items, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	if err := atomicfile.WriteFile(s.path, data, 0o644); err != nil {
		return err
	}
	s.markSeenSaved()
	s.dirty = false
	s.flushMovesLocked()
	s.dirty = len(s.moves) > 0 // the next save tries again
	return nil
}

// Dirty reports whether anything changed since the last Save or Load.
func (s *Store) Dirty() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dirty
}

// Get returns the record for key.
func (s *Store) Get(key string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	return r, ok
}

// Observe records that key is now in stage for reason and reports the
// transition. A None stage is terminal: the record is dropped and the
// transition carries Prev so the caller can clear labels.
func (s *Store) Observe(key string, stage Stage, reason string) Transition {
	return s.ObserveProgressHead(key, "", stage, reason, false)
}

// ObserveHead is Observe with key's head SHA.
func (s *Store) ObserveHead(key, head string, stage Stage, reason string) Transition {
	return s.ObserveProgressHead(key, head, stage, reason, false)
}

// ObserveProgress is Observe with the caller's knowledge of WHY the stage
// moved. progress reports that whatever took the item to stage was forward
// motion even if the stage number fell — an issue leaving 040 for 010
// because the PR covering it merged and addressed part of it. A fall that
// is progress books no regression and resolves one already open: the work
// landed, so nothing was lost.
func (s *Store) ObserveProgress(key string, stage Stage, reason string, progress bool) Transition {
	return s.ObserveProgressHead(key, "", stage, reason, progress)
}

// ObserveProgressHead is ObserveProgress with key's head SHA. The dampener
// history it consults is in-memory only (see Store.dampener): a process
// restart forgets it, which is acceptable given the 30-minute window.
func (s *Store) ObserveProgressHead(key, head string, stage Stage, reason string, progress bool) Transition {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	prev, had := s.items[key]
	tr := Transition{Prev: prev.Stage, Next: stage}
	if stage == None {
		if had {
			s.forgetStageLocked(key, prev)
			tr.Changed = prev.Stage != None
		}
		return tr
	}
	head = strings.TrimSpace(head)
	if head == "" && had {
		head = strings.TrimSpace(prev.ActivityHead)
	}
	// Per-(repo, number, head) transition dampener (#16974): refuse to move
	// between two stages more than 3 times within 30 minutes without a new
	// head SHA or a human event, log the suppressed transition, and keep the
	// current label. Moves into a repair stage (070/071/072) are never
	// refused: suppressing "CI went red, back to fixing" would leave the
	// record at a stage the merge train reads as ready.
	if had && prev.Stage != None && prev.Stage != stage && head != "" && !AuthorBlocked(stage) {
		if s.isDampenedLocked(key, head, prev.Stage, stage, now) {
			slog.Warn("stage transition suppressed by dampener",
				slog.String("key", key),
				slog.String("head", head),
				slog.String("from", prev.Stage.String()),
				slog.String("to", stage.String()),
				slog.String("reason", reason))
			tr.Next = prev.Stage
			tr.Changed = false
			tr.Suppressed = true
			return tr
		}
	}
	next := prev
	next.Stage = stage
	next.Reason = reason
	next.LastSeen = now
	if !had || prev.Stage != stage {
		next.EnteredAt = now
		next.ReasonChangedAt = now
		next.StallCommented = false
		next.EntryCommented = false
		tr.Changed = true
		next.notePushStageChange(now)
		if had && prev.Stage != None && head != "" {
			s.recordDampenerTransitionLocked(key, head, prev.Stage, stage, now)
		}
	} else if ReasonClass(prev.Reason) != ReasonClass(reason) {
		next.ReasonChangedAt = now
	}
	if had && NativeQueueHandBack(prev, stage) {
		// A queue entry the lane only observed left GitHub's merge queue:
		// the PR is handed back to a person, it did not fall back.
		progress = true
	}
	switch {
	case had && prev.Stage != None && !progress && IsRegression(prev.Stage, stage):
		// Backwards. A second fall while still regressed keeps the ORIGINAL
		// high-water mark so the narration names where the item first fell
		// from.
		if !prev.Regressed() || prev.RegressedFrom.Before(prev.Stage) {
			next.RegressedFrom = prev.Stage
		}
		next.RegressedAt = now
		next.RegressionCommented = false
		tr.Regressed = true
	case prev.Regressed() && (progress || prev.Stage.Before(stage) || !IsRegression(prev.RegressedFrom, stage)):
		// The regression is resolved the moment the item moves ahead: any
		// forward hop, a fall that is progress (the covering PR merged), or
		// a mark that a fall from is no longer counted (records written
		// before the rule changed heal here). A non-regression backward hop
		// (020 → 010 after a 040 → 020 fall, 072 → 070) neither books nor
		// clears. The owner's reading (hivecommons/hive#14570):
		// "regressed" on something that is moving ahead asks a person to
		// act on nothing, so the badge comes off with the first forward
		// step rather than waiting for the climb back to the high-water
		// mark.
		next.RegressedFrom = None
		next.RegressedAt = time.Time{}
		next.RegressionCommented = false
		tr.Recovered = true
	}
	if tr.Changed {
		next.History = appendHop(prev.History, Hop{From: prev.Stage, Stage: stage, At: now, Reason: reason, Head: head, Regressed: tr.Regressed})
		s.noteMoveLocked(Move{Key: key, From: prev.Stage, To: stage, At: now, Reason: reason, Regressed: tr.Regressed})
	}
	if !had || tr.Changed || !recordEqual(next, prev) || now.Sub(s.seenSaved[key]) >= LastSeenPersistEvery {
		s.dirty = true
	}
	s.items[key] = next
	return tr
}

// LastSeenPersistEvery bounds how stale a record's persisted LastSeen may
// be when a pass changes nothing else about it. A pass that re-observes
// the same stage and reason moves LastSeen in memory (the dashboard reads
// the live store, so "last checked" stays exact) but does not by itself
// dirty the store (hivecommons/hive#15729: a soaking PR rewrote the file
// every sweep); once the saved LastSeen is this old the pass writes it so
// Prune stays roughly right across a restart.
const LastSeenPersistEvery = 10 * time.Minute

// recordEqual compares two records field by field, ignoring History (a
// slice that makes Record incomparable with ==, and only changes when the
// stage does) and LastSeen (which moves on every pass and is persisted on
// its own schedule, LastSeenPersistEvery).
func recordEqual(a, b Record) bool {
	a.History, b.History = nil, nil
	a.LastSeen, b.LastSeen = time.Time{}, time.Time{}
	return reflect.DeepEqual(a, b)
}

// ReasonClass is the part of a reason that names what it means: the token
// up to any parenthesised detail, so `contributor-lane:soaking(remaining=12m0s)`
// (the pre-record soak reason) and `contributor-lane:soaking` are one
// class. Two passes whose reasons share a class did not change the note.
func ReasonClass(reason string) string {
	reason = strings.TrimSpace(reason)
	if i := strings.IndexByte(reason, '('); i >= 0 {
		reason = reason[:i]
	}
	return reason
}

// NoteChangedAt is when the record's note — its stage and reason class —
// last changed: ReasonChangedAt when recorded, else EnteredAt.
func (r Record) NoteChangedAt() time.Time {
	if !r.ReasonChangedAt.IsZero() {
		return r.ReasonChangedAt
	}
	return r.EnteredAt
}

// StageSinceAt is when the row's since-time starts: stage entry, or the
// later block lift when the sweep unblocked the item after it entered the
// stage (or before any stage was recorded).
func (r Record) StageSinceAt() time.Time {
	if r.UnblockedAt.After(r.EnteredAt) {
		return r.UnblockedAt
	}
	return r.EnteredAt
}

// NoteUnblocked records that the blocked sweep lifted key's block at now.
// A blocked issue carries no stage record (its stage is None), so a
// stage-less record is created to hold the time; the next ObserveProgress
// keeps UnblockedAt while it stages the issue, and a None observation
// drops the record as usual.
func (s *Store) NoteUnblocked(key string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.items[key]
	r.UnblockedAt = now
	if r.LastSeen.IsZero() {
		r.LastSeen = now
	}
	s.items[key] = r
	s.dirty = true
}

// NoteActivity folds this cycle's activity inputs into key's record and
// reports whether anything a person could have done changed since the last
// observation. The first observation of a record seeds LastActivityAt
// (with a.At when known, else now) so the quiet clock starts at upgrade
// rather than reading a long-idle item as stalled on the first pass.
func (s *Store) NoteActivity(key string, a Activity) (changed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return false
	}
	now := s.now()
	at := a.At
	if at.IsZero() || at.After(now) {
		at = now
	}
	switch {
	case r.LastActivityAt.IsZero():
		changed = true
	case a.Head != "" && a.Head != r.ActivityHead:
		changed = true
	case a.Comments >= 0 && a.Comments > r.ActivityComments:
		changed = true
	case a.Reviews >= 0 && a.Reviews > r.ActivityReviews:
		changed = true
	case a.Digest != r.ActivityDigest:
		changed = true
	}
	if (a.Comments >= 0 && a.Comments > r.ActivityComments) ||
		(a.Reviews >= 0 && a.Reviews > r.ActivityReviews) ||
		(a.Head != "" && r.ActivityHead != "" && a.Head != r.ActivityHead) {
		s.resetDampenerLocked(key)
	}
	if a.TrackIdle {
		r.noteIdleActivity(a, at)
	} else {
		// Not tracked this pass (setting off, or the PR not eligible): the
		// counts below still move, so a push or comment now would never
		// read as a rise later. Drop the anchor; the next tracked pass
		// reseeds it from LastActivityAt, which did see that activity.
		r.AbandonActivityAt = time.Time{}
	}
	if changed && at.After(r.LastActivityAt) {
		r.LastActivityAt = at
	}
	if a.Head != "" && r.ActivityHead != "" && a.Head != r.ActivityHead {
		r.HeadChangedAt = at
		if a.Head == r.LastPushSha && !r.LastPushAt.IsZero() {
			r.HeadChangedAt = r.LastPushAt // the webhook already timed it
		}
		// The enumerate fallback for a push no webhook announced
		// (hivecommons/hive#15784). A head the sweep evaluated and still
		// routed back to the author starts a fresh waiting-on-push state
		// — but it is still the author's answer to the standing ask
		// (hivecommons/hive#16021).
		switch {
		case r.Stage.WaitsOnPush():
			r.noteReworkPush(a.Head, at)
			r.WaitingPushSince = at
			r.LastPushAt, r.LastPushSha = time.Time{}, ""
		case a.Head != r.LastPushSha:
			r.LastPushAt, r.LastPushSha = at, a.Head
		}
	}
	if a.Head != "" && !a.WaitingOnHive && r.Stage.TracksPush() && !r.Stage.WaitsOnPush() && r.Stage != Fixing && r.Stage != AdoptedByHive && strings.EqualFold(a.Head, r.ReworkPushedHead) {
		// The hive evaluated the author's answer and is not waiting on
		// itself any more: the exchange is over, a later ask is a new one.
		r.clearRework()
	}
	if changed {
		r.HiveHeldWarned = false
	}
	if a.Head != "" {
		r.ActivityHead = a.Head
	}
	if a.Comments >= 0 {
		r.ActivityComments = a.Comments + a.OwnComments
	}
	if a.Reviews >= 0 {
		r.ActivityReviews = a.Reviews
	}
	r.ActivityDigest = a.Digest
	r.WaitingOnHive = a.WaitingOnHive
	if !recordEqual(r, s.items[key]) {
		s.dirty = true
	}
	s.items[key] = r
	return changed
}

// LastHeadChange is when the PR's head last changed as far as the record
// knows, zero when no change was ever seen.
func (r Record) LastHeadChange() time.Time {
	out := r.HeadChangedAt
	for _, at := range []time.Time{r.LastPushAt, r.ReworkPushedAt, r.AdoptedHeadAt} {
		if at.After(out) {
			out = at
		}
	}
	return out
}

// notePushStageChange keeps the push-progress fields in step with a stage
// change (hivecommons/hive#15784): entering 071 / 072 starts a fresh
// waiting-on-push state (a push before it is history), leaving them keeps
// the push on record so the row can say "pushed abc1234" while CI and the
// re-review run, and leaving the CI / Review column drops it all.
func (r *Record) notePushStageChange(now time.Time) {
	switch {
	case r.Stage.WaitsOnPush():
		if r.ReworkAskedAt.IsZero() {
			r.ReworkAskedAt = now
		} else if r.LastPushSha != "" && !r.LastPushAt.Before(r.ReworkAskedAt) {
			// Back to the author on the head they pushed for the standing
			// ask: the push is the answer, keep it (hivecommons/hive#16021).
			r.noteReworkPush(r.LastPushSha, r.LastPushAt)
		}
		r.WaitingPushSince = now
		r.LastPushAt, r.LastPushSha = time.Time{}, ""
	case r.Stage.TracksPush():
		r.WaitingPushSince = time.Time{}
	default:
		r.WaitingPushSince = time.Time{}
		r.LastPushAt, r.LastPushSha = time.Time{}, ""
		r.clearRework()
	}
}

// noteReworkPush books head as the author's latest answer to the standing
// 071 / 072 ask (hivecommons/hive#16021). The same head twice keeps the
// first instant; no standing ask, nothing to answer.
func (r *Record) noteReworkPush(head string, at time.Time) {
	head = strings.TrimSpace(head)
	if head == "" || r.ReworkAskedAt.IsZero() || strings.EqualFold(head, r.ReworkPushedHead) {
		return
	}
	if at.IsZero() || at.Before(r.ReworkAskedAt) {
		at = r.ReworkAskedAt
	}
	r.ReworkPushedHead, r.ReworkPushedAt = head, at
}

// clearRework forgets the standing ask and the author's answer to it.
func (r *Record) clearRework() {
	r.ReworkAskedAt, r.ReworkPushedHead, r.ReworkPushedAt = time.Time{}, "", time.Time{}
}

// ReworkPushed reports the author's head pushed after the standing ask,
// with when it landed; ok is false when none is on record.
func (r Record) ReworkPushed() (head string, at time.Time, ok bool) {
	if r.ReworkPushedHead == "" || r.ReworkAskedAt.IsZero() {
		return "", time.Time{}, false
	}
	return r.ReworkPushedHead, r.ReworkPushedAt, true
}

// NotePush records that key's head moved to sha at the given instant, as a
// webhook re-read of a `pull_request` synchronize delivery saw it
// (hivecommons/hive#15784). It reports whether a push was booked: a head the
// store already knows (the enumerate's ActivityHead, or the last push) is
// not one, and nothing is booked for a record whose head was never seen
// — a first read cannot tell a push from the initial head. A zero or
// future instant reads as now. Booking is monotonic: a read whose instant is
// not after the last booked push is an older read landing late, and is
// refused so it cannot move the record's head backward.
func (s *Store) NotePush(key, sha string, at time.Time) bool {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || !r.Stage.TracksPush() {
		return false
	}
	known := r.ActivityHead
	if r.LastPushSha != "" {
		known = r.LastPushSha
	}
	if known == "" || strings.EqualFold(sha, known) {
		return false
	}
	now := s.now()
	if at.IsZero() || at.After(now) {
		at = now
	}
	if r.LastPushSha != "" && !r.LastPushAt.IsZero() && !at.After(r.LastPushAt) {
		return false
	}
	r.LastPushAt, r.LastPushSha = at, sha
	s.items[key] = r
	s.resetDampenerLocked(key)
	s.dirty = true
	return true
}

// NoteTrainEjected records that the merge train ejected an existing
// record's PR at head for why (hivecommons/hive#15825). A zero or future
// instant reads as now.
func (s *Store) NoteTrainEjected(key, head, why string, now time.Time) {
	why = strings.TrimSpace(why)
	if why == "" {
		s.ClearTrainEjected(key)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	at := now
	if clock := s.now(); at.IsZero() || at.After(clock) {
		at = clock
	}
	if r.TrainEjectedWhy == why && r.TrainEjectedHead == head {
		return
	}
	r.TrainEjectedWhy, r.TrainEjectedHead, r.TrainEjectedAt = why, strings.TrimSpace(head), at
	s.items[key] = r
	s.dirty = true
}

// ClearTrainEjected forgets a record's merge-train ejection: the PR rides
// a train again, or merged.
func (s *Store) ClearTrainEjected(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.TrainEjectedWhy == "" && r.TrainEjectedHead == "" && r.TrainEjectedAt.IsZero()) {
		return
	}
	r.TrainEjectedWhy, r.TrainEjectedHead, r.TrainEjectedAt = "", "", time.Time{}
	s.items[key] = r
	s.dirty = true
}

// TrainEjected reports the recorded merge-train ejection.
func (r Record) TrainEjected() (why, head string, at time.Time, ok bool) {
	if r.TrainEjectedWhy == "" {
		return "", "", time.Time{}, false
	}
	return r.TrainEjectedWhy, r.TrainEjectedHead, r.TrainEjectedAt, true
}

// PushedSinceWaiting reports whether a push landed after the current
// waiting-on-push state began: the ball is back with the hive even if the
// sweep has not re-staged the item yet.
func (r Record) PushedSinceWaiting() bool {
	return !r.LastPushAt.IsZero() && !r.LastPushAt.Before(r.WaitingPushSince)
}

// CountOwnComments records that the hive itself posted n comments on key,
// so the next observed comment count does not read as outside activity.
// The credit sits on top of the last count NoteActivity stored, so it must
// be applied after this cycle's NoteActivity (or in a cycle that observes
// no count at all): a NoteActivity that follows it overwrites the credit
// with the pre-comment count and the next fetch reads the hive's own
// comment as a person acting.
func (s *Store) CountOwnComments(key string, n int) {
	if n <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	r.ActivityComments += n
	s.items[key] = r
	s.dirty = true
}

// IsRegression reports whether moving from → to is a backward transition
// worth flagging. A lower number is backward, except leaving a claim (020 is
// a reservation with nothing built behind it), leaving a repair stage
// (fixing, needs-author, returned-to-contributor, adopted-by-hive) for review of the new
// head, which is the repair route itself, not a second regression, and
// leaving the human stages: 045, 085 and 090 are parking stages ("the hive
// cannot act"), not progress, so moving out of them means the picture
// changed, whatever the destination — 090 → 072 is the hive learning the
// head is red, not the author losing ground (hivecommons/hive#12403 carried
// stage/regressed through 090 → 050 → 072 churn that was never a step
// backwards for the author).
//
// IsRegression sees stages only. The one move out of 100 that is not a fall
// for the reason the record carries is NativeQueueHandBack; callers that hold
// the record check it beside this function.
func IsRegression(from, to Stage) bool {
	if !to.Before(from) {
		return false
	}
	if to == Excluded {
		// 005 is the pipeline's door out, not a rung below 010: an issue
		// moves onto it because a person held or blocked it, its remainder
		// was decided for a person, or the issue filter sidelined it. That
		// is a decision about where the issue belongs, not work anyone
		// lost, so no fall onto it is booked, narrated or badge-marked;
		// leaving it (hold lifted, block cleared, filter readmits) is a
		// plain rise.
		return false
	}
	switch from {
	case Claimed:
		// 020 is a reservation, not progress: a claim or start mark with
		// no PR behind it. Releasing it, letting it lapse or the prior-art
		// gate parking the issue (→ 010 / 015 / 017) puts the issue back in
		// the pool exactly as it was before the claim; nothing anyone built
		// was lost, so there is nothing to have regressed from. The
		// scanner's split-out issues wore a red "regressed" badge minutes
		// after being filed because of this edge alone.
		return false
	case PRInProgress:
		// 030 → 020 is the same claim, still held, with the PR-under-way
		// evidence behind it gone quiet for a tick: hivecommons/hive#14525
		// and rationguard#396 flapped 030 ↔ 020 every renewal and wore a
		// red "regressed" badge for it. Nothing enumerated existed at 030
		// (an open PR would be 040), so the holder lost no ground. Losing
		// the claim itself (→ 010 / 015) stays a fall: an agent announced a
		// PR and vanished.
		return to != Claimed
	case CoveredByPR:
		// 040 → 030 is the agent going back to work on the PR that covers
		// the issue (a live claim with the PR under way): the PR is still
		// open, so the issue has not lost ground.
		return to != PRInProgress
	case AdoptedByHive:
		// 074 → 072 is an adoption that was declined (superseder closed
		// unmerged): the PR is handed back, not knocked back.
		if to == ReturnedToContributor || to == NeedsAuthor {
			return false
		}
		return to != ReviewPending && to != Reviewed
	case Fixing, NeedsAuthor, ReturnedToContributor:
		// 070/071/072 are one "someone must fix this head" state split by
		// who owes the fix. Moving between them re-attributes the work
		// (072 → 070 when the hive's own follow-up commit is what broke
		// the squash sign-off gate, 072 → 071 when the author kind is
		// learned late); nothing moved backwards for the author.
		if to == Fixing || to == NeedsAuthor || to == ReturnedToContributor {
			return false
		}
		return to != ReviewPending && to != Reviewed
	case ReadyForHumanMerge, NeedsDecision, IssueNeedsDecision, PossiblyExisting, OpenForDiscussion:
		// Leaving a parking bay (017 included: the author confirmed the
		// gap; 018 too: the proposal / design label came off) is never a
		// step back.
		return false
	case TriageNeeded:
		// 015 → 010 is a maintainer triaging the issue (triage/accepted,
		// hive/verified-open, approved-direction added or needs-triage
		// removed): the only lower stage, and it is progress, not a fall.
		return false
	case MergeQueue:
		// 100 → 095 is a reclassification, not a knock-back: the PR was
		// soaking all along and records written before 095 existed called
		// that merge-queue. Nothing moved backwards for the author.
		return to != PreMergeSoak
	}
	return true
}

// LaneReasonNativeQueueAlreadyQueued starts the lane reason of a PR the
// contributor lane found in GitHub's merge queue at its current head while
// GitHub reported its mergeability unknown (GitHub does not compute it for a
// queued PR). The entry may be a person's: the lane ran none of its gates on
// that pass. The full reason adds the entry's position and state.
const LaneReasonNativeQueueAlreadyQueued = "native-merge-queued: already queued"

// NativeQueueHandBack reports a move out of 100 that hands the PR back to a
// person instead of knocking it back: the record reads 100 only because the
// lane found the PR in GitHub's merge queue (LaneReasonNativeQueueAlreadyQueued),
// the entry has left the queue (a failed merge-group check, or the person
// took it out), and the PR returns to the person's hand-off at 090 or 085.
// Such a move books no regression and posts no regression note. Every other
// move out of 100, the hive's own queue entries included, is unchanged.
func NativeQueueHandBack(prev Record, to Stage) bool {
	return prev.Stage == MergeQueue && strings.HasPrefix(strings.TrimSpace(prev.Reason), LaneReasonNativeQueueAlreadyQueued) &&
		(to == ReadyForHumanMerge || to == NeedsDecision)
}

// MarkRegressionCommented records that the regression comment was posted.
func (s *Store) MarkRegressionCommented(key string) {
	s.MarkRegressionCommentedForHead(key, "")
}

// MarkRegressionCommentedForHead records that the regression comment was
// posted for head, so later regressions on the same head stay silent (see
// RegressionCommentDue). An empty head records the comment only for the
// current regression.
func (s *Store) MarkRegressionCommentedForHead(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	head = strings.TrimSpace(head)
	if r.RegressionCommented && (head == "" || r.RegressionCommentHead == head) {
		return
	}
	r.RegressionCommented = true
	if head != "" {
		r.RegressionCommentHead = head
	}
	s.items[key] = r
	s.dirty = true
}

// MarkEntryCommented records that the entry comment for the current stage
// visit was posted for the given head.
func (s *Store) MarkEntryCommented(key, head string) {
	s.MarkEntryCommentedCause(key, head, "")
}

// MarkEntryCommentedCause is MarkEntryCommented that also remembers which
// cause (EntryCause of the comment's reasons) the comment explained. A new
// head or stage starts the cause list over.
func (s *Store) MarkEntryCommentedCause(key, head, cause string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	sameVisit := r.EntryCommented && r.EntryCommentedHead == head && r.EntryCommentedStage == r.Stage
	if sameVisit && (cause == "" || slices.Contains(r.EntryCommentedCauses, cause)) {
		return
	}
	if r.EntryCommentedHead != head || r.EntryCommentedStage != r.Stage {
		r.EntryCommentedCauses = nil
	}
	r.EntryCommented = true
	r.EntryCommentedHead = head
	r.EntryCommentedStage = r.Stage
	if cause != "" && !slices.Contains(r.EntryCommentedCauses, cause) {
		r.EntryCommentedCauses = append(r.EntryCommentedCauses, cause)
	}
	s.items[key] = r
	s.dirty = true
}

// EntryCause digests an entry comment's reasons (the bullet list, not the
// evidence summary whose soak clock ticks) so two comments that would tell
// the maintainer the same thing compare equal. The lane-rule consequence
// bullet is presentation, not cause: RouteHuman adds it only when the
// observing lane handed off at 085, so a PR two lanes observe alternately
// would otherwise digest the same decision twice on one head
// (hivecommons/hive#16405). It still counts when it is the only bullet.
func EntryCause(reasons []string) string {
	if len(reasons) == 0 {
		return ""
	}
	if kept := slices.DeleteFunc(slices.Clone(reasons), func(r string) bool { return r == decisionConsequenceReason }); len(kept) > 0 {
		reasons = kept
	}
	sum := sha256.Sum256([]byte(strings.Join(reasons, "\n")))
	return hex.EncodeToString(sum[:8])
}

// MarkEntryCommentedDecisionKey records the decision identity of the 085
// entry comment just posted (or found already explained).
func (s *Store) MarkEntryCommentedDecisionKey(key, decisionKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.EntryCommentedDecisionKey == decisionKey {
		return
	}
	r.EntryCommentedDecisionKey = decisionKey
	s.items[key] = r
	s.dirty = true
}

// EntryCommentRepeatsDecision reports whether an 085 entry comment with
// this decision identity was already posted on this PR — on any head: a
// reviewer re-asking the same question on a new head (one that only
// merged the base) is not a new decision (hivecommons/hive#15499).
func (r Record) EntryCommentRepeatsDecision(decisionKey string) bool {
	return decisionKey != "" && r.EntryCommentedStage == NeedsDecision && r.EntryCommentedDecisionKey == decisionKey
}

// EntryCommentExplains reports whether an entry comment already posted for
// this stage on head covered the given cause (EntryCommented itself may be
// reset by a flap through another stage). Records written before
// causes were tracked (empty list) are taken as explained: the cause they
// posted is unknown, and a repost on every parked PR after an upgrade is
// worse than one missed refresh.
func (r Record) EntryCommentExplains(head, cause string) bool {
	if r.EntryCommentedHead != head || r.EntryCommentedStage != r.Stage {
		return false
	}
	return len(r.EntryCommentedCauses) == 0 || cause == "" || slices.Contains(r.EntryCommentedCauses, cause)
}

// MentionDue reports whether the author should be @-mentioned for cause:
// never for an empty cause, otherwise only when it differs from the cause
// of the last mention.
func (r Record) MentionDue(cause string) bool {
	cause = MentionCauseClass(cause)
	return cause != "" && !strings.EqualFold(r.MentionCause, cause)
}

// MentionCauseClass collapses a stage reason to what the author would be
// asked to do about it: "check-failing:unit" and "check-failing:lint" are
// both "CI is red, fix it", so a second red check on a later head is the
// same cause and earns no second @-mention; a conflict after a red check is
// a new one. The class is the reason's kind (ReasonClass, then the part
// before the first ':'), with the "required-" qualifier dropped.
func MentionCauseClass(reason string) string {
	class := ReasonClass(reason)
	if i := strings.IndexByte(class, ':'); i >= 0 {
		class = class[:i]
	}
	return strings.TrimPrefix(strings.TrimSpace(class), "required-")
}

// MarkMentioned records that the author was @-mentioned for cause.
func (s *Store) MarkMentioned(key, cause string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	r.MentionCause = MentionCauseClass(cause)
	s.items[key] = r
	s.dirty = true
}

// MarkStallCommented records that the stall note for this stage visit was posted.
func (s *Store) MarkStallCommented(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.StallCommented {
		return
	}
	r.StallCommented = true
	s.items[key] = r
	s.dirty = true
}

// NoteTriageCleared records that the hive's stage write took the
// reporter-trust awaiting label off key at now. A missing record is left
// missing: the reconciler observes the stage before it writes.
func (s *Store) NoteTriageCleared(key string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.TriageClearedAt.Equal(now) {
		return
	}
	r.TriageClearedAt = now
	s.items[key] = r
	s.dirty = true
}

// MarkTriageClearYielded records that the awaiting label came back on key
// after the hive removed it, so the hive leaves it there from now on. It
// reports whether this call set the mark, so the caller logs the yield
// once.
func (s *Store) MarkTriageClearYielded(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.TriageClearYielded {
		return false
	}
	r.TriageClearYielded = true
	s.items[key] = r
	s.dirty = true
	return true
}

// NoteOpenPRLabelCleared records that the hive's stage write took
// `has-open-pr` off key at now. A missing record is left missing.
func (s *Store) NoteOpenPRLabelCleared(key string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.OpenPRLabelClearedAt.Equal(now) {
		return
	}
	r.OpenPRLabelClearedAt = now
	s.items[key] = r
	s.dirty = true
}

// MarkOpenPRLabelClearYielded records that `has-open-pr` came back on key
// after the hive removed it while no open PR linked the issue. It reports
// whether this call set the mark, so the caller logs the yield once.
func (s *Store) MarkOpenPRLabelClearYielded(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.OpenPRLabelClearYielded {
		return false
	}
	r.OpenPRLabelClearYielded = true
	s.items[key] = r
	s.dirty = true
	return true
}

// ResetOpenPRLabelClear forgets the one removal and any yield on key: a
// linking PR was seen beside `has-open-pr`, so the label is accurate again
// and may come off once more when that PR goes.
func (s *Store) ResetOpenPRLabelClear(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.OpenPRLabelClearedAt.IsZero() && !r.OpenPRLabelClearYielded) {
		return
	}
	r.OpenPRLabelClearedAt = time.Time{}
	r.OpenPRLabelClearYielded = false
	s.items[key] = r
	s.dirty = true
}

// MarkNudged records that nudge number n for head was posted at now. A new
// head restarts the count and the adoption grace; online says whether the
// author's relay was reachable (first nudge decides the grace kind).
func (s *Store) MarkNudged(key, head string, n int, online bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	if r.ReworkAskedAt.IsZero() {
		// Records written before the field existed: the first nudge on
		// record is the ask.
		if r.ReworkAskedAt = r.NudgeStart(); r.ReworkAskedAt.IsZero() {
			r.ReworkAskedAt = now
		}
	}
	if r.NudgeHead != head {
		if r.NudgeHead != "" {
			// A nudge for another head: the author pushed since the last
			// one (hivecommons/hive#16021).
			r.noteReworkPush(head, now)
		}
		r.NudgeCount = 0
		r.FirstNudgeAt = now
		r.NudgeOnline = online
	}
	if r.FirstNudgeAt.IsZero() {
		r.FirstNudgeAt = now
		r.NudgeOnline = online
	}
	r.NudgeHead = head
	if n > r.NudgeCount {
		r.NudgeCount = n
	} else {
		r.NudgeCount++
	}
	r.LastNudgeAt = now
	s.items[key] = r
	s.dirty = true
}

// WithdrawNudge forgets the stage-072 nudges recorded for head: the hand-back
// they announced was withdrawn because the red turned out to be a shared CI
// incident or the base branch's, not the head's (hivecommons/hive#17003). A
// later return to 072 on the same head then posts a fresh first nudge, and
// the stall and adoption graces count from it rather than from the
// withdrawn one. A record whose nudges were for another head is unchanged.
func (s *Store) WithdrawNudge(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.NudgeHead != head {
		return
	}
	r.NudgeHead, r.NudgeCount, r.NudgeOnline = "", 0, false
	r.LastNudgeAt, r.FirstNudgeAt = time.Time{}, time.Time{}
	// The reason class goes too, so a head still red once the incident
	// closes is owed a fresh first nudge rather than a capped repeat.
	r.NudgeReason, r.NudgeReasonCount, r.NudgeReasonAt = "", 0, time.Time{}
	s.items[key] = r
	s.dirty = true
}

// NoteNudgeWithheld records that the nudge comment for head was withheld
// (head "" clears the mark).
func (s *Store) NoteNudgeWithheld(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.NudgeWithheldHead == head {
		return
	}
	r.NudgeWithheldHead = head
	s.items[key] = r
	s.dirty = true
}

// MarkNudgedReason records that nudge number n for reason class reason was
// posted (or the one nudge comment rewritten) at now. A different class
// restarts the count at n; the same class keeps the larger of n and the
// recorded count so a head-only rewrite (n == 0) never resets it.
func (s *Store) MarkNudgedReason(key, reason string, n int, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	reason = NudgeReasonSlug(reason)
	if r.NudgeReason != reason {
		r.NudgeReason = reason
		r.NudgeReasonCount = 0
	}
	if n > r.NudgeReasonCount {
		r.NudgeReasonCount = n
		r.NudgeReasonAt = now
	}
	s.items[key] = r
	s.dirty = true
}

// NudgeReasonSlug is the marker-safe reason class a contributor nudge is
// keyed by: MentionCauseClass (so every red check is one "check-failing"
// ask), lower-cased, with anything outside [a-z0-9._-] folded to '-';
// an empty reason is "unknown". Every CI-failure prefix (required-,
// optional-, plain check-failing) is the one NudgeReasonCIFailure class
// (hivecommons/hive#17328): the lane's prefix flaps between them as checks
// finish, and each flip used to count as a new class. The CI gate's bare
// tokens (BareCIToken) are that class too (hivecommons/hive#22886): with
// the base's required-check set unknown the gate says `check-failure`
// where the lane says `check-failing:<name>`, and every flip between the
// two on one unchanged head was a fresh nudge and a fresh fix-pr dispatch.
// The reviewer's changes-requested verdict is one NudgeReasonChangesRequested
// class whichever stage pass names it (hivecommons/hive#24357): the
// trusted-author pass says `reviewer-verdict:changes_requested` and the
// contributor-lane pass `contributor-lane:changes-requested`, and every
// alternation between the two on one unchanged head was a fresh nudge that
// queued the fix again for a relay that had already given up on it.
func NudgeReasonSlug(reason string) string {
	if IsReviewerChangesRequestedReason(reason) {
		return NudgeReasonChangesRequested
	}
	class := strings.ToLower(MentionCauseClass(reason))
	if class == "optional-check-failing" || BareCIToken(class) {
		class = NudgeReasonCIFailure
	}
	var b strings.Builder
	for _, r := range class {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "unknown"
	}
	return slug
}

// NudgeReasonCIFailure is the NudgeReasonSlug of every CI-failure reason.
const NudgeReasonCIFailure = "check-failing"

// NudgeReasonChangesRequested is the NudgeReasonSlug of the reviewer's
// changes-requested verdict, whichever lane reports it.
const NudgeReasonChangesRequested = "reviewer-changes-requested"

// contributorLaneReasonChangesRequested mirrors
// prstage.ContributorLaneReasonChangesRequested (stagelabels cannot import
// prstage).
const contributorLaneReasonChangesRequested = "contributor-lane:changes-requested"

// IsReviewerChangesRequestedReason reports a lane reason that is the
// reviewer's changes-requested verdict: LaneReasonChangesRequested or the
// contributor lane's spelling of the same verdict. A person's Request
// changes review (`changes-requested`, `human-changes-requested`) is a
// different ask and stays its own class.
func IsReviewerChangesRequestedReason(reason string) bool {
	r := strings.ToLower(ReasonClass(reason))
	return r == LaneReasonChangesRequested || r == contributorLaneReasonChangesRequested
}

// BareCIToken reports a reason (or failing-check entry) that is the CI
// gate's own token for a red check or status ("check-failure",
// "status-error", "check-timed_out") rather than a check's name. The gate
// names no check when the base branch's required-check set is unknown or
// empty (EvaluateCommitCI). "check-pending" is not one: nothing failed.
func BareCIToken(reason string) bool {
	rest, ok := strings.CutPrefix(reason, "check-")
	if !ok {
		rest, ok = strings.CutPrefix(reason, "status-")
	}
	if !ok {
		return false
	}
	switch rest {
	case "failure", "error", "timed_out", "cancelled", "action_required", "startup_failure", "stale":
		return true
	}
	return false
}

// MarkNudgedCIFailure records the CI-failure nudge ledger after a nudge for
// the check-failing class: checks is the failing set the comment now lists
// (stored sorted), head the red head it was seen on, mode the relay
// delivery mode, attempt the count the comment shows, and counted whether
// this nudge started a new cooldown window (a fresh nudge, not a fold into
// the existing comment).
func (s *Store) MarkNudgedCIFailure(key string, checks []string, head, mode string, attempt int, counted bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	sorted := append([]string(nil), checks...)
	slices.Sort(sorted)
	if counted {
		r.NudgeCIAt = now
	}
	r.NudgeCIChecks = sorted
	r.NudgeCIHead = head
	r.NudgeCIAttempts = attempt
	if strings.TrimSpace(mode) != "" {
		r.NudgeMode = mode
	}
	s.items[key] = r
	s.dirty = true
}

// Adoption modes (Record.AdoptMode).
const (
	AdoptModeSupersede = "supersede"
	AdoptModeInPlace   = "in-place"
)

// NudgeStart is when the adoption grace for NudgeHead starts counting:
// FirstNudgeAt, or LastNudgeAt for records written before FirstNudgeAt
// existed (a single nudge recorded only its time). Zero when never nudged.
func (r Record) NudgeStart() time.Time {
	if !r.FirstNudgeAt.IsZero() {
		return r.FirstNudgeAt
	}
	if r.NudgeCount > 0 {
		return r.LastNudgeAt
	}
	return time.Time{}
}

// Adopted reports whether head is the head the hive adopted (stage 074).
func (r Record) Adopted(head string) bool {
	return head != "" && r.AdoptedHead == head
}

// AdoptedInPlace reports whether the hive adopted this PR in place (its fix
// lane owns the PR's own branch) and the adoption is still live. The head is
// not compared: the hive's own pushes move it (see Store.MarkAdoptedHead).
func (r Record) AdoptedInPlace() bool {
	return r.AdoptedHead != "" && r.AdoptMode == AdoptModeInPlace
}

// HivePushedHead reports whether the hive recorded that it pushed head.
func (r Record) HivePushedHead(head string) bool {
	head = strings.TrimSpace(head)
	if head == "" {
		return false
	}
	for _, h := range r.HivePushedHeads {
		if h == head {
			return true
		}
	}
	return false
}

// HasHivePushEvidence reports whether any item in repo has recorded a
// hive-pushed head. It lets the adoption reconciler keep old/first-deploy
// in-place adoptions fail-open until the new attribution evidence exists.
func (s *Store) HasHivePushEvidence(repo string) bool {
	if s == nil {
		return false
	}
	prefix := Key(repo, 0)
	prefix = strings.TrimSuffix(prefix, "#0") + "#"
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, r := range s.items {
		if strings.HasPrefix(key, prefix) && len(r.HivePushedHeads) > 0 {
			return true
		}
	}
	return false
}

// IntentBaseHead is the head whose PR diff a hive push on an in-place
// adoption must keep: the contributor's head at adoption, or AdoptedHead for
// a record written before AdoptedIntentHead existed.
func (r Record) IntentBaseHead() string {
	if r.AdoptedIntentHead != "" {
		return r.AdoptedIntentHead
	}
	return r.AdoptedHead
}

// AdoptionLive reports whether the hive currently owns this PR (stage 074):
// an in-place adoption that was not yielded, or a superseding adoption of
// exactly this head. Adoption is an ownership state, not a CI state — it
// holds across CI going green or a verdict arriving, until the adoption is
// released (ClearAdoption / MarkYielded) or the PR reaches the merge gate
// (Stage.YieldsToAdoption; hivecommons/hive#12736).
func (r Record) AdoptionLive(head string) bool {
	return r.AdoptedInPlace() || r.Adopted(head)
}

// AdoptedHeadSince is when the adopted head last moved: the hive's last
// recorded push under an in-place adoption, else the adoption itself. Zero
// when the record carries no adoption.
func (r Record) AdoptedHeadSince() time.Time {
	if !r.AdoptedHeadAt.IsZero() {
		return r.AdoptedHeadAt
	}
	return r.AdoptedAt
}

// FixerQueueFreshness is how recently the fixer queue must have listed an
// adopted row for it to still count as queued; a queue that stopped listing
// it (CI running, fixer paused or unavailable) stops pausing the dwell.
const FixerQueueFreshness = 30 * time.Minute

// FixerAttemptedSince is when a fixer kick first carried the adopted head,
// or zero when it has not reached it.
func (r Record) FixerAttemptedSince(head string) time.Time {
	if head == "" || r.FixerAttemptedHead != head {
		return time.Time{}
	}
	return r.FixerAttemptedAt
}

// FixerQueuedUnattempted reports whether the fixer queue listed the adopted
// head within FixerQueueFreshness of now and no kick has carried it yet.
func (r Record) FixerQueuedUnattempted(head string, now time.Time) bool {
	if head == "" || r.FixerQueuedHead != head || !r.FixerAttemptedSince(head).IsZero() {
		return false
	}
	return !r.FixerQueuedSeenAt.IsZero() && now.Sub(r.FixerQueuedSeenAt) <= FixerQueueFreshness
}

// MarkFixerQueued notes that the fixer queue lists the live adoption at head
// for pushable work. A different head starts a fresh queue entry.
func (s *Store) MarkFixerQueued(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.AdoptedHead != head {
		return
	}
	if r.FixerQueuedHead != head {
		r.FixerAttemptedHead, r.FixerAttemptedAt = "", time.Time{}
	}
	r.FixerQueuedHead, r.FixerQueuedSeenAt = head, s.now()
	s.items[key] = r
	s.dirty = true
}

// MarkFixerAttempted notes the first fixer kick that carried the live
// adoption at head; later kicks for the same head do not move it.
func (s *Store) MarkFixerAttempted(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.AdoptedHead != head || r.FixerAttemptedHead == head {
		return
	}
	r.FixerAttemptedHead, r.FixerAttemptedAt = head, s.now()
	s.items[key] = r
	s.dirty = true
}

// AdoptionEscalated reports whether the adoption at head is currently a
// person's (stage 085) for sitting past the 074 dwell.
func (r Record) AdoptionEscalated(head string) bool {
	return head != "" && r.AdoptEscalatedHead == head
}

// AdoptionEscalationNoted reports whether an escalation note for reason
// was already posted on head, whether or not the escalation still holds. A
// new reason on the same head is not noted: the maintainer who read the
// first note must learn what holds the PR now, as the 085 entry comment
// does (hivecommons/hive#13139). Records written before reasons were kept
// (a noted head, no reasons) are taken as noted for every reason on that
// head: the reason they posted is unknown — a cleared escalation keeps
// none — and a repost on every parked PR after an upgrade is worse than
// one missed refresh.
func (r Record) AdoptionEscalationNoted(head, reason string) bool {
	if head == "" || r.AdoptEscalationNotedHead != head {
		return false
	}
	return len(r.AdoptEscalationNotedReasons) == 0 || slices.Contains(r.AdoptEscalationNotedReasons, reason)
}

// ForkRehomeRefused reports whether the hive declined to re-home head, a
// fork PR's head, into the base repository.
func (r Record) ForkRehomeRefused(head string) bool {
	return head != "" && r.ForkRehomeRefusedHead == head
}

// MarkForkRehomeRefused records that the hive declined to re-home head.
func (s *Store) MarkForkRehomeRefused(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.ForkRehomeRefusedHead == head {
		return
	}
	r.ForkRehomeRefusedHead = head
	s.items[key] = r
	s.dirty = true
}

// ClearForkRehomeRefused lifts the fork-re-home refusal: the hive has
// stopped declining the head and is taking it over through the ordinary
// supersede path, so the refusal no longer describes what the engine will
// do with it. A failed takeover is then recorded as supersede-failed, the
// same as any other supersede that opened nothing.
func (s *Store) ClearForkRehomeRefused(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.ForkRehomeRefusedHead == "" {
		return
	}
	r.ForkRehomeRefusedHead = ""
	s.items[key] = r
	s.dirty = true
}

// AuthorReplied reports whether the hive held head's automatic adoption
// because the author replied on the PR after the nudge.
func (r Record) AuthorReplied(head string) bool {
	return head != "" && r.AuthorRepliedHead == head
}

// MarkAuthorReplied records that head's automatic adoption was held at now
// because the author replied on the PR after the nudge; changesBy is the
// person whose change request stood on the head ("" when none).
func (s *Store) MarkAuthorReplied(key, head, changesBy string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.AuthorRepliedHead == head {
		return
	}
	r.AuthorRepliedHead, r.AuthorRepliedAt, r.AuthorRepliedChangesBy = head, now, changesBy
	r.AuthorRepliedApprovedBy, r.AuthorRepliedApprovedAt = "", time.Time{}
	s.items[key] = r
	s.dirty = true
}

// MarkAuthorRepliedApproved records by's GitHub approval of the held head,
// submitted at at; a head that is not the held one is left alone.
func (s *Store) MarkAuthorRepliedApproved(key, head, by string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || by == "" || r.AuthorRepliedHead != head || (r.AuthorRepliedApprovedBy == by && r.AuthorRepliedApprovedAt.Equal(at)) {
		return
	}
	r.AuthorRepliedApprovedBy, r.AuthorRepliedApprovedAt = by, at
	s.items[key] = r
	s.dirty = true
}

// ClearAuthorRepliedApproved forgets the GitHub approval recorded on head's
// hold (it was dismissed or is no longer its author's latest review); the
// hold itself stays.
func (s *Store) ClearAuthorRepliedApproved(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.AuthorRepliedHead != head || r.AuthorRepliedApprovedBy == "" {
		return
	}
	r.AuthorRepliedApprovedBy, r.AuthorRepliedApprovedAt = "", time.Time{}
	s.items[key] = r
	s.dirty = true
}

// ClearAuthorReplied ends the author-replied hold recorded on head (the PR
// moved to a head that does not carry it); a hold on another head stays.
func (s *Store) ClearAuthorReplied(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.AuthorRepliedHead != head {
		return
	}
	r.AuthorRepliedHead, r.AuthorRepliedAt, r.AuthorRepliedChangesBy = "", time.Time{}, ""
	r.AuthorRepliedApprovedBy, r.AuthorRepliedApprovedAt = "", time.Time{}
	s.items[key] = r
	s.dirty = true
}

// CarryAuthorReplied moves the author-replied hold (with its time, the
// person whose change request stood and any approval) from head from to
// head to: the caller has checked that to is nothing but the hive's own
// merge of the base branch into from, so the PR's change is the one the
// author replied about and the maintainer answered.
func (s *Store) CarryAuthorReplied(key, from, to string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || from == "" || to == "" || from == to || r.AuthorRepliedHead != from {
		return
	}
	r.AuthorRepliedHead = to
	s.items[key] = r
	s.dirty = true
}

// AuthorReplyChecked reports when the author-reply check last read head's
// comments and review-thread comments, and its reviews, finding no reply;
// ok is false when head was never read that way.
func (r Record) AuthorReplyChecked(head string) (commentsAt, reviewsAt time.Time, ok bool) {
	if head == "" || r.AuthorReplyCheckedHead != head || r.AuthorReplyCheckedAt.IsZero() {
		return time.Time{}, time.Time{}, false
	}
	return r.AuthorReplyCheckedAt, r.AuthorReplyReviewsAt, true
}

// MarkAuthorReplyChecked records a read of head's replies at now that found
// none; reviews says the reviews were read too (otherwise their read time
// is kept). A new head starts a fresh record.
func (s *Store) MarkAuthorReplyChecked(key, head string, now time.Time, reviews bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" {
		return
	}
	if r.AuthorReplyCheckedHead != head {
		r.AuthorReplyCheckedHead, r.AuthorReplyReviewsAt = head, time.Time{}
	}
	r.AuthorReplyCheckedAt = now
	if reviews {
		r.AuthorReplyReviewsAt = now
	}
	s.items[key] = r
	s.dirty = true
}

// AuthorUpdateOwedSince is when head was first sent back to its agent
// author for a branch update the App could not push, or zero when the
// record holds no such note for head.
func (r Record) AuthorUpdateOwedSince(head string) time.Time {
	if head == "" || r.AuthorUpdateOwedHead != head {
		return time.Time{}
	}
	return r.AuthorUpdateOwedAt
}

// NoteAuthorUpdateOwed records that head was sent back to its agent author
// for a branch update the App could not push. The first note for a head
// keeps its time; a new head replaces it.
func (s *Store) NoteAuthorUpdateOwed(key, head string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.AuthorUpdateOwedHead == head {
		return
	}
	r.AuthorUpdateOwedHead, r.AuthorUpdateOwedAt = head, now
	s.items[key] = r
	s.dirty = true
}

// ClearAuthorUpdateOwed drops the owed branch-update clock: the head left
// 072 for that reason, so a later return starts a fresh clock.
func (s *Store) ClearAuthorUpdateOwed(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.AuthorUpdateOwedHead == "" && r.AuthorUpdateOwedAt.IsZero()) {
		return
	}
	r.AuthorUpdateOwedHead, r.AuthorUpdateOwedAt = "", time.Time{}
	s.items[key] = r
	s.dirty = true
}

// DCORepairAttempted reports whether the in-place sign-off rewrite already
// ran for head.
func (r Record) DCORepairAttempted(head string) bool {
	return head != "" && r.DCORepairHead == head
}

// AdoptionRecoveryKey is the "<head>@<base>" pair AdoptRecoveryAttempt stores.
func AdoptionRecoveryKey(head, base string) string { return head + "@" + base }

// AdoptionRecoveryAttempted reports whether the stale-red recovery already
// ran for head against this base tip.
func (r Record) AdoptionRecoveryAttempted(head, base string) bool {
	return head != "" && base != "" && r.AdoptRecoveryAttempt == AdoptionRecoveryKey(head, base)
}

// MergeCommitNoted reports whether the merge-method note was posted for head.
func (r Record) MergeCommitNoted(head string) bool {
	return head != "" && r.MergeCommitNotedHead == head
}

// SignoffAttributionNoted reports whether the 085 sign-off attribution note
// was posted for head.
func (r Record) SignoffAttributionNoted(head string) bool {
	return head != "" && r.SignoffAttributionNotedHead == head
}

// AdoptedHeadClockUnset reports a live in-place adoption whose head clock
// was never stamped: a record written before AdoptedHeadAt existed.
func (r Record) AdoptedHeadClockUnset() bool {
	return r.AdoptedInPlace() && r.AdoptedHeadAt.IsZero()
}

// AdoptionAttemptedNothingOpened reports a supersession that was recorded
// for head but opened no App PR (the push or create failed): the hive owns
// the PR on paper and nothing is working it.
func (r Record) AdoptionAttemptedNothingOpened(head string) bool {
	return r.Adopted(head) && r.AdoptMode == AdoptModeSupersede && r.AdoptedBy == 0
}

// SupersedingCopy reports whether the hive adopted this PR by supersession
// (a copy on hive/adopt-<n>) rather than in place, and the copy's number (0
// while the attempt opened nothing). The original keeps
// stage/074-adopted-by-hive while the copy is worked, but its branch stays
// its author's: the hive's fixes go to the copy. A live in-place adoption
// is never a supersession, whatever an earlier one left behind.
func (r Record) SupersedingCopy() (int, bool) {
	if r.AdoptedInPlace() {
		return 0, false
	}
	switch {
	case r.AdoptedBy > 0:
		return r.AdoptedBy, true
	case r.SupersededBy > 0:
		return r.SupersededBy, true
	case r.AdoptedHead != "" && r.AdoptMode == AdoptModeSupersede:
		return 0, true
	}
	return 0, false
}

// MarkAdoptedInPlace records an in-place adoption of head for reason.
func (s *Store) MarkAdoptedInPlace(key, head, reason string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	r.AdoptedHead, r.AdoptedBy, r.AdoptedAt, r.AdoptCheckedAt = head, 0, now, now
	r.AdoptedIntentHead, r.AdoptedForReview = head, false
	r.AdoptMode, r.AdoptReason = AdoptModeInPlace, reason
	r.AdoptBlockedHead, r.AdoptBlockedBy, r.AdoptBlockedAt = "", "", time.Time{}
	r.AuthorRepliedHead, r.AuthorRepliedAt, r.AuthorRepliedChangesBy = "", time.Time{}, ""
	r.AuthorRepliedApprovedBy, r.AuthorRepliedApprovedAt = "", time.Time{}
	r.AdoptedHeadAt = now
	s.items[key] = r
	s.dirty = true
}

// MarkAdoptedForReview records that the live in-place adoption of head was
// taken for the review swarm's requested changes (Record.AdoptedForReview).
func (s *Store) MarkAdoptedForReview(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || !r.AdoptedInPlace() || r.AdoptedIntentHead != head {
		return
	}
	r.AdoptedForReview = true
	s.items[key] = r
	s.dirty = true
}

// StampAdoptedHeadAt starts the adopted-head clock at now on a live in-place
// adoption of head that has none (hivecommons/hive#13040: a record written
// before AdoptedHeadAt existed, whose AdoptedAt may predate the head by
// days). Reports whether it stamped.
func (s *Store) StampAdoptedHeadAt(key, head string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.AdoptedHead != head || !r.AdoptedHeadClockUnset() {
		return false
	}
	r.AdoptedHeadAt = s.now()
	s.items[key] = r
	s.dirty = true
	return true
}

// MarkAdoptedHead moves a live adoption to a new head the hive itself
// pushed, so the record keeps reading as adopted.
func (s *Store) MarkAdoptedHead(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.AdoptedHead == "" || head == "" {
		return
	}
	if r.AdoptedHead != head {
		r.AdoptedHeadAt = s.now()
	}
	r.AdoptedHead = head
	s.items[key] = r
	s.dirty = true
}

// MarkHivePushedHead records a head that the hive itself pushed to an
// in-place-adopted PR. It is a no-op unless the record is a live in-place
// adoption, so stray push-site calls cannot create ownership.
func (s *Store) MarkHivePushedHead(key, head string) {
	head = strings.TrimSpace(head)
	if head == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || !r.AdoptedInPlace() {
		return
	}
	for _, h := range r.HivePushedHeads {
		if h == head {
			return
		}
	}
	r.HivePushedHeads = append(r.HivePushedHeads, head)
	s.items[key] = r
	s.dirty = true
}

// MarkYielded forgets an in-place adoption because the contributor pushed
// head themselves, remembering the head so the yield note posts once.
func (s *Store) MarkYielded(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	r.AdoptedHead, r.AdoptedBy, r.AdoptedAt, r.AdoptCheckedAt = "", 0, time.Time{}, time.Time{}
	r.AdoptMode, r.AdoptReason, r.AdoptDiffFence = "", "", ""
	r.AdoptedHeadAt, r.AdoptEscalatedHead, r.AdoptEscalatedReason, r.AdoptEscalationNotedHead = time.Time{}, "", "", ""
	r.AdoptEscalationNotedReasons = nil
	r.AdoptDecisionLapseHead, r.AdoptDecisionLapseAt = "", time.Time{}
	r.AdoptRecoveryAttempt, r.AdoptRecoveryCount = "", 0
	r.YieldedHead = head
	s.items[key] = r
	s.dirty = true
}

// MarkAdopted records the stage-074 adoption of head by superseding PR `by`
// (0 = attempted, nothing opened).
func (s *Store) MarkAdopted(key, head string, by int, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	r.AdoptedHead, r.AdoptedBy, r.AdoptedAt, r.AdoptCheckedAt = head, by, now, now
	r.AdoptMode = AdoptModeSupersede
	r.CloseFirstHeld = false
	r.AdoptCopyConflicting = false
	r.AdoptBlockedHead, r.AdoptBlockedBy, r.AdoptBlockedAt = "", "", time.Time{}
	r.AuthorRepliedHead, r.AuthorRepliedAt, r.AuthorRepliedChangesBy = "", time.Time{}, ""
	r.AuthorRepliedApprovedBy, r.AuthorRepliedApprovedAt = "", time.Time{}
	r.AdoptForcedBy, r.AdoptForcedAt = "", time.Time{}
	r.AdoptForcedNote = ""
	r.RerouteTo, r.RerouteBy, r.RerouteAt, r.RerouteReason, r.RerouteHead = "", "", time.Time{}, "", ""
	s.items[key] = r
	s.dirty = true
}

// AdoptBlockedAuthorMaintainer is the AdoptBlockedBy reason for a due
// adoption held under governor.labels.stage.adoption.maintainer_policy: ask.
const AdoptBlockedAuthorMaintainer = "author-is-maintainer"

// AdoptBlockedSelfAuthored is the AdoptBlockedBy reason for a delegated
// supersede of the hive App's own PR: there is no contributor branch to
// re-home, so the request is consumed with one note instead of looping.
const AdoptBlockedSelfAuthored = "self-authored"

// AdoptBlockedHumanClaim is the AdoptBlockedBy reason for a due adoption
// held because an owner or maintainer holds a claim on an issue the PR
// closes (assignee, `/claim` comment, hand-applied hive/claimed-by-human;
// hivecommons/hive#18899). The PR stays the contributor's until the person
// releases the claim, so the hive never opens a copy beside the owner's
// work.
const AdoptBlockedHumanClaim = "human-claim"

// AdoptBlockedForkRehomeRefused names a fork PR the hive declined to adopt
// at its head because it cannot push to the fork's own branch and never
// moves fork code into the base repository. The engine records it as
// ForkRehomeRefusedHead, not AdoptBlockedBy; the tracker reports it as the
// adoption hold, and the engine uses the same word as the
// adoption-stalled suffix when it hands the PR to a person after the 072
// dwell.
const AdoptBlockedForkRehomeRefused = "fork-rehome-refused"

// AdoptBlockedCoveredByOpenPR is the AdoptBlockedBy reason for a contributor
// PR the hive did not adopt because another open PR (a person's or the
// hive's) already covers an issue it closes (hivecommons/hive#18900). The
// hive closes it as a duplicate with a thank-you note; if the close is
// suppressed or fails the block still keeps the adoption off.
const AdoptBlockedCoveredByOpenPR = "covered-by-open-pr"

// AdoptBlockedLegacyApprovedAsIs is an AdoptBlockedBy value an earlier
// release wrote for an approved author-replied head. Nothing writes it now:
// AdoptionBlocked reads it as no hold, and the stage pass clears it when it
// sees it.
const AdoptBlockedLegacyApprovedAsIs = "approved-as-is"

// AdoptBlockedSupersedeConflict is the AdoptBlockedBy reason (and the 07x
// lane reason) for a supersession whose head could not be replayed onto a
// fresh base: the hive copy would open conflicting, so the attempt is
// recorded, the original keeps its lane and one note names the failure.
const AdoptBlockedSupersedeConflict = "supersede-conflict"

// AdoptBlockedTakeoverGuarded is the AdoptBlockedBy reason for a takeover the
// hive asked for by itself and no longer may do when the engine gets to it: a
// security flag, a hold, a new head or the policy came in between
// (hivecommons/hive#28951).
const AdoptBlockedTakeoverGuarded = "takeover-guarded"

// AdoptionRequestConsumed reports whether a delegated adoption request at
// head was settled by a terminal refusal that recorded no adoption: the
// request label clears so the engine does not retry every sweep.
func (r Record) AdoptionRequestConsumed(head string) bool {
	switch r.AdoptionBlocked(head) {
	case AdoptBlockedSelfAuthored, AdoptBlockedSupersedeConflict, AdoptBlockedTakeoverGuarded:
		return true
	}
	return false
}

// NoteAdoptionBlocked records that adoption is due at head but held for
// reason; the first sighting's time is kept while head and reason hold.
func (s *Store) NoteAdoptionBlocked(key, head, reason string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || reason == "" {
		return
	}
	if r.AdoptBlockedHead == head && r.AdoptBlockedBy == reason {
		return
	}
	r.AdoptBlockedHead, r.AdoptBlockedBy, r.AdoptBlockedAt = head, reason, now
	s.items[key] = r
	s.dirty = true
}

// AdoptionOrphanLoopWindow is how soon after one orphan recovery a second
// closed copy counts as a loop: the PR then parks at 085 with
// LaneReasonAdoptionChildClosedTwice instead of a third copy being opened.
const AdoptionOrphanLoopWindow = time.Hour

// LaneReasonAdoptionChildClosedTwice is the 085 reason for an adopted PR
// whose hive copy was closed unmerged twice within AdoptionOrphanLoopWindow:
// something keeps closing the copy and a person must say what.
const LaneReasonAdoptionChildClosedTwice = "adoption-child-closed-twice"

// NoteAdoptionOrphaned records that superseding PR `by` was closed without
// merging while the adoption stood (hivecommons/hive#15052).
func (s *Store) NoteAdoptionOrphaned(key string, by int, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || by <= 0 {
		return
	}
	r.AdoptOrphanedBy, r.AdoptOrphanedAt = by, now
	r.AdoptOrphanCount++
	s.items[key] = r
	s.dirty = true
}

// AdoptionOrphanedWithin reports whether an orphan was recorded less than
// window before now: a second closed copy inside it is a loop.
func (r Record) AdoptionOrphanedWithin(now time.Time, window time.Duration) bool {
	return r.AdoptOrphanCount > 0 && !r.AdoptOrphanedAt.IsZero() && now.Sub(r.AdoptOrphanedAt) < window
}

// AdoptionChildClosedTwice reports the loop-guard park: the adoption stands
// on record, escalated at its head for LaneReasonAdoptionChildClosedTwice.
func (r Record) AdoptionChildClosedTwice() bool {
	return r.AdoptEscalatedReason == LaneReasonAdoptionChildClosedTwice && r.AdoptEscalatedHead != "" && r.AdoptEscalatedHead == r.AdoptedHead
}

// MarkAdoptMarkerScanned records that the PR's comments were read for an
// adoption marker at head.
func (s *Store) MarkAdoptMarkerScanned(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.AdoptMarkerScanHead == head {
		return
	}
	r.AdoptMarkerScanHead = head
	s.items[key] = r
	s.dirty = true
}

// ClearAdoptionBlocked forgets a held adoption (it went ahead, or the
// policy no longer holds it).
func (s *Store) ClearAdoptionBlocked(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.AdoptBlockedHead == "" && r.AdoptBlockedBy == "" {
		return
	}
	r.AdoptBlockedHead, r.AdoptBlockedBy, r.AdoptBlockedAt = "", "", time.Time{}
	s.items[key] = r
	s.dirty = true
}

// AdoptionBlocked reports the reason a due adoption at head is held, or "".
func (r Record) AdoptionBlocked(head string) string {
	if head == "" || r.AdoptBlockedHead != head || r.Adopted(head) || r.AdoptBlockedBy == AdoptBlockedLegacyApprovedAsIs {
		return ""
	}
	return r.AdoptBlockedBy
}

// AdoptBlockedOperatorAdmission is the AdoptBlockedBy reason for a due
// adoption the engine refused because a person admitted the head
// (Record.Admission): their approval said "merge this as-is", so the hive
// does not take the PR over (hivecommons/hive#15136).
const AdoptBlockedOperatorAdmission = "operator-admission"

// AdoptBlockedAuthorPerson is the AdoptBlockedBy reason for an adoption the
// engine refused because a person pushed the PR themselves (author/human,
// or one of this hive's owners): there is no contributor hive to be
// offline, so the hive asks the author instead (hivecommons/hive#15202).
const AdoptBlockedAuthorPerson = "author-is-person"

// AdoptBlockedReleasedToWorkers is the AdoptBlockedBy reason for a due
// adoption of a hive owner's pull request that the owner's own worker opened
// (author kind clanker). Nobody pushed it by hand, so it is not a person's; the
// hive still opens no copy of it, because the shared worker lane carries the
// rework on the pull request itself (hivecommons/hive#26488).
const AdoptBlockedReleasedToWorkers = "released-to-workers"

// AdoptBlockedOwnersPR reports a refusal recorded for a hive owner's or a
// person's pull request: terminal for the request that asked, whichever of the
// two reasons it carries.
func AdoptBlockedOwnersPR(reason string) bool {
	return reason == AdoptBlockedAuthorPerson || reason == AdoptBlockedReleasedToWorkers
}

// AdmittedByOperatorApprovalPrefix prefixes AdmittedBy when the admission
// came from a person's Approve: "operator-approval:octocat".
const AdmittedByOperatorApprovalPrefix = "operator-approval:"

// OperatorApprovalAdmission is the AdmittedBy value for login's Approve.
func OperatorApprovalAdmission(login string) string {
	login = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(login), "@"))
	if login == "" {
		return ""
	}
	return AdmittedByOperatorApprovalPrefix + login
}

// AdmissionLogin returns the person behind an AdmittedBy value ("" when it
// is not an operator approval).
func AdmissionLogin(admittedBy string) string {
	if !strings.HasPrefix(admittedBy, AdmittedByOperatorApprovalPrefix) {
		return ""
	}
	return strings.TrimPrefix(admittedBy, AdmittedByOperatorApprovalPrefix)
}

// NoteAdmission records that `by` admitted head on an existing record
// (hivecommons/hive#15136). It returns true when the record changed.
func (s *Store) NoteAdmission(key, head, by string, now time.Time) bool {
	head, by = strings.TrimSpace(head), strings.TrimSpace(by)
	if head == "" || by == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.AdmittedHead == head && r.AdmittedBy == by) {
		return false
	}
	r.AdmittedHead, r.AdmittedBy, r.AdmittedAt = head, by, now
	s.items[key] = r
	s.resetDampenerLocked(key)
	s.dirty = true
	return true
}

// Admission reports who admitted head ("" when nobody did, or the admission
// is for another head).
func (r Record) Admission(head string) string {
	head = strings.TrimSpace(head)
	if head == "" || r.AdmittedHead != head {
		return ""
	}
	return r.AdmittedBy
}

// NoteAdoptionForced records an operator's "Adopt now" by login at now. The
// pending reroute (if any) is dropped: a forced adoption supersedes it. So
// is a recorded adoption blocker (a person's admission, maintainer policy):
// the forced adoption outranks it, and the tracker must stop saying "not
// adopted" the moment the operator asked.
func (s *Store) NoteAdoptionForced(key, login string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || login == "" {
		return
	}
	r.AdoptForcedBy, r.AdoptForcedAt = login, now
	r.AdoptForcedNote = ""
	r.RerouteTo, r.RerouteBy, r.RerouteAt, r.RerouteReason, r.RerouteHead = "", "", time.Time{}, "", ""
	r.AdoptBlockedHead, r.AdoptBlockedBy, r.AdoptBlockedAt = "", "", time.Time{}
	s.items[key] = r
	s.resetDampenerLocked(key)
	s.dirty = true
}

// ClearAdoptionForced forgets a forced adoption (it was attempted).
func (s *Store) ClearAdoptionForced(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.AdoptForcedBy == "" {
		return
	}
	r.AdoptForcedBy, r.AdoptForcedAt = "", time.Time{}
	r.AdoptForcedNote = ""
	s.items[key] = r
	s.dirty = true
}

// NoteAdoptionForcedInstructions stores the operator's Adopt now comment on a
// pending forced adoption; without one it does nothing.
func (s *Store) NoteAdoptionForcedInstructions(key, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.AdoptForcedBy == "" {
		return
	}
	r.AdoptForcedNote = strings.TrimSpace(text)
	s.items[key] = r
	s.dirty = true
}

// AdoptionForced reports the operator who forced adoption of this PR and
// whether that force is still pending (no attempt recorded yet).
func (r Record) AdoptionForced() (string, bool) {
	return r.AdoptForcedBy, r.AdoptForcedBy != ""
}

// StallActionNeedsHuman is the terminal stall fallback: the item is a
// person's from then on, and no further fallback runs for that reason and
// head.
const StallActionNeedsHuman = "needs-human"

// StallActionNeedsHumanLifted records that the hive lifted its own
// StallActionNeedsHuman after the adjudicator cleared the head. It keeps the
// head's fallback budget spent (StallFallbackFor still matches, so no second
// fallback) and stops the lift from re-running on a stale label view.
const StallActionNeedsHumanLifted = "needs-human-lifted"

// StallFallbackFor reports the fallback already performed for reason's class
// on head, if any. An empty or different recorded head does not match: a new
// revision restarts the stall budget. A record with no head (an issue) is
// matched by reason alone. The per-reason map answers first; a record
// persisted before it existed falls back to the single scalar entry.
func (r Record) StallFallbackFor(reason, head string) (string, bool) {
	head, recorded := strings.TrimSpace(head), strings.TrimSpace(r.StallHead)
	if head != "" && recorded != "" && recorded != head {
		return "", false
	}
	class := ReasonClass(reason)
	if action, ok := r.StallActionsByReason[class]; ok && strings.TrimSpace(action) != "" {
		return action, true
	}
	if strings.TrimSpace(r.StallAction) == "" || ReasonClass(r.StallReason) != class {
		return "", false
	}
	return r.StallAction, true
}

// NoteStallFallback records that action ended a spent stall budget for
// reason's class on head at cycles. It is the ledger pkg/stallfallback reads
// to perform a fallback once per reason and head: the per-reason map keeps
// every reason class that has spent its fallback on the recorded head, while
// the scalar fields describe the latest entry. outcome is the worker
// report's outcome a simple-workflow needs-human park asked about, kept as
// Record.StallOutcome; every other caller passes "".
func (s *Store) NoteStallFallback(key, reason, head, action, outcome string, cycles int, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || strings.TrimSpace(action) == "" {
		return
	}
	head = strings.TrimSpace(head)
	// Copy on write: Store.Get returns Record values whose maps can still
	// share backing storage with the store, so the prior map is never
	// mutated in place. On a head change the map starts empty: a new
	// revision restarts every reason's budget.
	actions := make(map[string]string, len(r.StallActionsByReason)+1)
	if head == strings.TrimSpace(r.StallHead) {
		for class, spent := range r.StallActionsByReason {
			actions[class] = spent
		}
		if prior := strings.TrimSpace(r.StallAction); prior != "" {
			if class := ReasonClass(r.StallReason); class != "" {
				if _, ok := actions[class]; !ok {
					actions[class] = prior
				}
			}
		}
	}
	actions[ReasonClass(reason)] = strings.TrimSpace(action)
	r.StallReason = ReasonClass(reason)
	r.StallHead = head
	r.StallCycles = cycles
	r.StallAction = strings.TrimSpace(action)
	r.StallOutcome = strings.TrimSpace(outcome)
	r.StallAt = now
	r.StallActionsByReason = actions
	s.items[key] = r
	s.dirty = true
}

// NoteReroute records that by rerouted the PR's follow-up work at head to
// login for reason.
func (s *Store) NoteReroute(key, head, login, by, reason string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || login == "" {
		return
	}
	r.RerouteTo, r.RerouteBy, r.RerouteAt, r.RerouteReason, r.RerouteHead = login, by, now, reason, head
	r.ReroutedAt = now
	r.RerouteFallbackAt = time.Time{}
	s.items[key] = r
	s.resetDampenerLocked(key)
	s.dirty = true
}

// ClearReroute ends a reroute (picked up, head moved, adopted, or fallen
// back). fallback stamps RerouteFallbackAt so the row can say the pickup
// window lapsed.
func (s *Store) ClearReroute(key string, fallback bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.RerouteTo == "" {
		return
	}
	r.RerouteTo, r.RerouteBy, r.RerouteAt, r.RerouteReason, r.RerouteHead = "", "", time.Time{}, "", ""
	if fallback {
		r.RerouteFallbackAt = now
	}
	s.items[key] = r
	s.dirty = true
}

// Rerouted reports the clanker login the PR's work at head is currently
// rerouted to, or "" (no reroute, or the head has moved since).
func (r Record) Rerouted(head string) string {
	if r.RerouteTo == "" || (head != "" && r.RerouteHead != "" && r.RerouteHead != head) {
		return ""
	}
	return r.RerouteTo
}

// NoteAdoptReason records why the current adoption happened (the marker's
// reason=<r>) on an existing record.
func (s *Store) NoteAdoptReason(key, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.AdoptReason == reason {
		return
	}
	r.AdoptReason = reason
	s.items[key] = r
	s.dirty = true
}

// MarkAdoptChecked records that the superseding PR was polled at now.
func (s *Store) MarkAdoptChecked(key string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	r.AdoptCheckedAt = now
	s.items[key] = r
	s.dirty = true
}

// MarkAdoptionEscalated records that the adoption at head is a person's
// for reason (stage 085); AdoptionEscalated(head) then holds until
// ClearAdoptionEscalation or the head changes. It does not mark the note:
// MarkAdoptionEscalationNoted does, after the post succeeds, so a note
// GitHub refused is not taken as posted.
func (s *Store) MarkAdoptionEscalated(key, head, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || (r.AdoptEscalatedHead == head && r.AdoptEscalatedReason == reason) {
		return
	}
	r.AdoptEscalatedHead, r.AdoptEscalatedReason = head, reason
	s.items[key] = r
	s.dirty = true
}

// MarkAdoptionEscalationNoted records that the escalation note for reason
// was posted on head. A new head starts the reason list over; a record from
// before reasons were kept already reads as noted for every reason on its
// head and is left alone.
func (s *Store) MarkAdoptionEscalationNoted(key, head, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || reason == "" || r.AdoptionEscalationNoted(head, reason) {
		return
	}
	if r.AdoptEscalationNotedHead != head {
		r.AdoptEscalationNotedHead, r.AdoptEscalationNotedReasons = head, nil
	}
	r.AdoptEscalationNotedReasons = append(slices.Clone(r.AdoptEscalationNotedReasons), reason)
	s.items[key] = r
	s.dirty = true
}

// AdoptionDecisionLapseNoted reports whether the lapse of the decision made
// at decidedAt was already noted on head.
func (r Record) AdoptionDecisionLapseNoted(head string, decidedAt time.Time) bool {
	return head != "" && r.AdoptDecisionLapseHead == head && r.AdoptDecisionLapseAt.Equal(decidedAt)
}

// MarkAdoptionDecisionLapseNoted records that the lapse of the decision made
// at decidedAt was noted on head.
func (s *Store) MarkAdoptionDecisionLapseNoted(key, head string, decidedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || decidedAt.IsZero() || r.AdoptionDecisionLapseNoted(head, decidedAt) {
		return
	}
	r.AdoptDecisionLapseHead, r.AdoptDecisionLapseAt = head, decidedAt
	s.items[key] = r
	s.dirty = true
}

// MarkDCORepair records one in-place sign-off rewrite attempt for head.
// Recorded before the API call, as every adoption path does, so a refused
// rewrite is not retried each sweep.
func (s *Store) MarkDCORepair(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.DCORepairHead == head {
		return
	}
	r.DCORepairHead = head
	s.items[key] = r
	s.dirty = true
}

// MarkAdoptionRecovery records one stale-red recovery attempt for head
// against base (hivecommons/hive#14500). Recorded before the API call, as
// every adoption path does, so a refused call is not retried each sweep.
func (s *Store) MarkAdoptionRecovery(key, head, base string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || base == "" {
		return
	}
	pair := AdoptionRecoveryKey(head, base)
	if r.AdoptRecoveryAttempt == pair {
		return
	}
	r.AdoptRecoveryAttempt = pair
	r.AdoptRecoveryCount++
	s.items[key] = r
	s.dirty = true
}

// MarkMergeCommitNoted records that the merge-method note was posted for head.
func (s *Store) MarkMergeCommitNoted(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.MergeCommitNotedHead == head {
		return
	}
	r.MergeCommitNotedHead = head
	s.items[key] = r
	s.dirty = true
}

// MarkSignoffAttributionNoted records that the 085 sign-off attribution note
// was posted for head.
func (s *Store) MarkSignoffAttributionNoted(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.SignoffAttributionNotedHead == head {
		return
	}
	r.SignoffAttributionNotedHead = head
	s.items[key] = r
	s.dirty = true
}

// ClearAdoptionEscalation releases a stage-085 escalation whose reason no
// longer holds (the blocker cleared), returning the adoption to 074 flow.
// The noted head and reasons are kept so the same head is not noted twice
// for one reason.
func (s *Store) ClearAdoptionEscalation(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.AdoptEscalatedHead == "" && r.AdoptEscalatedReason == "") {
		return
	}
	r.AdoptEscalatedHead, r.AdoptEscalatedReason = "", ""
	s.items[key] = r
	s.dirty = true
}

// ClearAdoption forgets the adoption (the superseding PR closed unmerged).
func (s *Store) ClearAdoption(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	r.AdoptedHead, r.AdoptedBy, r.AdoptedAt, r.AdoptCheckedAt = "", 0, time.Time{}, time.Time{}
	r.AdoptMode, r.AdoptReason, r.AdoptDiffFence = "", "", ""
	r.AdoptedHeadAt, r.AdoptEscalatedHead, r.AdoptEscalatedReason, r.AdoptEscalationNotedHead = time.Time{}, "", "", ""
	r.AdoptEscalationNotedReasons = nil
	r.AdoptDecisionLapseHead, r.AdoptDecisionLapseAt = "", time.Time{}
	r.AdoptRecoveryAttempt, r.AdoptRecoveryCount = "", 0
	r.AdoptOrphanedBy, r.AdoptOrphanedAt, r.AdoptOrphanCount = 0, time.Time{}, 0
	r.SupersededBy, r.SupersededAt, r.SupersededOpen, r.SupersederMergedNotedHead = 0, time.Time{}, false, ""
	r.SupersededClosedFirst, r.AdoptCopyRedHeads, r.AdoptReopenedFrom = false, nil, 0
	r.AdoptCopyConflicting = false
	s.items[key] = r
	s.dirty = true
}

// NoteAdoptCopyConflicting records whether the hive's copy of this
// adoption is conflicting with its base and in the fixer's hands
// (hivecommons/hive#15307). No-op when nothing changes.
func (s *Store) NoteAdoptCopyConflicting(key string, conflicting bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.AdoptCopyConflicting == conflicting {
		return
	}
	r.AdoptCopyConflicting = conflicting
	s.items[key] = r
	s.dirty = true
}

// MarkSuperseded records that superseding PR `by` merged and the original
// was told (hivecommons/hive#14471). open is true when the original could
// not be closed and stays open with the note; the tracker drops it either
// way. Idempotent: a record already superseded by the same PR is unchanged.
func (s *Store) MarkSuperseded(key string, by int, open bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || by <= 0 {
		return
	}
	if r.SupersededBy == by && r.SupersededOpen == open {
		return
	}
	if r.SupersededBy != by {
		r.SupersededAt = now
	}
	r.SupersededBy, r.SupersededOpen = by, open
	r.CloseFirstHeld = false
	s.items[key] = r
	s.dirty = true
}

// MarkReauthored records that the hive re-authored key itself for issue
// after its fixer gave up on head after attempts tries. Idempotent per key.
func (s *Store) MarkReauthored(key string, issue int, head string, attempts int, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || issue <= 0 {
		return
	}
	if r.ReauthorIssue == issue && r.ReauthorHead == head {
		return
	}
	r.ReauthorIssue, r.ReauthorHead, r.ReauthorAttempts, r.ReauthoredAt = issue, head, attempts, now
	s.items[key] = r
	s.dirty = true
}

// MarkReauthorNoted records that the re-author close note was posted.
func (s *Store) MarkReauthorNoted(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.ReauthorNoted {
		return
	}
	r.ReauthorNoted = true
	s.items[key] = r
	s.dirty = true
}

// Reauthored reports whether the hive re-authored this PR itself.
func (r Record) Reauthored() bool {
	return r.ReauthorIssue > 0
}

// ReauthoredFor returns, over the store, the PR the hive already
// re-authored for repo's issue (the record's own number), or 0 when the
// issue has not been re-authored. One automatic re-author per issue.
func (s *Store) ReauthoredFor(repo string, issue int) int {
	if s == nil || issue <= 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	best := 0
	for key, r := range s.items {
		if r.ReauthorIssue != issue {
			continue
		}
		rec, numText, found := strings.Cut(key, "#")
		if !found || !strings.EqualFold(rec, repo) {
			continue
		}
		if n, err := strconv.Atoi(numText); err == nil && n > 0 && (best == 0 || n < best) {
			best = n
		}
	}
	return best
}

// MarkSupersederMergedNoted records that the diverged-head note was posted
// for head, so the next poll of the same head stays silent.
func (s *Store) MarkSupersederMergedNoted(key, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" || r.SupersederMergedNotedHead == head {
		return
	}
	r.SupersederMergedNotedHead = head
	s.items[key] = r
	s.dirty = true
}

// Superseded reports whether the adoption's superseding PR merged and the
// original was told — or, under close-first supersession, the original was
// closed in favour of a copy still in flight: the row is finished whatever
// its labels say.
func (r Record) Superseded() bool {
	return r.SupersededBy > 0
}

// AdoptionReopenWindow is how long after a reopen-on-failure the same
// original is not reopened again (hivecommons/hive#15135): a copy that
// keeps failing must not flip the original closed/open every sweep.
const AdoptionReopenWindow = 24 * time.Hour

// LaneReasonAdoptionCopyFailed is the 085 reason for an original the hive
// reopened because its close-first copy was closed unmerged, stayed red
// across two heads, or could not be pushed: a person must decide.
const LaneReasonAdoptionCopyFailed = "adoption-copy-failed"

// LaneReasonAdoptionFixerReverts is the 085 reason for an in-place adopted
// PR whose hive push undid most of the PR's own change: the net diff against
// the base kept less than half of the lines the PR changed before the push
// (projectbluefin/utah#1091, where the fixer re-added the 25 triage entries
// the PR removed and announced a merge). Fixing CI that way would undo the
// PR, so the author or a maintainer decides. It holds until the head moves.
const LaneReasonAdoptionFixerReverts = "adoption-fixer-reverts-pr"

// MarkSupersededClosedFirst records that the original was closed as soon
// as superseding PR `by` existed (close-first supersession). The copy is
// still polled; see CloseFirstPollDue. open is true when GitHub refused
// the close and the original stays open with the note.
func (s *Store) MarkSupersededClosedFirst(key string, by int, open bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || by <= 0 {
		return
	}
	if r.SupersededBy != by {
		r.SupersededAt = now
	}
	r.SupersededBy, r.SupersededOpen, r.SupersededClosedFirst = by, open, true
	r.CloseFirstHeld = false
	r.AdoptCopyRedHeads = nil
	s.items[key] = r
	s.dirty = true
}

// MarkCloseFirstHeld sets or clears the owed-close flag (CloseFirstHeld).
func (s *Store) MarkCloseFirstHeld(key string, held bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.CloseFirstHeld == held {
		return
	}
	r.CloseFirstHeld = held
	s.items[key] = r
	s.dirty = true
}

// MarkCloseFirstSettled ends the polling of a close-first supersession:
// the copy merged (the record reads as an ordinary finished supersession)
// or the reopen guard left the original closed for a person.
func (s *Store) MarkCloseFirstSettled(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || !r.SupersededClosedFirst {
		return
	}
	r.SupersededClosedFirst, r.AdoptCopyRedHeads = false, nil
	s.items[key] = r
	s.dirty = true
}

// NoteAdoptCopyRedHead records that the copy's required checks were red at
// head and returns how many distinct red heads the copy has shown.
func (s *Store) NoteAdoptCopyRedHead(key, head string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return 0
	}
	head = strings.TrimSpace(head)
	if head == "" {
		return len(r.AdoptCopyRedHeads)
	}
	for _, h := range r.AdoptCopyRedHeads {
		if h == head {
			return len(r.AdoptCopyRedHeads)
		}
	}
	r.AdoptCopyRedHeads = append(r.AdoptCopyRedHeads, head)
	s.items[key] = r
	s.dirty = true
	return len(r.AdoptCopyRedHeads)
}

// MarkAdoptionReopened records that the original was reopened because copy
// `from` failed: the supersession is forgotten, the adoption record stays
// (one attempt per head) and the reopen time starts AdoptionReopenWindow.
// The caller parks the head with MarkAdoptionEscalated.
func (s *Store) MarkAdoptionReopened(key string, from int, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	r.SupersededBy, r.SupersededAt, r.SupersededOpen, r.SupersededClosedFirst = 0, time.Time{}, false, false
	r.AdoptCopyRedHeads = nil
	r.AdoptReopenedAt, r.AdoptReopenedFrom = now, from
	r.AdoptCheckedAt = now
	s.items[key] = r
	s.dirty = true
}

// AdoptionCopyFailed reports whether the record's current copy is the one
// whose failure reopened the original (hivecommons/hive#15135): the copy is
// not polled again and the row reads "copy failed" until a person acts.
func (r Record) AdoptionCopyFailed() bool {
	return r.AdoptedBy > 0 && r.AdoptReopenedFrom == r.AdoptedBy && r.AdoptEscalatedReason == LaneReasonAdoptionCopyFailed
}

// AdoptionReopenedWithin reports whether the original was reopened for a
// failed copy less than window before now.
func (r Record) AdoptionReopenedWithin(now time.Time, window time.Duration) bool {
	return !r.AdoptReopenedAt.IsZero() && now.Sub(r.AdoptReopenedAt) < window
}

// CloseFirstPollDue reports whether a close-first supersession's copy
// should be polled: the original is closed in its favour, the copy has not
// merged, and the last poll is older than interval.
func (r Record) CloseFirstPollDue(now time.Time, interval time.Duration) bool {
	if !r.SupersededClosedFirst || r.AdoptedBy <= 0 || r.SupersededBy != r.AdoptedBy {
		return false
	}
	return r.AdoptCheckedAt.IsZero() || now.Sub(r.AdoptCheckedAt) >= interval
}

// SupersederPollDue reports whether a supersede-mode adoption with a
// superseding PR on record should be polled: not yet superseded, and the
// last poll older than interval.
func (r Record) SupersederPollDue(now time.Time, interval time.Duration) bool {
	if r.AdoptedBy <= 0 || r.AdoptMode != AdoptModeSupersede || r.Superseded() {
		return false
	}
	return r.AdoptCheckedAt.IsZero() || now.Sub(r.AdoptCheckedAt) >= interval
}

// NoteAdoptDiffFence records the diff-fence reason the adopted head tripped
// ("" when the diff read clean) on an existing record.
func (s *Store) NoteAdoptDiffFence(key, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.AdoptDiffFence == reason {
		return
	}
	r.AdoptDiffFence = reason
	s.items[key] = r
	s.dirty = true
}

// NoteForkGuard records the checks fresh evidence showed refusing the PR
// only because it is from a fork, on an existing record.
func (s *Store) NoteForkGuard(key string, checks []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || len(checks) == 0 || slices.Equal(r.ForkGuardChecks, checks) {
		return
	}
	r.ForkGuardChecks = append([]string(nil), checks...)
	s.items[key] = r
	s.dirty = true
}

// SetCoveringPR records (or, with an empty prKey, clears) the covering PR
// of an issue the store knows. A no-op for an unknown key.
func (s *Store) SetCoveringPR(key, prKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.CoveringPR == prKey {
		return
	}
	r.CoveringPR = prKey
	s.items[key] = r
	s.dirty = true
}

// StandingDirectionAt is when the owner direction that still makes this
// issue work was recorded: Record.DirectionAt while no pull request opened
// after it has covered the issue, zero otherwise (no direction, or one
// already answered).
func (r Record) StandingDirectionAt() time.Time {
	if r.DirectionAt.IsZero() || !r.DirectionAt.After(r.DirectionAnsweredAt) {
		return time.Time{}
	}
	return r.DirectionAt
}

// NoteDirection records the owner direction the issue stage sweep read on
// key: at is when it was recorded (zero when the issue carries none), and
// answered says a pull request opened after it covers the issue, which
// spends it. A record is created when key has none, so the direction is
// known before the issue is first staged. An answered direction is never
// un-answered by a later read that no longer sees the covering pull
// request, and a read that carries no direction keeps the answered mark.
// It reports whether the direction standing on key changed.
func (s *Store) NoteDirection(key string, at time.Time, answered bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok && at.IsZero() {
		return false
	}
	before := r.StandingDirectionAt()
	next := r
	next.DirectionAt = at
	if answered && at.After(next.DirectionAnsweredAt) {
		next.DirectionAnsweredAt = at
	}
	if ok && next.DirectionAt.Equal(r.DirectionAt) && next.DirectionAnsweredAt.Equal(r.DirectionAnsweredAt) {
		return false
	}
	if next.LastSeen.IsZero() {
		next.LastSeen = s.now()
	}
	s.items[key] = next
	s.dirty = true
	return !next.StandingDirectionAt().Equal(before)
}

// Forget drops key (closed/merged item), lift record included. The item
// leaving the pipeline is a move like any other, so it is noted before the
// record that holds it is gone (hivecommons/hive#28364).
func (s *Store) Forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.items[key]; ok {
		if r.Stage != None {
			s.noteMoveLocked(Move{Key: key, From: r.Stage, At: s.now(), Reason: r.Reason})
		}
		s.dropTombstone(key, s.now())
		delete(s.items, key)
		s.dirty = true
	}
}

// ForgetStage drops key's stage for an item that is still open but has no
// stage (a blocked issue, or one outside the hive's buckets). Unlike
// Forget it keeps the blocked sweep's lift, so the stage-label pass that
// runs right after an unblock does not reset the row's since-time back to
// creation (hivecommons/hive#15779).
func (s *Store) ForgetStage(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.items[key]; ok {
		s.forgetStageLocked(key, r)
	}
}

// forgetStageLocked is ForgetStage with s.mu held and the record in hand.
func (s *Store) forgetStageLocked(key string, r Record) {
	if r.Stage != None {
		s.noteMoveLocked(Move{Key: key, From: r.Stage, At: s.now(), Reason: r.Reason})
	}
	// The answered-direction mark outlives the stage like the lift does:
	// an issue that derives no stage for a while (likely-done, blocked)
	// must not come back offering a direction that was already worked.
	if r.UnblockedAt.IsZero() && r.BlockerClosedAt.IsZero() && r.DirectionAt.IsZero() && r.DirectionAnsweredAt.IsZero() {
		s.dropTombstone(key, s.now())
		delete(s.items, key)
	} else {
		s.items[key] = Record{UnblockedAt: r.UnblockedAt, BlockerClosedAt: r.BlockerClosedAt, DirectionAt: r.DirectionAt, DirectionAnsweredAt: r.DirectionAnsweredAt, LastSeen: s.now()}
	}
	s.resetDampenerLocked(key)
	delete(s.dampenerHead, key)
	s.dirty = true
}

func (s *Store) isDampenedLocked(key, head string, from, to Stage, now time.Time) bool {
	if s.dampener == nil {
		s.dampener = make(map[string][]dampenerMove)
	}
	if s.dampenerHead == nil {
		s.dampenerHead = make(map[string]string)
	}
	if head != "" {
		if lastHead := s.dampenerHead[key]; lastHead != "" && !strings.EqualFold(lastHead, head) {
			delete(s.dampener, key)
			s.dampenerHead[key] = head
			return false
		}
		s.dampenerHead[key] = head
	}
	history := s.dampener[key]
	if len(history) == 0 {
		return false
	}
	active := history[:0]
	for _, m := range history {
		if now.Sub(m.at) < transitionDampenerWindow {
			active = append(active, m)
		}
	}
	s.dampener[key] = active
	count := 0
	for _, m := range active {
		if (m.from == from && m.to == to) || (m.from == to && m.to == from) {
			count++
		}
	}
	return count >= transitionDampenerMaxFlaps
}

func (s *Store) recordDampenerTransitionLocked(key, head string, from, to Stage, now time.Time) {
	if s.dampener == nil {
		s.dampener = make(map[string][]dampenerMove)
	}
	if s.dampenerHead == nil {
		s.dampenerHead = make(map[string]string)
	}
	if head != "" {
		s.dampenerHead[key] = head
	}
	s.dampener[key] = append(s.dampener[key], dampenerMove{from: from, to: to, at: now})
}

func (s *Store) resetDampenerLocked(key string) {
	if s.dampener != nil {
		delete(s.dampener, key)
	}
}

// Prune drops records not seen for maxAge (closed items the sweep stopped
// listing). Returns how many were dropped. Author-wide trust-promotion
// records (TrustPromotionKey) are per contributor, not per item, and
// dropping one re-announces a promotion, so they outlive maxAge: they are
// dropped only once unseen for trustPromotionRetention (or maxAge if longer).
func (s *Store) Prune(maxAge time.Duration) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	cutoff := now.Add(-maxAge)
	trustCutoff := now.Add(-max(maxAge, trustPromotionRetention))
	n := 0
	for k, r := range s.items {
		c := cutoff
		if strings.HasPrefix(k, trustPromotionKeyPrefix) {
			c = trustCutoff
		}
		if r.LastSeen.Before(c) {
			if r.Stage != None {
				s.noteMoveLocked(Move{Key: k, From: r.Stage, At: r.LastSeen, Reason: r.Reason})
			}
			s.dropTombstone(k, now)
			delete(s.items, k)
			delete(s.dampener, k)
			delete(s.dampenerHead, k)
			n++
		}
	}
	if n > 0 {
		s.dirty = true
	}
	return n
}

// trustPromotionKeyPrefix prefixes the per-author records that remember
// whether the contributor lane announced an author's auto-promotion.
const trustPromotionKeyPrefix = "trust-promoted:"

// trustPromotionRetention bounds how long an unseen trust-promotion record
// is kept before Prune drops it.
const trustPromotionRetention = 180 * 24 * time.Hour

// TrustPromotionKey is the store key for an author's auto-promotion
// record. Promotion is a property of the author in the hive, not of a PR
// (hivecommons/hive#15443), so the key carries the login only.
func TrustPromotionKey(login string) string {
	return trustPromotionKeyPrefix + strings.ToLower(strings.TrimSpace(login))
}

// ClaimTrustPromotionAnnouncement records that login is currently
// auto-promoted and reports whether the caller should post the one
// author-wide announcement: true exactly once per promotion, for the first
// caller after the author gained (or regained) it; false when the comment
// was already posted or another PR of the author claimed it this cycle. The
// claim is taken before the comment is posted so concurrent PRs by the
// author cannot both announce; ReleaseTrustPromotionAnnouncement undoes it
// when the post fails.
func (s *Store) ClaimTrustPromotionAnnouncement(login string) bool {
	if s == nil || strings.TrimSpace(login) == "" {
		return false
	}
	key := TrustPromotionKey(login)
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.items[key]
	claimed := r.TrustAnnouncedAt.IsZero()
	now := s.now()
	if claimed {
		r.TrustAnnouncedAt = now
	}
	r.LastSeen = now
	s.items[key] = r
	s.dirty = true
	return claimed
}

// ReleaseTrustPromotionAnnouncement forgets a claim whose comment did not
// land, so the next PR by the author announces instead.
func (s *Store) ReleaseTrustPromotionAnnouncement(login string) {
	if s == nil {
		return
	}
	key := TrustPromotionKey(login)
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.TrustAnnouncedAt.IsZero() {
		return
	}
	r.TrustAnnouncedAt = time.Time{}
	s.items[key] = r
	s.dirty = true
}

// ClearTrustPromotion forgets the author's promotion (revert or sentinel
// evidence demoted them) so regaining it is announced once more.
func (s *Store) ClearTrustPromotion(login string) {
	if s == nil {
		return
	}
	s.Forget(TrustPromotionKey(login))
}

// TrustPromotionAnnounced reports whether the author's promotion comment
// was posted (dashboard and tests).
func (s *Store) TrustPromotionAnnounced(login string) bool {
	if s == nil {
		return false
	}
	r, ok := s.Get(TrustPromotionKey(login))
	return ok && !r.TrustAnnouncedAt.IsZero()
}

// Keys lists the stored keys, sorted (for tests and the dashboard).
func (s *Store) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.items))
	for k := range s.items {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// NoteAuthor records login as the author of key (hivecommons/hive#12502).
// A no-op for an unknown key or an empty login; the login is lower-cased
// so lookups by GitHub username are case-insensitive like GitHub itself.
func (s *Store) NoteAuthor(key, login string) {
	login = strings.ToLower(strings.TrimSpace(login))
	if login == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.Author == login {
		return
	}
	r.Author = login
	s.items[key] = r
	s.dirty = true
}

// NoteHeadApproval records that login, a trusted merger, approved head on
// an existing record (Record.ApprovedHead). An empty head or login is a
// no-op: a pass that did not read the approval says nothing about it.
func (s *Store) NoteHeadApproval(key, head, login string) {
	head, login = strings.TrimSpace(head), strings.TrimPrefix(strings.TrimSpace(login), "@")
	if head == "" || login == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.ApprovedHead == head && r.ApprovedBy == login) {
		return
	}
	r.ApprovedHead, r.ApprovedBy = head, login
	s.items[key] = r
	s.dirty = true
}

// HeadApprover is the trusted merger recorded as having approved head
// (NoteHeadApproval), or "" when none is recorded for that head.
func (r Record) HeadApprover(head string) string {
	head = strings.TrimSpace(head)
	if head == "" || !strings.EqualFold(r.ApprovedHead, head) {
		return ""
	}
	return r.ApprovedBy
}

// TrustedAuthorMergesMaxAge is how long a TrustedAuthorMergesHead note
// stands without a stage pass renewing it. It matches the automerge
// engine's stageOwnerAbsenceGrace, which bounds the trusted-author lane's
// own note the pass reads.
const TrustedAuthorMergesMaxAge = 30 * time.Minute

// NoteTrustedAuthorMerges records on an existing record whether the stage
// pass at `at` routed head as a requires_human 085 the trusted-author lane
// merges anyway: holdLabel is the label that stops it, "" when the route
// says nothing of the kind (which clears the note).
func (s *Store) NoteTrustedAuthorMerges(key, head, holdLabel string, at time.Time) {
	head, holdLabel = strings.TrimSpace(head), strings.TrimSpace(holdLabel)
	if holdLabel == "" || head == "" {
		head, holdLabel, at = "", "", time.Time{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	same := r.TrustedAuthorMergesHead == head && r.TrustedAuthorHoldLabel == holdLabel
	// A renewal is written at most once a minute: the note only has to
	// outlive TrustedAuthorMergesMaxAge between passes.
	if same && (head == "" || at.Sub(r.TrustedAuthorMergesAt) < time.Minute) {
		return
	}
	r.TrustedAuthorMergesHead, r.TrustedAuthorHoldLabel, r.TrustedAuthorMergesAt = head, holdLabel, at
	s.items[key] = r
	s.dirty = true
}

// TrustedAuthorMergesOn is the label that stops the trusted-author lane's
// merge of head when a stage pass within TrustedAuthorMergesMaxAge of now
// recorded head as a requires_human 085 that lane merges anyway
// (NoteTrustedAuthorMerges), else "".
func (r Record) TrustedAuthorMergesOn(head string, now time.Time) string {
	head = strings.TrimSpace(head)
	if head == "" || !strings.EqualFold(r.TrustedAuthorMergesHead, head) || now.Sub(r.TrustedAuthorMergesAt) > TrustedAuthorMergesMaxAge {
		return ""
	}
	return r.TrustedAuthorHoldLabel
}

// LaneAuthorMaxAge is how long a merge lane's word that it accepts a pull
// request's author stands without a pass renewing it. The lanes evaluate a
// pull request every few minutes.
const LaneAuthorMaxAge = TrustedAuthorMergesMaxAge

// NoteLaneAuthor records on an existing record whether lane accepted the
// author of head at `at`. A refusal clears that lane's own note and leaves
// the other lane's: the pull request merges if either accepts it.
func (s *Store) NoteLaneAuthor(key, head, lane string, accepted bool, at time.Time) {
	head = strings.TrimSpace(head)
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" {
		return
	}
	switch {
	case !accepted && r.LaneAuthorLane != lane:
		return
	case !accepted:
		r.LaneAuthorHead, r.LaneAuthorLane, r.LaneAuthorAt = "", "", time.Time{}
	case r.LaneAcceptsAuthor(head, at) && at.Sub(r.LaneAuthorAt) < time.Minute:
		return // renewed at most once a minute
	default:
		r.LaneAuthorHead, r.LaneAuthorLane, r.LaneAuthorAt = head, lane, at
	}
	s.items[key] = r
	s.dirty = true
}

// LaneAcceptsAuthor reports whether a merge lane accepted the author of head
// within LaneAuthorMaxAge of now.
func (r Record) LaneAcceptsAuthor(head string, now time.Time) bool {
	head = strings.TrimSpace(head)
	return head != "" && strings.EqualFold(r.LaneAuthorHead, head) && now.Sub(r.LaneAuthorAt) <= LaneAuthorMaxAge
}

// MarkEntryCommentedTrustedMerges records whether the 085 entry comment
// just written says the trusted-author lane will still merge the PR.
func (s *Store) MarkEntryCommentedTrustedMerges(key string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.EntryCommentedTrustedMerges == on {
		return
	}
	r.EntryCommentedTrustedMerges = on
	s.items[key] = r
	s.dirty = true
}

// MarkHuman071TrustedMerges records whether the trusted human's 071 note
// just written says the trusted-author lane will still merge the PR. The
// stage pass no longer writes that wording (hivecommons/hive#20750); the
// method stays for records stored with the field.
func (s *Store) MarkHuman071TrustedMerges(key string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.Human071TrustedMerges == on {
		return
	}
	r.Human071TrustedMerges = on
	s.items[key] = r
	s.dirty = true
}

// MarkHuman071NoteRetired records whether the trusted human's 071 note has
// been taken down since it was last written (Record.Human071NoteRetired).
func (s *Store) MarkHuman071NoteRetired(key string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.Human071NoteRetired == on {
		return
	}
	r.Human071NoteRetired = on
	s.items[key] = r
	s.dirty = true
}

// MarkDecisionCommentRetired records whether the 085 entry comment has been
// marked superseded since it was last written (Record.DecisionCommentRetired).
func (s *Store) MarkDecisionCommentRetired(key string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.DecisionCommentRetired == on {
		return
	}
	r.DecisionCommentRetired = on
	s.items[key] = r
	s.dirty = true
}

// VisitedNeedsDecision reports whether the record shows an 085 visit: the last
// entry comment was the 085 one, or the stage history holds an 085 hop.
// Records from before DecisionCommentRetired only have the history.
func (r Record) VisitedNeedsDecision() bool {
	if r.EntryCommentedStage == NeedsDecision {
		return true
	}
	for _, h := range r.History {
		if h.Stage == NeedsDecision {
			return true
		}
	}
	return false
}

// NoteSoak records the soak the lane holds an existing record's head for:
// head must sit unchanged from startedAt for window. A head of "" or a
// window of 0 clears the soak (the PR is not soaking).
func (s *Store) NoteSoak(key, head string, startedAt time.Time, window time.Duration) {
	head = strings.TrimSpace(head)
	if head == "" || window <= 0 {
		s.ClearSoak(key)
		return
	}
	startedAt = startedAt.Truncate(time.Second)
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.SoakHead == head && r.SoakStartedAt.Equal(startedAt) && r.SoakWindowSeconds == int64(window/time.Second)) {
		return
	}
	r.SoakHead, r.SoakStartedAt, r.SoakWindowSeconds = head, startedAt, int64(window/time.Second)
	s.items[key] = r
	s.dirty = true
}

// ClearSoak forgets a record's soak.
func (s *Store) ClearSoak(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.SoakHead == "" && r.SoakStartedAt.IsZero() && r.SoakWindowSeconds == 0) {
		return
	}
	r.SoakHead, r.SoakStartedAt, r.SoakWindowSeconds = "", time.Time{}, 0
	s.items[key] = r
	s.dirty = true
}

// Soak reports the recorded soak: the head, when it started, its window.
// ok is false when none is recorded.
func (r Record) Soak() (head string, startedAt time.Time, window time.Duration, ok bool) {
	if r.SoakHead == "" || r.SoakStartedAt.IsZero() || r.SoakWindowSeconds <= 0 {
		return "", time.Time{}, 0, false
	}
	return r.SoakHead, r.SoakStartedAt, time.Duration(r.SoakWindowSeconds) * time.Second, true
}

// NoteHold records the hold provenance on an existing record; a nil
// provenance clears it (the item is no longer held, or the hold is now
// somebody else's).
func (s *Store) NoteHold(key string, hold *HoldProvenance) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.Hold.Equal(hold) {
		return
	}
	if hold == nil {
		r.Hold = nil
	} else {
		cp := *hold
		r.Hold = &cp
	}
	s.items[key] = r
	s.dirty = true
}

// ClearHold drops the hold provenance from an existing record.
func (s *Store) ClearHold(key string) { s.NoteHold(key, nil) }

// NoteDCO caches the commit check for head on an existing record:
// unsignedHive is the hive's share of the unsigned commits (App bot or a
// hive identity), the rest is recorded as other. hiveIdentity says the split
// was computed with a hive identity configured; an App-only split leaves the
// marker unset so configuring one later triggers the one-time re-read.
func (s *Store) NoteDCO(key, head string, total, unsigned, unsignedHive, squashUnsafeHive int, hiveIdentity bool) {
	if head == "" {
		return
	}
	unsignedHive = max(0, min(unsignedHive, unsigned))
	squashUnsafeHive = max(0, squashUnsafeHive)
	other := unsigned - unsignedHive
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.DCOHead == head && r.DCOTotal == total && r.DCOUnsigned == unsigned && r.DCOUnsignedHive == unsignedHive && r.DCOUnsignedOther == other && r.DCOSquashUnsafeHive == squashUnsafeHive && r.DCOSquashUnsafeKnown && (r.DCOSplitHiveIdentity || !hiveIdentity)) {
		return
	}
	headChanged := r.DCOHead != head
	r.DCOHead, r.DCOTotal, r.DCOUnsigned, r.DCOUnsignedHive, r.DCOUnsignedOther, r.DCOSquashUnsafeHive = head, total, unsigned, unsignedHive, other, squashUnsafeHive
	r.DCOSquashUnsafeKnown = true
	if headChanged || hiveIdentity {
		r.DCOSplitHiveIdentity = hiveIdentity
	}
	s.items[key] = r
	s.dirty = true
}

// NoteDCOSignoff caches the sign-off attribution split for head on an
// existing record (see Record.DCOSignoffHead): squashUnsafeOther commits
// self-signed by an author other than the PR author, mismatched commits
// signed by neither the PR author nor their own author. Written beside
// NoteDCO in the same pass; the head marker keeps a record cached before
// the split existed unknown rather than wrong.
func (s *Store) NoteDCOSignoff(key, head string, squashUnsafeOther, mismatched int) {
	if head == "" {
		return
	}
	squashUnsafeOther, mismatched = max(0, squashUnsafeOther), max(0, mismatched)
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.DCOSignoffHead == head && r.DCOSquashUnsafeOther == squashUnsafeOther && r.DCOMismatchedSignoff == mismatched) {
		return
	}
	r.DCOSignoffHead, r.DCOSquashUnsafeOther, r.DCOMismatchedSignoff = head, squashUnsafeOther, mismatched
	s.items[key] = r
	s.dirty = true
}

// NoteDCOHiveCommits caches the hive-signed commits of head on an existing
// record (see Record.DCOHiveCommitsFor); a head with none clears them.
func (s *Store) NoteDCOHiveCommits(key, head string, commits []string, first bool) {
	if head == "" {
		return
	}
	if len(commits) == 0 {
		head, commits, first = "", nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.DCOHiveCommitsHead == head && r.DCOHiveCommitsFirst == first && slices.Equal(r.DCOHiveCommits, commits)) {
		return
	}
	r.DCOHiveCommitsHead, r.DCOHiveCommits, r.DCOHiveCommitsFirst = head, slices.Clone(commits), first
	s.items[key] = r
	s.dirty = true
}

// NoteFirstCommit caches when the PR's earliest commit was authored on an
// existing record; a zero time (nothing was read this pass) changes nothing.
func (s *Store) NoteFirstCommit(key string, at time.Time) {
	if at.IsZero() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.FirstCommitAt.Equal(at) {
		return
	}
	r.FirstCommitAt = at
	s.items[key] = r
	s.dirty = true
}

// AuthorItem is one stored record with its key, as ByAuthor returns it.
type AuthorItem struct {
	Key    string
	Record Record
}

// ByAuthor returns every record whose Author is login (case-insensitive),
// optionally restricted to stage (None = any stage), sorted by key so the
// dashboard view is stable across polls.
func (s *Store) ByAuthor(login string, stage Stage) []AuthorItem {
	login = strings.ToLower(strings.TrimSpace(login))
	if login == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []AuthorItem
	for k, r := range s.items {
		if r.Author != login || (stage != None && r.Stage != stage) {
			continue
		}
		out = append(out, AuthorItem{Key: k, Record: r})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// ByStage returns every record in the given stage, regardless of author,
// sorted by key so the dashboard view is stable across polls.
func (s *Store) ByStage(stage Stage) []AuthorItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []AuthorItem
	for k, r := range s.items {
		if stage != None && r.Stage != stage {
			continue
		}
		out = append(out, AuthorItem{Key: k, Record: r})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Dwell resolves the stalled threshold for stage: the override for its
// slug when set, else the table default. 0 means never stalled.
func Dwell(stage Stage, overrides map[string]time.Duration) time.Duration {
	if d, ok := overrides[stage.Slug()]; ok {
		return d
	}
	return stage.Dwell()
}

// Stalled reports whether nobody has worked r for its stage's dwell: the
// quiet time (since the later of entering the stage and the last observed
// activity) reached the threshold and the item is not waiting on the hive.
// requireQuiet=false (governor.labels.stage.stalled.require_quiet) measures
// from stage entry alone, the pre-#12534 rule; waiting on the hive still
// never stalls.
func Stalled(r Record, overrides map[string]time.Duration, now time.Time) bool {
	return StalledWith(r, overrides, now, true)
}

// StalledWith is Stalled with the require_quiet policy explicit.
func StalledWith(r Record, overrides map[string]time.Duration, now time.Time, requireQuiet bool) bool {
	if r.Stage == None || r.EnteredAt.IsZero() || r.WaitingOnHive {
		return false
	}
	d := Dwell(r.Stage, overrides)
	if d <= 0 {
		return false
	}
	since := r.EnteredAt
	if requireQuiet {
		since = r.QuietSince()
	}
	return now.Sub(since) >= d
}

// HiveHeld reports whether the item has been quiet past its stage's dwell
// while waiting on the hive. The author is not the holder, so this is not
// a stage/stalled case: it is the hive's own lane (reviewer, CI) that
// needs attention, and the engine surfaces it as a log warning and a
// dashboard count rather than a label on the PR (hivecommons/hive#12534).
func HiveHeld(r Record, overrides map[string]time.Duration, now time.Time) bool {
	if r.Stage == None || r.EnteredAt.IsZero() || !r.WaitingOnHive {
		return false
	}
	d := Dwell(r.Stage, overrides)
	return d > 0 && r.QuietFor(now) >= d
}

// NoteLabelsSuppressed records whether the last stage-label write for key
// was kept off GitHub by the write-back gate, and the gate's reason. A
// missing record is left missing.
func (s *Store) NoteLabelsSuppressed(key string, suppressed bool, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !suppressed {
		reason = ""
	}
	if !ok || r.LabelsSuppressed == suppressed && r.LabelsSuppressedReason == reason {
		return
	}
	r.LabelsSuppressed = suppressed
	r.LabelsSuppressedReason = reason
	s.items[key] = r
	s.dirty = true
}

// MarkHiveHeldWarned records that the hive-held alert was logged for key.
func (s *Store) MarkHiveHeldWarned(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.HiveHeldWarned {
		return
	}
	r.HiveHeldWarned = true
	s.items[key] = r
	s.dirty = true
}

// RegressionComment is the one-line, idempotent comment posted on a
// backward transition: `stage 100-merge-queue → 070-fixing: <reason>`.
func RegressionComment(from, to Stage, reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "state changed"
	}
	return RegressionCommentMarker + "\nstage " + from.String() + " → " + to.String() + ": " + reason
}

// StallComment is the one-line, idempotent note posted when an item stalls
// in a StallNote stage: `stage 080-awaiting-merge-admission: no activity
// for 30m0s: <lane's last skip reason>`.
func StallComment(stage Stage, dwell time.Duration, reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "lane has not evaluated this head"
	}
	body := StallCommentMarker + "\nstage " + stage.String() + ": no activity for " + dwell.String() + ": " + reason
	if stage == PreMergeSoak {
		body += ". " + PreMergeSoakStallNote
	}
	return body
}

// PreMergeSoakStallNote is appended to the stall comment at 095: the dwell
// there is the soak window plus a grace, so overrunning it means the soak
// has elapsed but the lane has not promoted the head to 100 / merged it —
// a lane problem to look into, not something the author can act on.
const PreMergeSoakStallNote = "The soak window should have elapsed but the automerge lane has not promoted this PR to the merge queue; this is likely a lane bug, not something the author can act on"

// StallCommentMarker tags the stall note.
const StallCommentMarker = "<!-- hive:stage-stalled -->"

// RegressionCommentMarker tags the regression comment so a reader (or a
// later dedupe pass) can find it.
const RegressionCommentMarker = "<!-- hive:stage-regressed -->"
