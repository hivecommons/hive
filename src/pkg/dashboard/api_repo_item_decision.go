package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/rebasemerge"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Activity-monitor row decisions (hivecommons/hive#13479 follow-up). The
// stage tracker lists items parked on a person — stage/045-needs-decision on
// an issue, stage/085 on a PR — and the row's "Decide…" menu lets the
// operator answer from the dashboard. Each verb maps onto a path the hive
// already honours for a maintainer on GitHub; none of them merges anything:
//
//   - approve     → on an issue, the same effect as `/hive approve` from a
//     maintainer with write access (Client.RecordOperatorIssueDecision):
//     park labels cleared, approved-direction applied, reply posted. On a
//     PR, the `/lgtm` and `/approve` commands posted as two attributed
//     comments, the approval recorded against the head as the answer to a
//     requires_human verdict, the hive's `needs-human` park and the
//     sentinel alert (label and evidence-bundle findings) released, and the
//     stage re-derived (Client.RecordOperatorPullRequestApprovalWith) — the
//     merge gate decides from there; nothing is reviewed or merged here.
//     The person's approval is the human review a requires_human verdict,
//     a supersession ask or a sentinel alert was waiting for; before this
//     the comments were read by no lane and the row stayed at stage/085
//     (hivecommons/hive#14821, #14822, crux#30).
//   - direction   → `/hive decision <comment>`; the comment is required. On
//     a hive-authored PR it is recorded as a human change request so the
//     author agent is kicked with it (Client.RecordOperatorPullRequestDecision);
//     on a contributor's clanker PR it is recorded the same way and carried
//     to that contributor's hive — the PR goes to 072 returned-to-contributor
//     (hivecommons/hive#15159). A PR a person opened answers 409.
//   - close-superseded / close-wontfix → one comment naming the operator
//     (and, when given, the superseding PR), then a not_planned close (a PR
//     takes the supersession sweep's own labelled close path).
//
// //   - adopt       → on a PR only: the owner's answer to "the author
//
//		maintains this repository; adopt it?" that
//		governor.labels.stage.adoption.maintainer_policy: ask parks a nudged
//		contributor PR with (hivecommons/hive#14524). One attributed comment,
//		then the `adoption/supersede` request label — the same path the
//		owner-delegate's adopt-supersede verdict takes — so the adoption
//		engine's next pass adopts the head (in place or by supersession)
//		exactly as it would a contributor who went offline.
//
//	  - release-queue → on a PR only: the alternative to a forced takeover
//	    (hivecommons/hive#25040). Clears the adoption request (label and
//	    queued Adopt now mark), cancels a pending reroute, and enqueues the
//	    PR as a holder-less fix-queue item any relay, hive lane or person
//	    may pick up (api_repo_item_release_queue.go).
//
// Authorisation is the repo-hold bar (canToggleRepoHold): a verified owner,
// or a signed-in GitHub user with write on the repository — which is exactly
// the permission the un-park sweep checks on a commenter.
const (
	repoItemDecisionApprove         = "approve"
	repoItemDecisionDirection       = "direction"
	repoItemDecisionCloseSuperseded = "close-superseded"
	repoItemDecisionCloseWontFix    = "close-wontfix"
	repoItemDecisionCloseIssue      = "close-issue"
	// close-read closes an advisory issue (triage/advisory, a dedupe
	// checklist) as completed once a maintainer has read it
	// (hivecommons/hive#15381): the row's "Close (read)" action.
	repoItemDecisionCloseRead = "close-read"
	repoItemDecisionAdopt     = "adopt"
	// Merge-gate answers on a PR parked at stage/090-ready-for-human-merge
	// (hivecommons/hive#15078). merge-now merges through the hive's App at
	// once, attributed to the operator; queue-merge records the operator's
	// approval for the hive's auto-merge sweep, which merges it on the next
	// tick once CI is green (soak and the self-merge ban still apply).
	repoItemDecisionMergeNow   = "merge-now"
	repoItemDecisionQueueMerge = "queue-merge"
	// allow-ci approves the workflow runs GitHub holds on the head the row
	// showed (Head, required). It approves and merges nothing.
	repoItemDecisionAllowCI = "allow-ci"
	// re-author is the operator's explicit choice, offered on a 090 PR
	// whose head cannot merge as-is (unsigned commits → DCO), to have the
	// hive re-home the commits on a hive-owned branch and open a
	// superseding PR (hivecommons/hive#15136). It queues the same adoption
	// the Adopt decision does; it is never implied by an Approve.
	repoItemDecisionReauthor = "re-author"
	// model-reply records one of the human-gate replies the repository's
	// bound workflow model declares for the item's current state
	// (hivecommons/hive#17620, RFC phase 4): the verb rides in Reply and is
	// recorded as `/hive <verb>`; the model's mapped label, if any, is
	// applied. Refused on unbound repositories.
	repoItemDecisionModelReply = "model-reply"

	repoItemDecisionMaxBody    = 16 << 10
	repoItemDecisionMaxComment = 4000

	auditRepoItemDecisionApprove    = "repo_item_decision_approve"
	auditRepoItemDecisionDirection  = "repo_item_decision_direction"
	auditRepoItemDecisionModelReply = "repo_item_decision_model_reply"
	auditRepoItemDecisionClose      = "repo_item_decision_close"
	auditRepoItemDecisionAdopt      = "repo_item_decision_adopt"
	auditRepoItemDecisionMerge      = "repo_item_decision_merge"
	auditRepoItemDecisionAllowCI    = "repo_item_decision_allow_ci"
	auditRepoItemDecisionQueue      = "repo_item_decision_queue_merge"

	// repoItemDecisionAdoptMarker opens the attributed note an Adopt
	// decision leaves on the PR.
	repoItemDecisionAdoptMarker = "<!-- hive:adoption-requested"
	adoptRequestLabelColor      = "5319e7"
	adoptRequestLabelDesc       = "Owner-delegate request: adopt now in supersede mode"

	issueStateReasonNotPlanned = "not_planned"
	issueStateReasonCompleted  = "completed"
)

// repoItemDecisionChangeRequests is the store a PR direction is recorded in:
// the process-wide one the un-park sweep and review planner share. A test
// swaps it for an in-memory store.
var repoItemDecisionChangeRequests = func() review.HumanChangeRequestStore { return review.DefaultHumanChangeRequests() }

type repoItemDecisionRequest struct {
	Decision string `json:"decision"`
	Comment  string `json:"comment"`
	// Type is "issue" or "pr"; it picks the close path. Unknown reads as issue.
	Type string `json:"type"`
	// SupersededBy names the pull request that replaces a close-superseded
	// item: "458", "#458", "owner/repo#458" or a GitHub URL. Optional.
	SupersededBy string `json:"superseded_by"`
	// Force with decision "adopt" is the operator's Adopt now: adopt at
	// once, bypassing the author's presence, the grace window and
	// maintainer_policy (api_repo_item_decision_reroute.go).
	Force bool `json:"force,omitempty"`
	// To with decision "reroute" is the target clanker's login, or "any".
	To string `json:"to,omitempty"`
	// Reply with decision "model-reply" is the workflow model's verb.
	Reply string `json:"reply,omitempty"`
	// Issue with decision "release-filed-for-help" on a PR is the issue the
	// PR's filed-for-help park names (api_repo_item_release_filed_for_help.go).
	Issue int `json:"issue,omitempty"`
	// OverrideReason lets an approve / merge-now / queue-merge decision
	// proceed past a writer's open change request (hivecommons/hive#20067).
	// It is honoured only after the dashboard has shown the open change
	// requests, and it is audited with them.
	OverrideReason string `json:"override_reason,omitempty"`
	// OverrideReviewIDs are the change requests the 409 showed. An override
	// covers only those: one posted since answers 409 again.
	OverrideReviewIDs []int64 `json:"override_review_ids,omitempty"`
	// Head with decision "merge-now" is the PR head SHA the row showed when
	// the operator clicked (StageTrackerItem.Head). When set, merge-now refuses
	// a pull request whose head is no longer this one. Optional: "" skips only
	// that comparison. With decision "allow-ci" it is required. With "approve"
	// on a pull request it pins the approval to that revision.
	Head string `json:"head,omitempty"`
	// Bulk with decision "approve" names one press of the Flow panel's
	// Approve button, which covers several items. Such an approval goes
	// through only while the adjudicator recommends it for Head
	// (flowBulkApproval, hivecommons/hive#28692).
	Bulk string `json:"bulk,omitempty"`
	// Chosen is the preview button the operator pressed. The handler does
	// not act on it: recordOperatorAction reads it from the same body for
	// the operator action ledger (operatorActionFromBody). It is declared
	// here because the body is decoded strictly and the dashboard sends it.
	Chosen string `json:"chosen,omitempty"`
}

// repoItemDecisionUnknownFieldPrefix is how encoding/json words the error a
// strict decode returns for a field the request type does not declare.
const repoItemDecisionUnknownFieldPrefix = "json: unknown field "

// decodeRepoItemDecision reads the request strictly: a field the endpoint
// does not know is refused, never dropped. A caller that sent
// `"dry_run": true` expected a rehearsal and got the real action, because
// the field was silently ignored (hivecommons/hive#27304). The returned
// message is for the 400.
func decodeRepoItemDecision(r io.Reader, body *repoItemDecisionRequest) (msg string, ok bool) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	err := dec.Decode(body)
	if err == nil {
		return "", true
	}
	if field, found := strings.CutPrefix(err.Error(), repoItemDecisionUnknownFieldPrefix); found {
		return "unknown field " + field + ": this endpoint acts at once and has no such option, so nothing was done. Known fields: decision, comment, type, superseded_by, force, to, reply, issue, override_reason, override_review_ids, head, bulk, chosen", false
	}
	return "invalid request body: " + err.Error(), false
}

