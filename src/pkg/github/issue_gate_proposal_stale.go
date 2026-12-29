package github

// Gate-proposal implement-or-decide (hivecommons/hive#24267, RFC #24265
// item 2). Architect / sec-check / telemetry lanes file "gate proposal"
// issues (the three-of-a-class rule, `[<lane>] Gate proposal: <class>`) with
// `--needs-decision`, and the pile they leave behind is the single biggest
// needs-human generator: on 2026-12-15 eight gate proposals had accumulated
// for days and all eight closed within hours once implementation was
// dispatched. A mechanically implementable design question must not park as
// "needs a person" indefinitely: the lane that files it either dispatches a
// fix lane or records an explicit owner-only rationale naming what
// specifically requires a human.
//
// SweepStaleGateProposals is the conservative half of that rule. For every
// open issue parked at the configured needs-decision label whose title says
// "Gate proposal", and that has neither
//
//   - an explicit owner-only rationale (`Risk: owner-only` in the issue body
//     or a comment — the policy's "what specifically requires a human:
//     credential, governance, irreversible action"), nor
//   - an implementing pull request (a cross-referenced PR whose body refers
//     to the issue),
//
// it posts ONE note under this sweep's own marker, edited in place as the
// park ages, saying how long the proposal has sat and naming the two ways
// out. The note goes through the write-back gate as
// needs_decision_comment, with the same HiveAppliedPark fact the park
// re-check states. The sweep never un-parks, never labels, never closes and
// never decides: implement-or-decide stays a maintainer's (or the delegate's)
// move — it only makes a parked proposal impossible to miss. The caller
// gates the pass on decisions.gate_proposal.stale_after (default off), so
// nothing runs until an operator opts in.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// gateProposalStaleMarker opens the sweep's one note per gate proposal.
const gateProposalStaleMarker = "<!-- hive:gate-proposal-stale -->"

// gateProposalTitleRE matches the gate-proposal title convention every
// shipped policy uses for the three-of-a-class rule
// ("[architect] Gate proposal: <class>"). Matched on the title only, never
// the body: the class-findings issues a proposal lists must not match.
var gateProposalTitleRE = regexp.MustCompile(`(?i)gate\s+proposal`)

// gateProposalOwnerOnlyRE matches the explicit owner-only rationale the
// parking policy asks for ("Risk: owner-only", optionally followed by the
// specifics). Its presence means the proposal already carries its explicit
// human decision and is not the sweep's business.
var gateProposalOwnerOnlyRE = regexp.MustCompile(`(?i)risk:\s*owner-only`)