// parseRepoItemSupersededBy resolves a "superseded by" reference the way an
// operator types it, defaulting a bare number to the item's own repo.
func parseRepoItemSupersededBy(raw, defaultRepo string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if i := strings.Index(raw, "://"); i >= 0 {
		rest := raw[i+3:]
		if j := strings.Index(rest, "/"); j >= 0 {
			rest = rest[j+1:]
		}
		rest = strings.TrimSuffix(rest, "/")
		parts := strings.Split(rest, "/")
		if len(parts) == 4 && (parts[2] == "pull" || parts[2] == "issues") {
			raw = parts[0] + "/" + parts[1] + "#" + parts[3]
		} else {
			return "", fmt.Errorf("superseded_by: unrecognised pull request URL")
		}
	}
	repo := defaultRepo
	numStr := strings.TrimPrefix(raw, "#")
	if i := strings.Index(raw, "#"); i > 0 {
		repo = raw[:i]
		numStr = raw[i+1:]
	}
	n, err := strconv.Atoi(strings.TrimSpace(numStr))
	if err != nil || n <= 0 {
		return "", fmt.Errorf("superseded_by: want a pull request number, owner/repo#number or URL")
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("superseded_by: repository must be owner/repo")
	}
	return fmt.Sprintf("%s/%s#%d", owner, name, n), nil
}

// What an approval answers on a base the hive lands with merge trains
// (hivecommons/hive#27720).
const (
	repoItemStatusLandsWithTrain  = "approved-lands-with-merge-train"
	repoItemOutcomeLandsWithTrain = "Approved, lands with the next merge train."
	repoItemNextLandsWithTrain    = "Your approval is recorded. This pull request is in line for a merge train: the hive tests it together with the others that are ready, on a temporary branch, and merges exactly what was tested. If no other one is ready soon, it merges alone. If merge trains are switched off before then, the hive merges it from its ordinary queue."
)

type repoItemDecisionResponse struct {
	OK       bool   `json:"ok"`
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	Decision string `json:"decision"`
	Status   string `json:"status"`
	Label    string `json:"label,omitempty"`
	// Released lists what a PR approval cleared beyond posting the commands:
	// "approval-recorded", "needs-human", "sentinel-label",
	// "sentinel-acknowledged". Stage is the stage label the engine derived
	// on the spot, when it did.
	Released []string `json:"released,omitempty"`
	Stage    string   `json:"stage,omitempty"`
	// Result is the shared row-action outcome for the dashboard's toast.
	Result *RowActionResult `json:"result,omitempty"`
	// Head is the PR head an approve / direction was recorded against.
	Head string `json:"head,omitempty"`
	// AdmittedBy is the trust override an Approve (either variant) wrote
	// on the stage record for Head — "operator-approval:<login>" — so the
	// contributor lane merges the head as-is and the adoption engine
	// leaves the PR alone (hivecommons/hive#15136).
	AdmittedBy string `json:"admitted_by,omitempty"`
	// CommandsSkipped is set when an Approve did not post the `/lgtm` +
	// `/approve` comments: "prow-rejects-bot-commands" on a Prow repo where
	// the hive bot is not an approver, so they would only draw another
	// "NOT APPROVED" (dibs#510). The approval itself is still recorded.
	CommandsSkipped string `json:"commands_skipped,omitempty"`
	// ProwRejected is set when the `/lgtm` + `/approve` were posted and Prow
	// replied that it does not accept them from the hive bot
	// (hivecommons/hive#17475).
	ProwRejected bool `json:"prow_rejected,omitempty"`
	// Rebase is set when an approval landed on a PR that is behind or
	// conflicting with its base: the rebase episode the approval opened
	// (hivecommons/hive#15103), so the row reads "Rebasing · attempt n/2".
	Rebase *StageTrackerRebase `json:"rebase,omitempty"`
}

// admitPullRequestHead records user's Approve as the trust override for
// head on the stage record (hivecommons/hive#15136) and returns the
// admitted_by value written ("" when there is no record to write to —
// the lane then derives the same admission from the recorded approval).
func (s *Server) admitPullRequestHead(repoFull string, number int, head, user string) string {
	by := stagelabels.OperatorApprovalAdmission(user)
	if strings.TrimSpace(head) == "" || by == "" {
		return ""
	}
	store := s.stageStoreOrShared()
	key := stagelabels.Key(repoFull, number)
	store.NoteAdmission(key, head, by, time.Now())
	if rec, ok := store.Get(key); ok && rec.Admission(head) == by {
		return by
	}
	return ""
}

// repoItemApproveFacts is what a PR Approve has to say about itself:
// who approved, what the approval released (repoItemApprovalReleased plus
// "admitted"), the stage label the engine derived on the spot ("" when
// deferred to the sweep), whether the sentinel alert is still open, and
// how long the merge sweep soaks a head before merging.
type repoItemApproveFacts struct {
	User          string
	Released      []string
	Stage         string
	SentinelOpen  bool
	SentinelLabel string
	SoakMinutes   int
	// Prow says the PR is on a Prow-managed repo: the relayed `/approve`
	// came from the hive's account, which is not in OWNERS, so Prow ignores
	// it and the toast must not claim the PR is approved for Prow.
	Prow bool
	// CommandsSkipped: the `/lgtm` + `/approve` comments were not posted
	// because Prow already rejected the hive's commands on this PR
	// (dibs#510); the hive's own approval record is what counts.
	CommandsSkipped bool
	// ProwRejected: the commands were posted and Prow's reply rejected them
	// (hivecommons/hive#17475); later approvals on the PR skip them.
	ProwRejected bool
	// ApprovalLabels: `lgtm` and `approved` are on the pull request, put
	// there by the hive for the approver because Prow does not take its
	// commands — only where the owner has confirmed that mechanism
	// (review.operator_approval_labels.label_write).
	ApprovalLabels bool
	// ApprovalLabelsRefused is why Prow would not take the approver's
	// approval: they are not an OWNERS approver of the changed paths, have
	// no write access, or are the pull request's own author. The approval
	// stands in hive; it changes nothing on GitHub.
	ApprovalLabelsRefused string

	// ToContributor is the contributor whose hive a direction was carried
	// to (a clanker-authored PR, hivecommons/hive#15159); "" when the
	// hive's own author agent takes it.
	ToContributor string
	// HiveFixer says the relay confirmed the hive adopted the contributor's
	// PR in place and owns its branch, so the hive's own fixer takes the
	// direction (PullRequestDecisionEvent.AdoptedInPlace).
	HiveFixer bool
}

// repoItemDecisionResult reads a recorded human decision into the shared
// row-action result.
func repoItemDecisionResult(repoFull string, number int, itemType, decision, comment, supersededBy, label string, released []string) *RowActionResult {
	return repoItemDecisionResultWith(repoFull, number, itemType, decision, comment, supersededBy, label, repoItemApproveFacts{Released: released})
}

func repoItemDecisionResultWith(repoFull string, number int, itemType, decision, comment, supersededBy, label string, facts repoItemApproveFacts) *RowActionResult {
	out := &RowActionResult{Target: rowActionTarget(repoFull, itemType, number)}
	switch decision {
	case repoItemDecisionApprove:
		out.Action = rowActionApproved
		if itemType == "pr" {
			repoItemApproveResult(out, number, facts)
		} else {
			out.Outcome = "`/hive approve` recorded; parking labels lifted, `" + label + "` applied."
			out.Next = "The hive un-parks the issue and carries on; nothing is merged."
		}
	case repoItemDecisionModelReply:
		out.Action = rowActionDirected
		if itemType == "pr" {
			out.Outcome = "Workflow reply recorded as `/hive " + strings.TrimSuffix(strings.TrimSpace(comment), ".") + "` on the pull request."
			out.Next = "The hive applies the label the model maps to this reply, if any, and carries on; nothing is merged."
		} else {
			out.Outcome = "Workflow reply recorded as `/hive " + strings.TrimSuffix(strings.TrimSpace(comment), ".") + "`; parking labels lifted, `" + label + "` applied."
			out.Next = "The hive applies the label the model maps to this reply, if any, and carries on; nothing is merged."
		}
	case repoItemDecisionDirection:
		out.Action = rowActionDirected
		out.Outcome = "Direction recorded as `/hive decision`: " + strings.TrimSuffix(strings.TrimSpace(comment), ".") + "."
		if itemType == "pr" && strings.TrimSpace(facts.ToContributor) != "" {
			out.Next = "Returned to @" + strings.TrimPrefix(strings.TrimSpace(facts.ToContributor), "@") + "'s hive with your direction; the row moves when it pushes a new head."
		} else if itemType == "pr" && facts.HiveFixer {
			out.Next = "The hive adopted this PR, so its own fixer pushes the change; the row moves when the new head lands."
		} else if itemType == "pr" {
			out.Next = "The author agent pushes a new head; the row moves when it lands."
		} else {
			out.Next = "The hive carries on with that direction; nothing is merged."
		}
	case repoItemDecisionCloseSuperseded:
		out.Action = rowActionClosed
		if supersededBy != "" {
			out.Outcome = "Closed as superseded by " + supersededBy + "."
		} else {
			out.Outcome = "Closed as superseded."
		}
		out.Next = "Nothing further to do; the row leaves the tracker on its next refresh."
	case repoItemDecisionCloseWontFix:
		out.Action = rowActionClosed
		out.Outcome = "Closed as won't fix (not planned)."
		out.Next = "Nothing further to do; the row leaves the tracker on its next refresh."
	case repoItemDecisionCloseRead:
		out.Action = rowActionClosed
		out.Outcome = "Closed as read (advisory acknowledged)."
		out.Next = "Nothing further to do; the row leaves the tracker on its next refresh."
	case repoItemDecisionCloseIssue:
		out.Action = rowActionClosed
		out.Outcome = "Issue closed as completed."
		out.Next = "Only this issue was closed; linked pull requests and other issues are unchanged."
	case repoItemDecisionAdopt:
		out.Action = rowActionAdopted
		out.Outcome = "Adoption queued: `" + label + "` applied."
		out.Next = "The hive opens its own PR carrying the author's commits and sign-off on its next cycle; the original is closed as superseded."
	case repoItemDecisionReauthor:
		out.Action = rowActionAdopted
		out.Outcome = "Re-authoring queued: `" + label + "` applied."
		out.Next = "The hive re-homes the commits on a hive-owned, signed-off branch and opens a superseding PR on its next cycle; this PR is closed when that one merges. Nothing is merged as-is."
	case repoItemDecisionReleaseQueue:
		out.Action = rowActionReleasedToQueue
		out.Outcome = "Released to the fix queue (unclaimed): any relay, hive lane or person may pick it up."
		out.Next = "The adoption request and any claim are cleared and the PR stays its author's; the next free lane takes the fix, or the author can push a head themselves and the queue yields it back. This row then says who took it and how that run ended."
	case repoItemDecisionMergeNow:
		out.Action = rowActionMerged
		out.Outcome = "Merged into `" + label + "` now via hive's identity, attributed to you."
		out.Next = "Nothing further to do; the row leaves the tracker on its next refresh."
	case repoItemDecisionQueueMerge:
		out.Action = rowActionQueued
		out.Outcome = "Your approval is recorded; `" + label + "` applied."
		out.Next = "Hive merges it on its next merge pass once CI is green and the head has soaked."
	}
	return out
}

// repoItemDirectionStatusRecorded is the response status of a direction
// recorded on an issue that was not parked: no park lifted, so it is not
// "unparked". repoItemModelReplyStatusRecorded is the same for a workflow
// model reply recorded on a pull request: a PR is not a parked issue, so
// the reply is recorded where the item sits and nothing was un-parked.
const (
	repoItemDirectionStatusRecorded  = "direction-recorded"
	repoItemModelReplyStatusRecorded = "model-reply-recorded"
)

// handleUnparkedIssueDirection records a direction on an open issue that
// carries no parking label (github.Client.RecordOperatorIssueDirection). The
// caller has already authorised the request exactly as for a parked issue.
// A direction the hive will not act on (the issue is closed, or on hold) is
// answered 200 with status "refused" and the reason as the row result, which
// the toast shows and the operator-action ledger books as a failure rather
// than a no-op.
func (s *Server) handleUnparkedIssueDirection(ctx context.Context, w http.ResponseWriter, repoFull string, number int, user, comment string) {
	event, err := s.deps.GHClient.RecordOperatorIssueDirection(ctx, repoFull, number, user, comment)
	var held *ghpkg.DirectionHeldError
	switch {
	case errors.As(err, &held):
		s.respondIssueDirectionRefused(w, repoFull, number,
			"the issue is on hold (`"+held.Label+"`), and a hold keeps it out of every lane",
			"Release the hold, then give the direction again.")
		return
	case errors.Is(err, ghpkg.ErrDirectionIssueClosed):
		s.respondIssueDirectionRefused(w, repoFull, number,
			"the issue is closed, so no agent will work it",
			"Reopen the issue, then give the direction again.")
		return
	case err != nil:
		// Includes an issue parked between the two reads (ErrIssueParked):
		// the error says so, and giving the direction again answers the
		// park. A 5xx is a failure on the ledger, not a no-op.
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	s.audit.LogRecord(user, auditRepoItemDecisionDirection, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "decision", event.Decision, "parked", "false"), "", repoFull, number)
	result := repoItemDecisionResult(repoFull, number, rowActionTargetIssue, repoItemDecisionDirection, comment, "", ghpkg.HumanAckLabel, nil)
	result.Outcome += " The issue was not parked, so no parking label came off; `" + ghpkg.HumanAckLabel + "` is applied."
	result.Next = "The hive offers the issue to an agent with your direction until a pull request opened after it covers the issue; nothing is merged."
	jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionDirection, Status: repoItemDirectionStatusRecorded, Label: ghpkg.HumanAckLabel, Result: result})
}

// respondIssueDirectionRefused answers a direction the hive did not record:
// HTTP 200 with status "refused", like every other row action the hive
// declines, so the person who typed it reads why.
func (s *Server) respondIssueDirectionRefused(w http.ResponseWriter, repoFull string, number int, why, next string) {
	jsonStatusResponse(w, http.StatusOK, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionDirection, Status: rowActionRefused,
		Result: &RowActionResult{Action: rowActionRefused, Target: rowActionTarget(repoFull, rowActionTargetIssue, number),
			Outcome: "Direction not recorded: " + why + ".", Next: next}})
}

// repoWritesPaused reports whether repoFull is operator-paused, with the
// pause's provenance in words: the write-back gate's view when the gate is
// installed, else the config's own record.
func (s *Server) repoWritesPaused(repoFull string) (string, bool) {
	if g := s.writebackGateRef(); g != nil {
		if info, paused := g.RepoPaused(repoFull); paused {
			return writeback.RepoPausedDetail(repoFull, info), true
		}
	}
	if s.deps == nil || s.deps.Config == nil {
		return "", false
	}
	rp, paused := s.deps.Config.RepoPauseFor(repoFull)
	if !paused {
		return "", false
	}
	return writeback.RepoPausedDetail(repoFull, writeback.RepoPauseInfo{By: rp.By, Reason: rp.Reason}), true
}

// repoItemCloseRefusedResult is the row result for a close the hive would
// not write: Outcome is the one line the toast and the badge show.
func repoItemCloseRefusedResult(repoFull string, number int, itemType, detail string) *RowActionResult {
	return &RowActionResult{Action: rowActionRefused, Target: rowActionTarget(repoFull, itemType, number),
		Outcome: "Close refused: repo paused — " + detail + ".",
		Next:    "Resume the repository to let the dashboard close it, or close it on GitHub yourself."}
}