// GateProposalSweepConfig scopes one pass.
type GateProposalSweepConfig struct {
	// Repos are the repositories to read, as the park re-check lists them.
	Repos []string
	// StaleAfter is the configured age (decisions.gate_proposal.stale_after);
	// a pass with StaleAfter <= 0 does nothing.
	StaleAfter time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// GateProposalSweepResult reports one pass.
type GateProposalSweepResult struct {
	Posted  int      `json:"posted"`
	Updated int      `json:"updated"`
	Held    int      `json:"held"`
	Skipped int      `json:"skipped"`
	Items   []string `json:"items,omitempty"`
}

// SweepStaleGateProposals surfaces every open gate proposal parked for a
// person longer than cfg.StaleAfter with no owner-only rationale and no
// implementing pull request. See the file comment.
func (c *Client) SweepStaleGateProposals(ctx context.Context, cfg GateProposalSweepConfig) (*GateProposalSweepResult, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	if cfg.StaleAfter <= 0 {
		return &GateProposalSweepResult{}, nil
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	result := &GateProposalSweepResult{}
	label := c.needsDecisionLabel()
	var firstErr error
	for _, repoRef := range cfg.Repos {
		owner, repo := c.splitRepo(repoRef)
		if owner == "" || repo == "" {
			continue
		}
		issues, err := c.listOpenIssuesWithLabel(ctx, owner, repo, label)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, issue := range issues {
			if issue == nil || issue.IsPullRequest() {
				continue
			}
			if err := c.sweepStaleGateProposal(ctx, owner, repo, issue, label, cfg.StaleAfter, now(), result); err != nil {
				if c.logger != nil {
					c.logger.Warn("gate-proposal stale sweep skipped issue", "repo", repo, "issue", issue.GetNumber(), "error", err)
				}
				result.Skipped++
			}
		}
	}
	return result, firstErr
}

// sweepStaleGateProposal handles one parked issue: skip everything that is
// not a stale gate proposal, then post or refresh the note.
func (c *Client) sweepStaleGateProposal(ctx context.Context, owner, repo string, issue *gh.Issue, label string, staleAfter time.Duration, now time.Time, result *GateProposalSweepResult) error {
	number := issue.GetNumber()
	if !gateProposalTitleRE.MatchString(issue.GetTitle()) {
		result.Skipped++
		return nil
	}
	events, err := c.listIssueTimelineAll(ctx, owner, repo, number)
	if err != nil {
		return err
	}
	start, parkedBy := parkStartFrom(events, c.isDecisionParkLabel)
	if start.IsZero() {
		result.Skipped++
		return nil
	}
	age := now.Sub(start)
	if age < staleAfter {
		result.Skipped++
		return nil
	}
	comments, err := c.listIssueComments(ctx, owner, repo, number)
	if err != nil {
		return err
	}
	if gateProposalOwnerOnlyRationale(issue, comments) || gateProposalHasImplementer(events, owner+"/"+repo, number) {
		result.Skipped++
		return nil
	}
	note := gateProposalStaleNote(label, age)
	item := c.WritebackItemForIssue(Issue{Number: number, Author: safeGetLogin(issue.GetUser()), Labels: issueLabelNames(issue.Labels), CreatedAt: issue.GetCreatedAt().Time})
	item.HiveAppliedPark = c.parkHiveApplied(parkedBy, item.Labels, events)
	for _, cm := range comments {
		if cm == nil || !c.isHiveAccount(cm.GetUser()) || !strings.Contains(cm.GetBody(), gateProposalStaleMarker) {
			continue
		}
		if cm.GetBody() == note {
			result.Skipped++
			return nil
		}
		if d := c.WritebackAllowed(owner+"/"+repo, item, writeback.KindNeedsDecisionComment, note); !d.Allowed {
			c.noteGateProposalStaleHeld(owner, repo, number, item.HiveAppliedPark, d)
			result.Held++
			return nil
		}
		if _, _, err := c.client.Issues.EditComment(ctx, owner, repo, cm.GetID(), &gh.IssueComment{Body: gh.Ptr(note)}); err != nil { // writeback:gated
			return fmt.Errorf("editing stale gate-proposal note on %s/%s#%d: %w", owner, repo, number, err)
		}
		result.Updated++
		result.Items = append(result.Items, fmt.Sprintf("%s/%s#%d", owner, repo, number))
		c.recordWriteAudit(AuditActionGateProposalStaleNoted, hiveWriteMeta(),
			WriteTarget{Repo: owner + "/" + repo, Number: number},
			"outcome", auditOutcomeUpdated, "parked_since", start.UTC().Format(time.RFC3339))
		if c.logger != nil {
			c.logger.Info("GATE-PROPOSAL-STALE", "repo", repo, "issue", number, "parked_since", start.UTC().Format(time.RFC3339), "action", "updated")
		}
		return nil
	}
	if d := c.WritebackAllowed(owner+"/"+repo, item, writeback.KindNeedsDecisionComment, note); !d.Allowed {
		c.noteGateProposalStaleHeld(owner, repo, number, item.HiveAppliedPark, d)
		result.Held++
		return nil
	}
	if _, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(note)}); err != nil { // writeback:gated
		return fmt.Errorf("posting stale gate-proposal note on %s/%s#%d: %w", owner, repo, number, err)
	}
	result.Posted++
	result.Items = append(result.Items, fmt.Sprintf("%s/%s#%d", owner, repo, number))
	c.recordWriteAudit(AuditActionGateProposalStaleNoted, hiveWriteMeta(),
		WriteTarget{Repo: owner + "/" + repo, Number: number},
		"outcome", auditOutcomeCreated, "parked_since", start.UTC().Format(time.RFC3339))
	if c.logger != nil {
		c.logger.Info("GATE-PROPOSAL-STALE", "repo", repo, "issue", number, "parked_since", start.UTC().Format(time.RFC3339), "action", "created")
	}
	return nil
}