func renderRepoItemDecisionCloseComment(verb, user, comment, supersededBy string) string {
	by := "an operator"
	if strings.TrimSpace(user) != "" {
		by = "@" + strings.TrimSpace(user)
	}
	if supersededBy != "" {
		verb += " by " + supersededBy
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Closed as %s by %s from the Hive dashboard.", verb, by)
	if c := strings.TrimSpace(comment); c != "" {
		fmt.Fprintf(&b, "\n\n%s", c)
	}
	return b.String()
}

func (s *Server) handleRepoItemDecision(w http.ResponseWriter, r *http.Request) {
	owner, repoName, number, ok := s.parseRepoItemPath(w, r)
	if !ok {
		return
	}
	allowed, status, msg := s.canToggleRepoHold(r, owner, repoName)
	if !allowed {
		jsonError(w, msg, status)
		return
	}
	user := strings.TrimSpace(r.Header.Get("X-Hive-User"))
	if user == "" {
		jsonError(w, "GitHub user session required to record a decision", http.StatusUnauthorized)
		return
	}
	if s.deps == nil || s.deps.GHClient == nil {
		jsonError(w, "GitHub client not configured", http.StatusServiceUnavailable)
		return
	}
	var body repoItemDecisionRequest
	if msg, ok := decodeRepoItemDecision(http.MaxBytesReader(w, r.Body, repoItemDecisionMaxBody), &body); !ok {
		jsonError(w, msg, http.StatusBadRequest)
		return
	}
	decision := strings.ToLower(strings.TrimSpace(body.Decision))
	comment := strings.TrimSpace(body.Comment)
	if len(comment) > repoItemDecisionMaxComment {
		jsonError(w, fmt.Sprintf("comment exceeds %d characters", repoItemDecisionMaxComment), http.StatusBadRequest)
		return
	}
	itemType := strings.ToLower(strings.TrimSpace(body.Type))
	if itemType != "pr" {
		itemType = "issue"
	}
	repoFull := owner + "/" + repoName
	ctx := context.Background()
	if s.deps.Ctx != nil {
		ctx = s.deps.Ctx
	}
	gh := s.deps.GHClient
	numStr := strconv.Itoa(number)

	adjudicated, refusal, code := flowBulkApproval(s, repoFull, number, itemType, decision, body)
	if refusal != "" {
		jsonError(w, refusal, code)
		return
	}

	// Built from the same answer as the row (hivecommons/hive#27736).
	if decision == repoItemDecisionApprove {
		if why, refused := s.approveRefusal(repoFull, number, itemType); refused {
			jsonError(w, why, http.StatusConflict)
			return
		}
	}

	// An approve or merge decision states a writer's open change request
	// first and goes through only with an audited override reason (#20067).
	if itemType == "pr" && repoItemDecisionGatesChangeRequests(decision) {
		if decision != repoItemDecisionApprove && !repoItemMergeDecisionAllowed(r) {
			jsonError(w, "merger or owner access required to merge or queue a pull request", http.StatusForbidden)
			return
		}
		if !s.clearChangeRequestsForDecision(ctx, w, r, repoFull, number, user, decision, body.OverrideReason, body.OverrideReviewIDs) {
			return
		}
	}

	// On an issue whose row asks "the hive verified this is done, close
	// it?", Approve is the yes to that question. The labels are read from
	// GitHub: the row's own can be as stale as its question, and an issue
	// whose verified-done label is already gone keeps Approve on the
	// ordinary path.
	if itemType == "issue" && decision == repoItemDecisionApprove {
		issue, resp, err := gh.GoGitHub().Issues.Get(ctx, owner, repoName, number)
		if err != nil {
			// The same not-found answer the close-issue branch below gives:
			// an operator clicking Approve on a just-deleted issue reads
			// "issue not found", not a bad gateway.
			if resp != nil && resp.StatusCode == http.StatusNotFound {
				jsonError(w, "issue not found", http.StatusNotFound)
				return
			}
			jsonError(w, err.Error(), http.StatusBadGateway)
			return
		}
		labels := make([]string, 0, len(issue.Labels))
		for _, l := range issue.Labels {
			labels = append(labels, l.GetName())
		}
		if s.delegatedVerifiedDoneAsk(repoFull, number, labels) {
			decision = repoItemDecisionCloseIssue
		}
	}

	switch decision {
	case repoItemDecisionApprove, repoItemDecisionDirection:
		if decision == repoItemDecisionDirection && comment == "" {
			jsonError(w, "a decision needs the direction text", http.StatusBadRequest)
			return
		}
		if itemType == "pr" {
			s.handlePullRequestDecision(ctx, w, repoFull, number, user, s.dashboardActorFromRequest(r), decision, comment, approvalPin{Head: strings.TrimSpace(body.Head), Bulk: body.Bulk, Adjudicated: adjudicated})
			return
		}
		text := ""
		if decision == repoItemDecisionDirection {
			text = comment
		}
		event, err := gh.RecordOperatorIssueDecision(ctx, repoFull, number, user, text)
		// A direction typed on an issue that is not parked is an
		// instruction all the same: it is recorded, or refused with a
		// reason the row shows, never answered as a no-op (#25980).
		if errors.Is(err, ghpkg.ErrIssueNotParked) && decision == repoItemDecisionDirection {
			s.handleUnparkedIssueDirection(ctx, w, repoFull, number, user, comment)
			return
		}
		// An approval of an issue the board says needs a person, although no
		// parking label is on it, is recorded the same way: the row offers
		// Approve, so Approve must act.
		if errors.Is(err, ghpkg.ErrIssueNotParked) {
			if it, ok := s.stageTrackerItemFor(repoFull, number); ok && it.Kind == "issue" && it.Simple != nil && it.Simple.NeedsDecision {
				s.handleUnparkedIssueDirection(ctx, w, repoFull, number, user, unparkedIssueApproval)
				return
			}
		}
		switch {
		case errors.Is(err, ghpkg.ErrIssueNotParked):
			jsonError(w, "issue is not waiting on a decision", http.StatusConflict)
			return
		case errors.Is(err, ghpkg.ErrDecisionTargetIsPR):
			jsonError(w, "this is a pull request; send type \"pr\" to decide it", http.StatusBadRequest)
			return
		case err != nil:
			jsonError(w, err.Error(), http.StatusBadGateway)
			return
		}
		action := auditRepoItemDecisionApprove
		if decision == repoItemDecisionDirection {
			action = auditRepoItemDecisionDirection
		}
		s.audit.LogRecord(user, action, auditDetail("repo", repoFull, "number", numStr, "decision", event.Decision), "", repoFull, number)
		jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: decision, Status: "unparked", Label: ghpkg.HumanAckLabel,
			Result: repoItemDecisionResult(repoFull, number, itemType, decision, comment, "", ghpkg.HumanAckLabel, nil)})
	case repoItemDecisionCloseSuperseded, repoItemDecisionCloseWontFix, repoItemDecisionCloseRead, repoItemDecisionCloseIssue:
		verb := "won't fix"
		stateReason := issueStateReasonNotPlanned
		supersededBy := ""
		if decision == repoItemDecisionCloseIssue {
			if itemType != "issue" {
				jsonError(w, "close-issue applies to issues only", http.StatusBadRequest)
				return
			}
			issue, resp, err := gh.GoGitHub().Issues.Get(ctx, owner, repoName, number)
			if err != nil {
				if resp != nil && resp.StatusCode == http.StatusNotFound {
					jsonError(w, "issue not found", http.StatusNotFound)
					return
				}
				jsonError(w, err.Error(), http.StatusBadGateway)
				return
			}
			if issue.IsPullRequest() {
				jsonError(w, "close-issue applies to issues only", http.StatusBadRequest)
				return
			}
			if issue.GetState() != "open" {
				jsonError(w, "issue is already closed", http.StatusConflict)
				return
			}
			verb, stateReason = "completed", issueStateReasonCompleted
		}
		if decision == repoItemDecisionCloseRead {
			if itemType != "issue" {
				jsonError(w, "close-read applies to issues", http.StatusBadRequest)
				return
			}
			verb, stateReason = "read (advisory acknowledged)", issueStateReasonCompleted
		}
		if decision == repoItemDecisionCloseSuperseded {
			verb = "superseded"
			ref, err := parseRepoItemSupersededBy(body.SupersededBy, repoFull)
			if err != nil {
				jsonError(w, err.Error(), http.StatusBadRequest)
				return
			}
			if ref == repoFull+"#"+numStr {
				jsonError(w, "superseded_by: an item cannot supersede itself", http.StatusBadRequest)
				return
			}
			supersededBy = ref
		}
		// A paused repo takes no hive writes, operator-initiated or not
		// (hivecommons/hive#15436): a 200 with a refused result, so the
		// row's toast and history badge say why instead of "HTTP 409".
		if detail, paused := s.repoWritesPaused(repoFull); paused {
			jsonStatusResponse(w, http.StatusOK, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: decision, Status: rowActionRefused,
				Result: repoItemCloseRefusedResult(repoFull, number, itemType, detail)})
			return
		}
		if err := gh.CreateIssueComment(ctx, repoFull, number, renderRepoItemDecisionCloseComment(verb, user, comment, supersededBy)); err != nil {
			jsonError(w, err.Error(), http.StatusBadGateway)
			return
		}
		label := ""
		if itemType == "pr" && decision == repoItemDecisionCloseSuperseded {
			if err := gh.CloseSupersededPR(ctx, repoFull, number); err != nil {
				jsonError(w, err.Error(), http.StatusBadGateway)
				return
			}
			label = ghpkg.SupersededLabel
		} else {
			err := gh.CloseIssue(ctx, repoFull, number, ghpkg.IssueCloseOptions{
				OverrideReason:          "closed as " + verb + " by @" + user + " from the Hive dashboard",
				SuppressOverrideComment: true,
				StateReason:             stateReason,
				// A recorded human decision may close a tracking issue;
				// only the automated paths are refused.
				AllowTrackingIssue: true,
			})
			if err != nil {
				jsonError(w, err.Error(), http.StatusBadGateway)
				return
			}
		}
		s.audit.LogRecord(user, auditRepoItemDecisionClose, auditDetail("repo", repoFull, "number", numStr, "type", itemType, "reason", verb, "superseded_by", supersededBy), "", repoFull, number)
		jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: decision, Status: "closed", Label: label,
			Result: repoItemDecisionResult(repoFull, number, itemType, decision, comment, supersededBy, label, nil)})
	case repoItemDecisionModelReply:
		verb := strings.TrimSpace(body.Reply)
		if verb == "" {
			jsonError(w, "a model reply needs the verb", http.StatusBadRequest)
			return
		}
		profile := s.workflowProfileForRepo(repoFull)
		if profile == nil {
			jsonError(w, "repository is not bound to a workflow model", http.StatusConflict)
			return
		}
		event, err := gh.RecordOperatorIssueModelReply(ctx, repoFull, number, user, verb, comment, profile)
		switch {
		case errors.Is(err, ghpkg.ErrUnknownModelReply):
			jsonError(w, err.Error(), http.StatusConflict)
			return
		case errors.Is(err, ghpkg.ErrIssueNotParked):
			jsonError(w, "issue is not waiting on a decision", http.StatusConflict)
			return
		case errors.Is(err, ghpkg.ErrDirectionIssueClosed):
			jsonError(w, "the pull request is closed, so no reply is recorded on it", http.StatusConflict)
			return
		case err != nil:
			jsonError(w, err.Error(), http.StatusBadGateway)
			return
		}
		s.audit.LogRecord(user, auditRepoItemDecisionModelReply, auditDetail("repo", repoFull, "number", numStr, "workflow", profile.Name+"@"+profile.Version, "reply", verb, "decision", event.Decision), "", repoFull, number)
		// A pull request is not a parked issue: the reply is recorded where
		// the item sits (hivecommons/hive#28667), so nothing was un-parked
		// and no ack label was applied.
		status, label := "unparked", ghpkg.HumanAckLabel
		if itemType == "pr" {
			status, label = repoItemModelReplyStatusRecorded, ""
		}
		jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: decision, Status: status, Label: label,
			Result: repoItemDecisionResult(repoFull, number, itemType, decision, event.Decision, "", label, nil)})
	case repoItemDecisionReleaseFiledForHelp:
		s.handleRepoItemReleaseFiledForHelp(ctx, w, repoFull, number, itemType, user, comment, body.Issue)
	case repoItemDecisionGiveBackToAgents:
		s.handleRepoItemGiveBackToAgents(ctx, w, repoFull, number, itemType, user, comment)
	case repoItemDecisionOwnerWillDo:
		s.handleRepoItemOwnerWillDo(ctx, w, repoFull, number, itemType, user)
	case repoItemDecisionReroute:
		if itemType != "pr" {
			jsonError(w, "reroute applies to pull requests", http.StatusBadRequest)
			return
		}
		s.handleRepoItemReroute(ctx, w, repoFull, number, user, comment, body.To)
	case repoItemDecisionReleaseQueue:
		if itemType != "pr" {
			jsonError(w, "release-queue applies to pull requests", http.StatusBadRequest)
			return
		}
		s.handleRepoItemReleaseQueue(ctx, w, repoFull, number, user, comment)
	case repoItemDecisionAdopt, repoItemDecisionReauthor:
		if itemType != "pr" {
			jsonError(w, decision+" applies to pull requests", http.StatusBadRequest)
			return
		}
		if !s.stageAdoptionEnabled() {
			jsonError(w, "adoption requires governor.labels.stage.adoption to be enabled on this hive", http.StatusConflict)
			return
		}
		if decision == repoItemDecisionAdopt {
			// The engine refuses a forced or requested adoption of a head
			// that edits a fenced file on every pass: say so now rather
			// than answer "queued" (hivecommons/hive#23330).
			fenced, err := s.repoItemAdoptWorkflowFenced(ctx, repoFull, number)
			if err != nil {
				jsonError(w, err.Error(), http.StatusBadGateway)
				return
			}
			if fenced {
				jsonStatusResponse(w, http.StatusOK, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: decision, Status: rowActionRefused,
					Result: repoItemAdoptWorkflowRefusedResult(repoFull, number)})
				return
			}
		}
		if body.Force && decision == repoItemDecisionAdopt {
			s.handleRepoItemAdoptNow(ctx, w, repoFull, number, user, comment)
			return
		}
		note := renderRepoItemDecisionAdoptComment(user, comment)
		if decision == repoItemDecisionReauthor {
			note = renderRepoItemDecisionReauthorComment(user, comment)
		}
		if err := gh.CreateIssueComment(ctx, repoFull, number, note); err != nil {
			jsonError(w, "posting adoption note: "+err.Error(), http.StatusBadGateway)
			return
		}
		if err := gh.EnsureIssueLabel(ctx, repoFull, delegatedecision.LabelAdoptSupersede, adoptRequestLabelColor, adoptRequestLabelDesc); err != nil {
			jsonError(w, "ensuring adoption request label: "+err.Error(), http.StatusBadGateway)
			return
		}
		if err := gh.AddLabels(ctx, repoFull, number, []string{delegatedecision.LabelAdoptSupersede}); err != nil {
			jsonError(w, "queuing adoption: "+err.Error(), http.StatusBadGateway)
			return
		}
		s.audit.LogRecord(user, auditRepoItemDecisionAdopt, auditDetail("repo", repoFull, "number", numStr, "type", itemType, "label", delegatedecision.LabelAdoptSupersede, "decision", decision), "", repoFull, number)
		jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: decision, Status: "adoption-queued", Label: delegatedecision.LabelAdoptSupersede,
			Result: repoItemDecisionResult(repoFull, number, itemType, decision, comment, "", delegatedecision.LabelAdoptSupersede, nil)})
	case repoItemDecisionAllowCI:
		if itemType != "pr" {
			jsonError(w, "allow-ci applies to pull requests", http.StatusBadRequest)
			return
		}
		s.handlePullRequestAllowCI(ctx, w, repoFull, number, user, strings.TrimSpace(body.Head))
	case repoItemDecisionMergeNow, repoItemDecisionQueueMerge:
		if itemType != "pr" {
			jsonError(w, decision+" applies to pull requests", http.StatusBadRequest)
			return
		}
		if !repoItemMergeDecisionAllowed(r) {
			jsonError(w, "merger or owner access required to merge or queue a pull request", http.StatusForbidden)
			return
		}
		s.handlePullRequestMergeDecision(ctx, w, repoFull, number, user, s.dashboardActorFromRequest(r), decision, comment, strings.TrimSpace(body.Head))
	default:
		jsonError(w, "unknown decision; want approve, direction, model-reply, close-superseded, close-wontfix, close-read, close-issue, release-filed-for-help, give-back-to-agents, owner-will-do, adopt, reroute, release-queue, re-author, allow-ci, merge-now or queue-merge", http.StatusBadRequest)
	}
}

// repoItemMergeDecisionAllowed is the merge bar on top of the repo-hold bar:
// a verified owner or a merger (the same bar as POST .../queue-automerge),
// since both merge decisions end with a commit on the base branch.
func repoItemMergeDecisionAllowed(r *http.Request) bool {
	role := r.Header.Get("X-Hive-Role")
	if isOwnerRole(role) {
		return r.Header.Get(ownerRoleVerifiedHeader) == "true"
	}
	return config.RoleAtLeast(role, config.RoleMerger)
}

// handlePullRequestMergeDecision answers merge-now / queue-merge on a PR the
// merge gate parked for a person (stage/090-ready-for-human-merge).
func (s *Server) handlePullRequestMergeDecision(ctx context.Context, w http.ResponseWriter, repoFull string, number int, user string, noteActor dashboardActor, decision, comment, seenHead string) {
	gh := s.deps.GHClient
	numStr := strconv.Itoa(number)
	state, err := gh.GetPRState(ctx, repoFull, number)
	if err != nil {
		jsonError(w, "reading the pull request: "+err.Error(), http.StatusBadGateway)
		return
	}
	if !state.MergedAt.IsZero() {
		jsonError(w, "pull request is already merged", http.StatusConflict)
		return
	}
	if !strings.EqualFold(state.State, "open") {
		jsonError(w, "pull request is already closed", http.StatusConflict)
		return
	}
	author, err := gh.GetPRAuthor(ctx, repoFull, number)
	if err != nil {
		jsonError(w, "reading the pull request author: "+err.Error(), http.StatusBadGateway)
		return
	}
	if strings.EqualFold(author, user) {
		jsonError(w, "you opened this pull request; another maintainer has to merge it", http.StatusForbidden)
		return
	}
	// The sentinel label is a person's gate, cleared only by a person who
	// read the finding: Confirm safe (POST …/sentinel-confirm), or the row's
	// Approve, whose dialog shows the finding. Merge-now merged straight through it and
	// queue-merge answered a bare 502 from the approval guard; both now
	// refuse before anything is admitted, commented or merged.
	if refusal, err := s.pullRequestMergeLabelRefusal(ctx, repoFull, number); err != nil {
		jsonError(w, "reading the pull request labels: "+err.Error(), http.StatusBadGateway)
		return
	} else if refusal != "" {
		jsonError(w, refusal, http.StatusConflict)
		return
	}
	// Queue-merge only promises a merge the sweep will perform. A PR on a
	// configured human-merge path is refused by every sweep lane, so queueing
	// it records an approval and a "hive merges it" note that never comes true
	// (hivecommons/hive#21803). Refuse before anything is admitted or posted
	// and point at the merge-now path.
	if decision == repoItemDecisionQueueMerge {
		matches, err := s.pullRequestHumanMergePathMatches(ctx, repoFull, number)
		if err != nil {
			jsonError(w, "checking the pull request against auto_merge.human_merge_paths: "+err.Error(), http.StatusBadGateway)
			return
		}
		if len(matches) > 0 {
			jsonError(w, humanMergePathQueueRefusal(number, matches), http.StatusConflict)
			return
		}
		// Queueing a head whose CI is already failing would record an
		// approval and put the row in the merge band on the strength of
		// checks that cannot pass without a fix. Refuse before anything is
		// admitted, labelled or posted, and name the red checks
		// (hivecommons/hive#25635). Pending checks are fine: the queue waits
		// for them.
		red, err := gh.PRRedChecks(ctx, repoFull, number)
		if err != nil {
			jsonError(w, "reading the pull request's checks: "+err.Error(), http.StatusBadGateway)
			return
		}
		if len(red) > 0 {
			jsonError(w, queueMergeRedRefusal(number, red), http.StatusConflict)
			return
		}
	}
	// Merge-now merges at once, so it re-reads the pull request fresh and
	// refuses unless the head is the one the operator saw and, for a plain
	// merge, its checks are finished and green (hivecommons/hive#25431).
	// Before this, only branch protection stood between the click and the
	// merge. The head identity is checked on the rebase path too: that path
	// records an approval for whichever head is current, so a head that
	// moved would be merged unseen. A head that needs a rebase goes on to the
	// follow-through below, which waits for green CI itself; an already-armed
	// rebase-then-merge owns the merge, so nothing is re-checked here.
	var ms ghpkg.PRMergeState
	if decision == repoItemDecisionMergeNow {
		var msErr error
		ms, msErr = gh.GetPRMergeState(ctx, repoFull, number)
		if msErr != nil {
			jsonError(w, "reading the pull request head and checks: "+msErr.Error(), http.StatusBadGateway)
			return
		}
		if !rebaseMergeStore().Armed(repoFull, number) {
			if msg := mergeNowHeadRefusal(number, seenHead, state.HeadSHA, ms.HeadSHA); msg != "" {
				jsonError(w, msg, http.StatusConflict)
				return
			}
			if !ms.NeedsRebase() {
				if msg := mergeNowCIRefusal(number, ms); msg != "" {
					jsonError(w, msg, http.StatusConflict)
					return
				}
			}
		}
	}
	base := state.BaseRef
	if base == "" {
		base = "the base branch"
	}
	// Either variant is the person's trust override for this head: written
	// before the GitHub call so the adoption engine cannot take the PR over
	// between the approval landing and the merge (hivecommons/hive#15136).
	admitted := s.admitPullRequestHead(repoFull, number, state.HeadSHA, user)
	if decision == repoItemDecisionQueueMerge {
		event, err := gh.RecordOperatorPullRequestApprovalWith(ctx, repoFull, number, user, ghpkg.PullRequestApprovalOptions{
			HumanChangeRequests: repoItemDecisionChangeRequests(), LiftNeedsHuman: true,
			ExpectedHead: state.HeadSHA, ExpectedAuthor: author, GuardSentinelLabel: s.sentinelLabel(), VerifyActorWrite: true,
			Recorded: func(ghpkg.PullRequestApprovalEvent) { s.invalidateStageTrackerForWebhook() },
		})
		if err != nil {
			jsonError(w, "recording validated queue approval: "+err.Error(), http.StatusBadGateway)
			return
		}
		reportCtx, cancel := context.WithTimeout(ctx, delegatedApprovalReportingTimeout)
		defer cancel()
		queued, queueErr := gh.QueuePRAutoMergeWithNoteResultAtHead(reportCtx, repoFull, number, user, renderRepoItemDecisionQueueNote(user, comment), event.HeadSHA)
		released := append(repoItemApprovalReleased(event), "admitted")
		label := gh.AutoMergeLabel()
		s.audit.LogRecord(user, auditRepoItemDecisionQueue, auditDetail("repo", repoFull, "number", numStr, "type", "pr", "head", state.HeadSHA, "author", author, "label", label, "admitted_by", admitted, "review_submitted", strconv.FormatBool(queued.ReviewSubmitted)), "", repoFull, number)
		s.noteApprovalReleased(ctx, repoFull, number, noteActor, released)
		s.invalidateStageTrackerForWebhook()
		status := "queued-for-merge"
		result := repoItemDecisionResult(repoFull, number, "pr", decision, comment, "", label, nil)
		if queued.LandsWithTrain {
			// The base is landed by merge trains: the approval is on record
			// and the pull request rides the next train. Nothing was handed
			// to another merger (hivecommons/hive#27720).
			status = repoItemStatusLandsWithTrain
			result.Outcome = repoItemOutcomeLandsWithTrain
			result.Next = repoItemNextLandsWithTrain
		}
		var reporting []string
		if event.ReportingError != "" {
			reporting = append(reporting, event.ReportingError)
		}
		if queueErr != nil {
			reporting = append(reporting, queueErr.Error())
		}
		if queued.ReportingError != "" {
			reporting = append(reporting, queued.ReportingError)
		}
		if len(reporting) > 0 {
			detail := strings.Join(reporting, "; ")
			status = "approval-recorded-reporting-incomplete"
			result.Action = rowActionApproved
			result.Outcome = "Native approval recorded for head `" + shortHead(event.HeadSHA) + "`; queue reporting is incomplete."
			result.Next = detail + ". Current merge gates still apply; the recorded approval does not need another model decision."
			s.audit.LogRecord(user, auditRepoItemDecisionQueue+"_reporting_failed", auditDetail("repo", repoFull, "number", numStr, "head", event.HeadSHA, "error", detail), "", repoFull, number)
		}
		jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: decision, Status: status, Label: label, Head: event.HeadSHA, AdmittedBy: admitted, Released: released,
			Result: result})
		return
	}
	// A head GitHub reports behind or conflicting cannot merge (405): the
	// same click becomes "Rebase, then merge as maintainer" — approval on
	// record, rebase kicked, merge on green (hivecommons/hive#14822). ms is
	// the fresh read taken above.
	if ms.NeedsRebase() {
		s.armRebaseThenMerge(ctx, w, repoFull, number, user, comment, ms)
		return
	}
	if rebaseMergeStore().Armed(repoFull, number) {
		// The rebase landed but the follow-through has not merged yet: the
		// follow-through owns the merge; do not race it.
		prev, _ := rebaseMergeStore().Get(repoFull, number)
		jsonStatusResponse(w, http.StatusAccepted, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: decision, Status: repoItemStatusRebaseQd, Head: prev.ApprovedHead,
			Result: rebaseMergeQueuedResult(prev, true)})
		return
	}
	if err := gh.CreateIssueComment(ctx, repoFull, number, renderRepoItemDecisionMergeComment(user, comment)); err != nil {
		jsonError(w, "posting merge note: "+err.Error(), http.StatusBadGateway)
		return
	}
	// The pr_merged audit line (and the operator-notice hook reading it) is
	// written inside the merge call, before the repo_item_decision_merge row
	// below names the operator, so remember who asked now (#25212).
	s.NoteDashboardMergeOperator(repoFull, number, user)
	// The head the operator saw is the head that merges: a push in between
	// makes GitHub refuse (409) rather than merge code nobody looked at.
	res, err := gh.MergePRVia(ctx, repoFull, number, "", state.HeadSHA, ghpkg.PRAuditPathDashboard)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	if !res.Merged {
		jsonError(w, "GitHub did not merge the pull request: "+strings.TrimSpace(res.Message), http.StatusConflict)
		return
	}
	s.audit.LogRecord(user, auditRepoItemDecisionMerge, auditDetail("repo", repoFull, "number", numStr, "type", "pr", "head", state.HeadSHA, "author", author, "base", state.BaseRef, "sha", res.SHA, "admitted_by", admitted), "", repoFull, number)
	s.invalidateStageTrackerForWebhook()
	jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: decision, Status: "merged", Head: state.HeadSHA, AdmittedBy: admitted,
		Result: repoItemDecisionResult(repoFull, number, "pr", decision, comment, "", base, nil)})
}