// noteGateProposalStaleHeld logs that the write-back gate refused the note,
// once per issue and reason (the same hold memory the park re-check uses).
func (c *Client) noteGateProposalStaleHeld(owner, repo string, number int, hiveApplied bool, d writeback.Decision) {
	if c.WritebackGate() != nil && c.WritebackGate().NoteHeld(owner+"/"+repo, number, writeback.KindNeedsDecisionComment, d.Reason) && c.logger != nil {
		c.logger.Log(context.Background(), writebackHoldLevel(d.Reason), "gate-proposal stale note held by writeback gate",
			"repo", repo, "issue", number, "reason", d.Reason, "detail", d.Detail, "hive_applied_park", hiveApplied)
	}
}

// gateProposalOwnerOnlyRationale reports whether the issue already carries
// the explicit owner-only rationale: `Risk: owner-only` in the body or any
// comment. A comment anywhere suppresses the note: suppression is the safe
// direction, and a maintainer adding the rationale after the park is exactly
// the explicit human decision the rule asks for.
func gateProposalOwnerOnlyRationale(issue *gh.Issue, comments []*gh.IssueComment) bool {
	if issue != nil && gateProposalOwnerOnlyRE.MatchString(issue.GetBody()) {
		return true
	}
	for _, cm := range comments {
		if cm != nil && gateProposalOwnerOnlyRE.MatchString(cm.GetBody()) {
			return true
		}
	}
	return false
}

// gateProposalHasImplementer reports whether a pull request is already
// implementing the proposal: any cross-referenced PR whose body refers to
// the issue ("Refs #N", a closing keyword, "part of", …) counts, whatever
// its state — a closed-unmerged PR still shows the lane dispatched, and the
// sweep only decides whether to nudge, never whether the work succeeded.
func gateProposalHasImplementer(events []*gh.Timeline, issueRepo string, number int) bool {
	for _, ev := range events {
		if ev == nil || !strings.EqualFold(ev.GetEvent(), "cross-referenced") {
			continue
		}
		src := ev.GetSource()
		if src == nil || src.Issue == nil || !src.Issue.IsPullRequest() {
			continue
		}
		is := src.Issue
		repo := is.GetRepository().GetFullName()
		if repo == "" {
			continue
		}
		if parkRefersTo(is.GetBody(), repo, issueRepo, number) {
			return true
		}
	}
	return false
}

// gateProposalStaleNote renders the note. It is deterministic for one park
// start and one age in whole days, so an unchanged pass edits nothing.
func gateProposalStaleNote(label string, age time.Duration) string {
	days := int(age / (24 * time.Hour))
	sat := "less than a day"
	if days > 0 {
		sat = strconv.Itoa(days) + " day"
		if days != 1 {
			sat += "s"
		}
	}
	var b strings.Builder
	b.WriteString(gateProposalStaleMarker)
	fmt.Fprintf(&b, "\n**This gate proposal has been parked for a maintainer (`%s`) for %s with no owner-only rationale and no implementing pull request.**\n\n", label, sat)
	b.WriteString("A gate proposal must implement-or-decide, not park: either dispatch a fix lane to implement it (a maintainer can reply `/hive decision <instructions>` to un-park it as ordinary actionable work), or record what specifically requires a human (credential, governance, irreversible action) by adding `Risk: owner-only` to this issue.\n\n")
	b.WriteString("This note does not un-park the issue: the choice stays with a maintainer. Hive refreshes this note only while the proposal is parked with neither an owner-only rationale nor an implementing pull request.")
	return b.String()
}