// pullRequestMergeLabelRefusal reads the PR's labels live (not the cached PR
// detail GetPRState may answer from) and returns why they stop a merge or an
// approval for one: the sentinel label, or a hold somebody set
// (hivecommons/hive#28402). "" when nothing does.
func (s *Server) pullRequestMergeLabelRefusal(ctx context.Context, repoFull string, number int) (string, error) {
	owner, name, ok := strings.Cut(repoFull, "/")
	if !ok {
		return "", fmt.Errorf("repository %q is not owner/name", repoFull)
	}
	pr, _, err := s.deps.GHClient.GoGitHub().PullRequests.Get(ghpkg.WithRESTCaller(ctx, "hive:merge_decision_sentinel"), owner, name, number)
	if err != nil {
		return "", err
	}
	labels := make([]string, 0, len(pr.Labels))
	for _, l := range pr.Labels {
		labels = append(labels, l.GetName())
	}
	if on := sentinelLabelsOn(labels, s.sentinelLabel()); len(on) > 0 {
		return sentinelMergeRefusal(number, on[0]), nil
	}
	if hold := s.deps.GHClient.MergeHoldLabel(labels, true); hold != "" {
		return (&ghpkg.MergeHoldError{Label: hold, Number: number}).Error(), nil
	}
	return "", nil
}

// pullRequestHumanMergePathMatches returns the changed files of the PR that
// match auto_merge.human_merge_paths for its repo. An unconfigured repo costs
// no API call; a configured repo whose complete file list cannot be read
// returns an error (fail closed, like the sweeps).
func (s *Server) pullRequestHumanMergePathMatches(ctx context.Context, repoFull string, number int) ([]string, error) {
	if s.deps == nil || s.deps.Config == nil {
		return nil, nil
	}
	patterns := s.deps.Config.AutoMerge.HumanMergePathsFor(repoFull)
	if len(patterns) == 0 {
		return nil, nil
	}
	owner, name, ok := strings.Cut(repoFull, "/")
	if !ok {
		return nil, fmt.Errorf("repository %q is not owner/name", repoFull)
	}
	client := s.deps.GHClient.GoGitHub()
	pr, _, err := client.PullRequests.Get(ghpkg.WithRESTCaller(ctx, "hive:merge_decision_human_paths"), owner, name, number)
	if err != nil {
		return nil, err
	}
	return ghpkg.PRHumanMergePathMatches(ghpkg.WithRESTCaller(ctx, "hive:merge_decision_human_paths"), client, owner, name, pr, patterns)
}

// humanMergePathQueueRefusal is the 409 queue-merge answers on a PR the hive
// will not merge itself.
func humanMergePathQueueRefusal(number int, matches []string) string {
	return fmt.Sprintf("the hive cannot merge #%d: it changes %s, listed in %s for this repo, so a person must merge it; use Merge PR… (merge-now) instead", number, strings.Join(matches, ", "), ghpkg.HumanMergePathsConfigKey)
}

// queueMergeRedRefusal is the 409 queue-merge answers on a head whose CI is
// already failing. The red checks are named so the operator knows what to fix
// before queueing again; nothing is recorded or labelled.
func queueMergeRedRefusal(number int, red []string) string {
	return fmt.Sprintf("the hive did not queue #%d: %s red on the current head (%s), so the merge queue could not merge it; fix or re-run the check and queue again", number, pluralVerb(len(red), "a check is", "checks are"), strings.Join(red, ", "))
}

// sentinelMergeRefusal is the 409 a merge decision answers on a PR wearing
// the sentinel label.
func sentinelMergeRefusal(number int, label string) string {
	return fmt.Sprintf("#%d carries the %s label: confirm the sentinel finding first (Confirm safe on the row); merging or queueing never clears or bypasses it", number, label)
}

// mergeNowHeadRefusal is the 409 merge-now answers when the head is not the
// one the operator agreed to merge (hivecommons/hive#25431): the row showed
// seenHead ("" skips that comparison), and the merge would pin mergeHead. It
// applies on the rebase-then-merge path too: the approval recorded there
// covers whichever head is current when it is written, so a head that moved
// since the row was drawn must be refused before that approval and the
// rebase start from it.
func mergeNowHeadRefusal(number int, seenHead, mergeHead, currentHead string) string {
	cur := strings.TrimSpace(currentHead)
	if seen := strings.TrimSpace(seenHead); seen != "" && !strings.EqualFold(seen, cur) {
		return fmt.Sprintf("#%d was not merged: its head is now %s, not the %s you saw; refresh the row, check the new version and its CI, then merge again", number, shortHead(cur), shortHead(seen))
	}
	if !strings.EqualFold(strings.TrimSpace(mergeHead), cur) {
		return fmt.Sprintf("#%d was not merged: its head moved to %s while the merge was being checked; refresh the row and merge again", number, shortHead(cur))
	}
	return ""
}

// mergeNowCIRefusal is the 409 merge-now answers on a head it would merge
// now, when the head's checks are not finished and green. Zero checks read is
// not green: a push that starts no workflow leaves a head CI never looked at,
// so the refusal fails closed on it. A DCO context counts as a check here
// even though SummarizeCommitChecks reports it apart.
func mergeNowCIRefusal(number int, ms ghpkg.PRMergeState) string {
	cur := strings.TrimSpace(ms.HeadSHA)
	if !ms.CIKnown {
		return fmt.Sprintf("#%d was not merged: the checks on its head %s could not be read; try again in a minute", number, shortHead(cur))
	}
	if ms.CIRed {
		return fmt.Sprintf("#%d was not merged: checks failed on its head %s (%s); re-run or fix them, then merge again", number, shortHead(cur), strings.Join(ms.RedChecks, ", "))
	}
	if ms.CIPending > 0 {
		return fmt.Sprintf("#%d was not merged: %d check(s) are still running on its head %s; merge again when they finish", number, ms.CIPending, shortHead(cur))
	}
	if ms.CITotal == 0 {
		return fmt.Sprintf("#%d was not merged: no CI checks reported on its head %s, so it is not known to be green; push a commit that starts CI (or re-run the workflow), then merge again", number, shortHead(cur))
	}
	return ""
}

// renderRepoItemDecisionMergeComment is the attributed note left on the PR
// before the hive's App merges it for the operator.
func renderRepoItemDecisionMergeComment(user, comment string) string {
	body := fmt.Sprintf("Merged as maintainer by @%s from the Hive dashboard: the merge queue parked this pull request for a human because its author is not a trusted merger on this repository.", strings.TrimSpace(user))
	if c := strings.TrimSpace(comment); c != "" {
		body += "\n\n> " + strings.ReplaceAll(c, "\n", "\n> ")
	}
	return body
}

// renderRepoItemDecisionQueueNote is the note appended to the App's approval
// review when the operator lets the hive merge.
func renderRepoItemDecisionQueueNote(user, comment string) string {
	note := fmt.Sprintf("Approved from the Hive dashboard by @%s as the owner decision on a Ready-for-human-merge pull request; hive merges it on its next merge pass once CI is green.", strings.TrimSpace(user))
	if c := strings.TrimSpace(comment); c != "" {
		note += "\n\n> " + strings.ReplaceAll(c, "\n", "\n> ")
	}
	return note
}

// renderRepoItemDecisionAdoptComment is the attributed note an Adopt
// decision leaves on the PR before the request label is applied.
func renderRepoItemDecisionAdoptComment(user, comment string) string {
	body := fmt.Sprintf("%s by=%s -->\n@%s asked the hive to adopt this pull request: its author maintains the repository and their clanker has been offline since the nudge, so adoption waited for an owner's decision (`governor.labels.stage.adoption.maintainer_policy: ask`). The adoption engine takes it from here on its next pass; the author's commits and sign-off are kept.", repoItemDecisionAdoptMarker, user, user)
	if comment != "" {
		body += "\n\n> " + strings.ReplaceAll(comment, "\n", "\n> ")
	}
	return body
}

// renderRepoItemDecisionReauthorComment is the attributed note a
// Re-author decision leaves on the PR before the adoption request label is
// applied (hivecommons/hive#15136).
func renderRepoItemDecisionReauthorComment(user, comment string) string {
	body := fmt.Sprintf("%s by=%s -->\n@%s asked the hive to re-author this pull request as a hive PR: its head cannot merge as-is (commits without a Signed-off-by), so the hive re-homes the commits on a hive-owned, signed-off branch and opens a superseding PR; this one is closed when that merges. The author's commits are preserved and attributed.", repoItemDecisionAdoptMarker, user, user)
	if c := strings.TrimSpace(comment); c != "" {
		body += "\n\n> " + strings.ReplaceAll(c, "\n", "\n> ")
	}
	return body
}

// approvalIncompleteStatus is the response status of an approval whose
// GitHub side effects (park label removal, relayed commands) failed after
// retries.
const approvalIncompleteStatus = "approval-recorded-incomplete"

// handlePullRequestDecision answers approve / direction on a pull request.
func (s *Server) handlePullRequestDecision(ctx context.Context, w http.ResponseWriter, repoFull string, number int, user string, noteActor dashboardActor, decision, comment string, pin approvalPin) {
	gh := s.deps.GHClient
	numStr := strconv.Itoa(number)
	var (
		head string
		err  error
	)
	var released []string
	stage, commandsSkipped, reportingError := "", "", ""
	var parkOpen []string
	sentinelOpen, prow, prowRejected := false, false, false
	toContributor := ""
	hiveFixer, approvalLabels, landsWithTrain := false, false, false
	approvalLabelsRefused := ""
	if decision == repoItemDecisionApprove {
		var event ghpkg.PullRequestApprovalEvent
		event, err = gh.RecordOperatorPullRequestApprovalWith(ctx, repoFull, number, user, ghpkg.PullRequestApprovalOptions{
			ExpectedHead:        pin.Head,
			HumanChangeRequests: repoItemDecisionChangeRequests(),
			LiftNeedsHuman:      true,
			SentinelLabel:       s.sentinelLabel(),
			CheckProwApprover:   true,
			ApprovalLabels:      s.operatorApprovalLabelWrite(),
		})
		head = event.HeadSHA
		approvalLabels, approvalLabelsRefused = event.ApprovalLabels, event.ApprovalLabelsRefused
		landsWithTrain = event.LandsWithTrain
		released, stage, sentinelOpen, prow = repoItemApprovalReleased(event), event.Stage, event.SentinelLabelOpen, event.ProwManaged
		commandsSkipped, prowRejected = event.CommandsSkipped, event.ProwRejected
		reportingError, parkOpen = event.ReportingError, event.ParkLabelsOpen
	} else {
		var event ghpkg.PullRequestDecisionEvent
		event, err = gh.RecordOperatorPullRequestDecision(ctx, repoFull, number, user, comment, repoItemDecisionChangeRequests())
		head, toContributor, hiveFixer = event.HeadSHA, event.ToContributor, event.AdoptedInPlace
	}
	switch {
	case errors.Is(err, ghpkg.ErrPullRequestNotFound):
		jsonError(w, "pull request not found", http.StatusNotFound)
		return
	case errors.Is(err, ghpkg.ErrPullRequestClosed):
		jsonError(w, "pull request is already closed", http.StatusConflict)
		return
	case errors.Is(err, ghpkg.ErrApprovalTargetChanged):
		jsonError(w, flowApprovalMovedHead, http.StatusConflict)
		return
	case errors.Is(err, ghpkg.ErrPullRequestNotHiveAuthored):
		jsonError(w, "the hive did not open this pull request, so it cannot carry a direction to its author; push the change yourself if the pull request is yours, else comment `/hive note <what to change>` or leave a changes-requested review", http.StatusConflict)
		return
	case errors.Is(err, ghpkg.ErrPullRequestHeadUnknown):
		jsonError(w, "could not read the pull request head; leave a changes-requested review instead", http.StatusBadGateway)
		return
	case err != nil:
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	action, status := auditRepoItemDecisionApprove, "approval-commented"
	admitted := ""
	if decision == repoItemDecisionDirection {
		action, status = auditRepoItemDecisionDirection, "direction-recorded"
		if toContributor != "" {
			status = "direction-returned-to-contributor"
		}
	} else {
		// The person's Approve is the trust override for this head: the
		// contributor lane merges it as-is and the adoption engine leaves
		// it alone while the admission stands (hivecommons/hive#15136).
		if admitted = s.admitPullRequestHead(repoFull, number, head, user); admitted != "" {
			released = append(released, "admitted")
		}
	}
	detail := []string{"repo", repoFull, "number", numStr, "type", "pr", "head", head, "decision", comment, "released", strings.Join(released, ","), "stage", stage, "admitted_by", admitted, "commands_skipped", commandsSkipped, "to_contributor", toContributor}
	if pin.Bulk != "" {
		detail = append(detail, "bulk", pin.Bulk, "adjudicator", pin.Adjudicated)
	}
	s.audit.LogRecord(user, action, auditDetail(detail...), "", repoFull, number)
	if decision == repoItemDecisionApprove {
		s.noteApprovalReleased(ctx, repoFull, number, noteActor, released)
	}
	result := repoItemDecisionResultWith(repoFull, number, "pr", decision, comment, "", "", repoItemApproveFacts{
		User: user, Released: released, Stage: stage, SentinelOpen: sentinelOpen, SentinelLabel: s.sentinelLabel(), SoakMinutes: s.approveSoakMinutes(admitted != ""), Prow: prow, CommandsSkipped: commandsSkipped != "", ProwRejected: prowRejected, ToContributor: toContributor, HiveFixer: hiveFixer, ApprovalLabels: approvalLabels, ApprovalLabelsRefused: approvalLabelsRefused,
	})
	if landsWithTrain {
		status, result.Outcome, result.Next = repoItemStatusLandsWithTrain, repoItemOutcomeLandsWithTrain, repoItemNextLandsWithTrain
	}
	if reportingError != "" {
		s.audit.LogRecord(user, auditRepoItemDecisionApprove+"_reporting_failed", auditDetail("repo", repoFull, "number", numStr, "head", head, "error", reportingError), "", repoFull, number)
		result.Next = "Native approval is recorded; external reporting is incomplete: " + reportingError + ". Current merge gates still apply."
		if decision == repoItemDecisionApprove {
			// The approval did not reach GitHub in full: never word it as
			// queued, and tell the person to click again to reconcile.
			status = approvalIncompleteStatus
			result.Outcome = "Approval of #" + numStr + " recorded in hive, but NOT applied on GitHub"
			if len(parkOpen) > 0 {
				result.Outcome += ": still wearing " + strings.Join(parkOpen, ", ")
			}
			result.Outcome += "."
			result.Next = "Not queued for merge: " + reportingError + ". Approve again to retry the label removal and the `/lgtm` + `/approve` comments."
		}
	}
	if approvalLabelsRefused != "" && reportingError == "" {
		// The ruled option B on #27979: an approver Prow would not take is
		// told so plainly — the approval is recorded and changes nothing on
		// GitHub — not recorded as a failed action. The row keeps asking
		// for a reviewer Prow's rules count.
		result.Outcome = "Approval of #" + numStr + " recorded in the hive; it changes nothing on GitHub: " + approvalLabelsRefused + "."
	}
	var rebase *StageTrackerRebase
	if decision == repoItemDecisionApprove {
		// An approval on a PR that is behind or conflicting does not
		// reach the merge gate (it skips `conflicting` for good): say so,
		// and ask the fixer for the rebase now instead of promising the
		// gate "takes it from here" (hivecommons/hive#15103).
		if ms, err := gh.GetPRMergeState(ctx, repoFull, number); err == nil && ms.NeedsRebase() {
			rebase = s.queueRebaseOnApprove(ctx, repoFull, number, user, nonEmptyString(head, ms.HeadSHA), ms)
			approveNeedsRebaseResult(result, number, ms, rebase)
		}
	}
	// The row's park was just answered: serve the re-derived stage on the
	// next tracker read instead of the cached 085.
	s.invalidateStageTrackerForWebhook()
	jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: decision, Status: status, Released: released, Stage: stage, Head: head, AdmittedBy: admitted, CommandsSkipped: commandsSkipped, ProwRejected: prowRejected, Rebase: rebase,
		Result: result})
}

// queueRebaseOnApprove opens the rebase episode for an approved PR that
// needs one: GitHub's update-branch on the spot for the hive's own PR that
// is merely behind, otherwise the fixer's rebase-resolve task on the next
// router pass (the episode carries the operator as requester so the router
// lists the PR whoever opened it, as long as the hive can push to it).
// A dependency bot's branch (ghpkg.DependencyBotBranch) gets no episode:
// the bot rebases it itself, a hive push would stop it doing so for good,
// and the router never hands such a request to a fixer. nil then.
func (s *Server) queueRebaseOnApprove(ctx context.Context, repoFull string, number int, user, head string, ms ghpkg.PRMergeState) *StageTrackerRebase {
	if ghpkg.DependencyBotBranch(ms.HeadRef, ms.Author) {
		if s.logger != nil {
			s.logger.Info("approve on a dependency bot's PR that needs a rebase: left to the bot", "repo", repoFull, "number", number, "actor", user, "head", head, "head_ref", ms.HeadRef, "author", ms.Author, "mergeable_state", ms.MergeableState)
		}
		return nil
	}
	gh := s.deps.GHClient
	now := rebaseMergeNow()
	a := rebaseAttemptsStore().Request(repoFull, number, head, user, now)
	how := "fixer rebase-resolve (next router pass)"
	if gh.IsHiveAuthorLogin(ms.Author) && !ms.Conflicting() {
		if err := gh.UpdateBranch(ctx, repoFull, number); err == nil {
			how = "update-branch"
		} else if s.logger != nil {
			s.logger.Warn("approve: update-branch failed; leaving the rebase to the fixer", "repo", repoFull, "number", number, "error", err)
		}
	}
	if s.logger != nil {
		s.logger.Info("approve on a PR that needs a rebase: rebase queued", "repo", repoFull, "number", number, "actor", user, "head", head, "base", ms.BaseRef, "mergeable_state", ms.MergeableState, "attempt", a.Count(), "max", rebasemerge.MaxRebaseAttempts, "kick", how)
	}
	return &StageTrackerRebase{Attempt: min(max(a.Count(), 1), rebasemerge.MaxRebaseAttempts), Max: rebasemerge.MaxRebaseAttempts, Exhausted: a.Exhausted(), Head: rebaseMergeShortSHA(a.Head()), Text: rebasemerge.AttemptText(a)}
}

// approveNeedsRebaseResult rewrites the approve toast for a PR that is
// behind or conflicting: what the approval did, what the hive does next,
// and the one-click upgrade to "Rebase, then merge as maintainer".
func approveNeedsRebaseResult(out *RowActionResult, number int, ms ghpkg.PRMergeState, rebase *StageTrackerRebase) {
	base := nonEmptyString(ms.BaseRef, "its base branch")
	if ghpkg.DependencyBotBranch(ms.HeadRef, ms.Author) {
		// No rebase was queued (queueRebaseOnApprove): the bot keeps its
		// own branch current. Rebase-then-merge stays on offer; a hive
		// rebase followed straight by the merge strands nothing.
		state := "is behind"
		if ms.Conflicting() {
			state = "conflicts with"
		}
		out.Outcome = fmt.Sprintf("Approved: #%d %s %s. A dependency bot owns this branch and rebases it itself, so hive does not rebase it.", number, state, base)
		out.Next = "Once the bot's rebased head is green the gate takes it; if the bot stalls, hive asks it to rebase or hands the PR to a person. To have hive rebase it and merge it right away instead:"
		opt := decisionOption(decisionActionMergeNow, rebaseMergeFollowThroughLabel, true, "")
		opt.Consequence = rebaseMergeFollowThroughConsequence(number, ms.BaseRef)
		out.Options = []StageTrackerDecisionOption{opt}
		return
	}
	attempt := ""
	if rebase != nil && !rebase.Exhausted {
		attempt = fmt.Sprintf(" (attempt %d/%d)", rebase.Attempt, rebase.Max)
	}
	if ms.Conflicting() {
		out.Outcome = fmt.Sprintf("Approved — #%d conflicts with %s; hive will rebase it next pass%s.", number, base, attempt)
	} else {
		out.Outcome = fmt.Sprintf("Approved — #%d is behind %s; hive is updating the branch%s.", number, base, attempt)
	}
	if rebase != nil && rebase.Exhausted {
		out.Outcome = fmt.Sprintf("Approved — #%d conflicts with %s and hive's %d rebase attempts are used up; a person has to resolve it.", number, base, rebase.Max)
		out.Next = "Resolve the conflict on the branch yourself, or adopt it into a fresh branch / close it as superseded from the row menu."
		return
	}
	out.Next = "The merge queue skips a conflicting PR, so your approval alone would not land it. Once the rebased head is green the gate takes it — or have hive merge it for you right after the rebase:"
	opt := decisionOption(decisionActionMergeNow, rebaseMergeFollowThroughLabel, true, "")
	opt.Consequence = rebaseMergeFollowThroughConsequence(number, ms.BaseRef)
	out.Options = []StageTrackerDecisionOption{opt}
}

// repoItemApprovalReleased names what a PR approval released, for the
// response and the audit line.
func repoItemApprovalReleased(event ghpkg.PullRequestApprovalEvent) []string {
	var out []string
	if event.Recorded {
		out = append(out, "approval-recorded")
	}
	if event.NeedsHumanLifted {
		out = append(out, "needs-human")
	}
	if event.SentinelLabelCleared {
		out = append(out, "sentinel-label")
	}
	if event.SentinelAcknowledged {
		out = append(out, "sentinel-acknowledged")
	}
	return out
}

// repoItemApproveResult words a PR Approve the way the owner reads it
// (hivecommons/dibs#510 read "`/lgtm` + `/approve` posted (released:
// approval-recorded, sentinel-label)" followed by the ⚠ sentinel warning
// it had just released and "the dashboard merges nothing"): the headline
// is the outcome in plain words, Next is the concrete next step and who
// merges, and what was posted rides Posted as the muted secondary line.
func repoItemApproveResult(out *RowActionResult, number int, facts repoItemApproveFacts) {
	released := map[string]bool{}
	for _, r := range facts.Released {
		released[r] = true
	}
	headline := "Approved #" + strconv.Itoa(number)
	if (facts.Prow || facts.ProwRejected) && !facts.ApprovalLabels {
		headline = "Approval of #" + strconv.Itoa(number) + " recorded in hive"
	}
	if u := strings.TrimSpace(facts.User); u != "" {
		headline += " as @" + u
	}
	out.SentinelCleared = released["sentinel-label"]
	out.SentinelOpen = facts.SentinelOpen && !out.SentinelCleared
	switch {
	case out.SentinelCleared:
		headline += " · sentinel alert cleared by your review"
	case out.SentinelOpen:
		headline += " · sentinel alert still open"
	}
	out.Outcome = headline + "."
	if facts.CommandsSkipped {
		out.Posted = append(out.Posted, "`/lgtm` + `/approve` not posted (Prow does not accept the hive bot's commands on this repo)")
	} else if facts.ProwRejected {
		out.Posted = append(out.Posted, "`/lgtm` + `/approve` posted, but Prow rejected them (the hive bot is not a collaborator or OWNERS approver)")
	} else {
		out.Posted = append(out.Posted, "`/lgtm` posted", "`/approve` posted")
	}
	if facts.ApprovalLabels {
		out.Posted = append(out.Posted, "`lgtm` and `approved` labels on the pull request")
	}
	if released["needs-human"] {
		out.Posted = append(out.Posted, "`needs-human` label removed")
	}
	if out.SentinelCleared {
		out.Posted = append(out.Posted, "`"+repoItemSentinelLabelOrDefault(facts.SentinelLabel)+"` label removed")
	}
	if released["admitted"] {
		out.Posted = append(out.Posted, "head admitted as-is on your approval")
	}
	switch {
	case out.SentinelOpen:
		out.Next = "The `" + repoItemSentinelLabelOrDefault(facts.SentinelLabel) + "` label is still on the PR: a maintainer must review the flagged head and take the label off on GitHub before hive's next merge pass will touch it."
	case facts.Stage == stagelabels.ReadyForHumanMerge.Label():
		out.Next = "Hive cannot merge this one (trust or role blocks it): use Approve and let hive merge, merge it now as maintainer, or merge it on GitHub yourself."
	default:
		out.Next = "Hive merges it on its next merge pass once CI is green and the head has soaked" + repoItemSoakNote(facts.SoakMinutes) + "."
	}
	if facts.ApprovalLabelsRefused != "" {
		// The approver may not carry Prow's labels (not an OWNERS approver of
		// the changed paths, or the pull request's own author): the approval
		// stands in hive, and Prow's own rule still holds.
		out.Posted = append(out.Posted, "no `lgtm`/`approved` labels: "+facts.ApprovalLabelsRefused)
		out.Next = "Prow approval still needs a reviewer its rules count: " + facts.ApprovalLabelsRefused + ". " + out.Next
	} else if (facts.Prow || facts.CommandsSkipped || facts.ProwRejected) && !facts.ApprovalLabels {
		// Prow reads `/approve` only from OWNERS; the hive's account is not
		// one, so the relayed command is "NOT APPROVED" there.
		out.Next = "Prow approval still needs an OWNERS reviewer: the relayed `/approve` came from hive's account, which Prow does not count. " + out.Next
	}
}

func repoItemSentinelLabelOrDefault(label string) string {
	if strings.TrimSpace(label) == "" {
		return config.DefaultSentinelLabel
	}
	return strings.TrimSpace(label)
}

func repoItemSoakNote(minutes int) string {
	if minutes <= 0 {
		return ""
	}
	return " (≈" + strconv.Itoa(minutes) + " min)"
}

// operatorApprovalLabelWrite is the owner's answer to the mechanism question
// of hivecommons/hive#27979: review.operator_approval_labels.label_write, off
// by default. The ruled option B keeps the hive posting the relayed commands
// and checking the approver only; writing Prow's `lgtm` and `approved`
// itself is merge authority under the hive's account, so only an owner who
// has confirmed the mechanism turns it on.
func (s *Server) operatorApprovalLabelWrite() bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return false
	}
	return s.deps.Config.Review.OperatorApprovalLabels.LabelWrite
}

// approveSoakMinutes is how long the merge sweep soaks an approved head:
// the contributor lane's soak when the approval admitted a foreign head,
// otherwise the sweep's minimum head age.
func (s *Server) approveSoakMinutes(admitted bool) int {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		if admitted {
			return config.DefaultContributorLaneSoakMinutes
		}
		return int(config.DefaultAutoMergeMinHeadAge / time.Minute)
	}
	if admitted {
		return s.deps.Config.AutoMerge.ContributorLane.EffectiveSoakMinutes()
	}
	return int(s.deps.Config.AutoMerge.EffectiveMinHeadAge() / time.Minute)
}
