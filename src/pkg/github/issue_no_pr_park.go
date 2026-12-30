package github

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// A hive agent that answers an issue without a pull request ("no code
// change can fix this; owner's call") is told to park it through
// `hive-open-issue comment … --needs-decision`. When it posts a plain
// comment instead, nothing parks the issue: it stays at 010 "waiting for the
// scanner to pick it up" while the scanner, having answered, never comes
// back — off Your Turn and with no `/hive` options (hivecommons/hive#16947,
// Danathar/atomic-image-builder#834 sat there five days).
//
// The issue stage sweep is the safety net. An issue at 010 that has stalled
// there (no movement for the stage's dwell), has no claim, PR or children,
// is not held, and whose newest word is the hive's own agent speaking after
// the issue reached 010, is parked for the owner the way the relay parks a
// `--needs-decision` comment: a note with the options, the decision label
// and the Parked fact. The unpark sweep then posts the "What to reply" menu,
// and the issue is on Your Turn. Waiting for the stall keeps the net off an
// issue an agent is still working: a claim or a PR in that time stages it
// elsewhere.

// noPRParkMarker tags the hive's park note, so a second pass over the same
// stall does not post it again.
const noPRParkMarker = "<!-- hive:no-pr-park -->"

// noPRParkRecheck bounds how often one stalled 010 issue has its comments
// read: the stall persists for days, and every read is an API call.
const noPRParkRecheck = time.Hour

// noPRParkChecks remembers when each stalled issue was last looked at.
type noPRParkChecks struct {
	mu   sync.Mutex
	at   map[string]time.Time
	held map[string]string
}

// due reports whether key may be checked at now, and records the check.
func (n *noPRParkChecks) due(key string, now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if last, ok := n.at[key]; ok && now.Sub(last) < noPRParkRecheck {
		return false
	}
	if n.at == nil {
		n.at = map[string]time.Time{}
	}
	n.at[key] = now
	return true
}

// noteHeld records that the write-back gate refused the park of key for
// reason, and reports whether that is news: the first refusal of key, or a
// reason other than the one last noted.
func (n *noPRParkChecks) noteHeld(key, reason string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if last, ok := n.held[key]; ok && last == reason {
		return false
	}
	if n.held == nil {
		n.held = map[string]string{}
	}
	n.held[key] = reason
	return true
}

// forgetHeld drops what noteHeld kept for key, because the gate allowed the
// park.
func (n *noPRParkChecks) forgetHeld(key string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.held, key)
}

// noPRParkCandidate: an actionable issue nothing is working on.
func noPRParkCandidate(in IssueStageInput) bool {
	return in.Bucket == "" && in.ClaimKind == "" && in.ClaimedBy == "" && !in.PRStarted && in.Claim == nil &&
		!in.Held && !in.DelegatesWork && (in.Children == nil || in.Children.Total == 0)
}

// hiveMachineryComment reports whether body is one of the hive's own
// bookkeeping comments (status card, menus, notes): any `<!-- hive:… -->`
// marker other than the origin stamp an agent's relayed comment carries.
func hiveMachineryComment(body string) bool {
	rest := body
	for {
		i := strings.Index(rest, "<!-- hive:")
		if i < 0 {
			return false
		}
		if !strings.HasPrefix(rest[i:], "<!-- hive:origin ") {
			return true
		}
		rest = rest[i+len("<!-- hive:"):]
	}
}

// noPRParkNote is the park note: why the issue waits on the owner, and the
// options the "What to reply" menu offers.
func noPRParkNote(answerURL string) string {
	answer := "answered this issue"
	if u := strings.TrimSpace(answerURL); u != "" {
		answer = "[answered this issue](" + u + ")"
	}
	return noPRParkMarker + "\n" +
		"**Parked for your decision.** The hive " + answer + " without opening a pull request, and nothing has moved here since. " +
		"It will not pick the issue up again on its own, so the next step is yours.\n\n" +
		"Option A: close it; nothing in this repository needs to change.\n" +
		"Option B: keep it open and send the hive back to it with your instructions (`/hive decision <instructions>`).\n"
}

// parkUnansweredNoPRIssue parks in for the owner when its newest word is the
// hive agent's answer posted after the issue reached 010 (rec.EnteredAt).
// Reports whether it parked. The caller has checked the stage (010), the
// stall and noPRParkCandidate.
func (c *Client) parkUnansweredNoPRIssue(ctx context.Context, in IssueStageInput, rec stagelabels.Record, now time.Time) (bool, error) {
	owner, name := c.splitRepo(in.Repo)
	key := stagelabels.Key(owner+"/"+name, in.Number)
	if !c.noPRParkChecks.due(key, now) {
		return false, nil
	}
	comments, err := c.listIssueComments(ctx, owner, name, in.Number)
	if err != nil {
		return false, err
	}
	answerURL, answerBody, noted := "", "", false
	var newest time.Time
	for _, cm := range comments {
		if cm == nil {
			continue
		}
		body, at := cm.GetBody(), cm.GetCreatedAt().Time
		if c.isHiveAccount(cm.GetUser()) && strings.Contains(body, noPRParkMarker) && !at.Before(rec.EnteredAt) {
			noted = true
		}
		if c.isHiveAccount(cm.GetUser()) && hiveMachineryComment(body) {
			continue
		}
		if at.Before(newest) {
			continue
		}
		newest = at
		answerURL, answerBody = "", ""
		if c.isHiveAccount(cm.GetUser()) && !at.Before(rec.EnteredAt) {
			answerBody = body
			answerURL = cm.GetHTMLURL()
			if answerURL == "" {
				answerURL = "#issuecomment-" + fmt.Sprint(cm.GetID())
			}
		}
	}
	if answerURL == "" {
		// Nobody spoke, a person spoke last, or the hive's word predates
		// this stay at 010: the scanner's move stands.
		return false, nil
	}
	// An answer that says the issue waits for another item, or that lists
	// work still to do, is not the owner's to decide: it stays at 010 for an
	// agent (hivecommons/hive#28739).
	if why := c.noPRAnswerLeavesAgentWork(ctx, in.Repo, in.Number, answerBody); why != "" {
		if c.logger != nil {
			c.logger.Debug("issue stage labels: no-PR park skipped; the hive's answer leaves work for an agent",
				"repo", in.Repo, "issue", in.Number, "why", why)
		}
		return false, nil
	}
	note := noPRParkNote(answerURL)
	item := c.WritebackItemForIssue(Issue{Number: in.Number, Author: in.Author, AuthorIsHuman: in.AuthorIsHuman, Labels: in.Labels})
	if d := c.WritebackAllowed(in.Repo, item, writeback.KindNeedsDecisionComment, note); !d.Allowed {
		if c.noPRParkChecks.noteHeld(key, d.Reason) && c.logger != nil {
			c.logger.Log(ctx, writebackHoldLevel(d.Reason), "issue stage labels: no-PR park held by writeback gate",
				"repo", in.Repo, "issue", in.Number, "reason", d.Reason, "detail", d.Detail)
		}
		return false, nil
	}
	c.noPRParkChecks.forgetHeld(key)
	// An issue the hive answered and nobody moved is the hive's to move:
	// under the one rule (hivecommons/hive#27691) this park is the hand-off
	// to the adjudicator and then the stuck state, never a question.
	ctx, _, admitted := c.ParkForPerson(ctx, in.Repo, in.Number, ParkIntent{
		Producer: "no-pr-park",
		Facts:    askpolicy.Facts{Kind: askpolicy.KindIssue, WorkerFailed: true},
		Tried:    askpolicy.StepsSpent(),
	})
	if !admitted {
		return false, nil
	}
	// The note first: it carries the options the menu offers, and a retry
	// after a failed park finds it and parks without posting it again.
	if !noted {
		if err := c.CreateIssueComment(ctx, in.Repo, in.Number, note); err != nil { // writeback:gated
			return false, err
		}
	}
	// The park itself, as the relay's --needs-decision comment does it.
	_, parkLabel, _ := c.partitionStageRequestLabels([]string{c.needsDecisionLabel()})
	if !stagelabels.IsStageLabel(strings.ToLower(parkLabel)) {
		if err := c.AddLabels(ctx, in.Repo, in.Number, []string{parkLabel}); err != nil { // writeback:gated
			return false, err
		}
	}
	if err := c.StageFacts().Parked(ctx, c.IssueStageRef(in.Repo, in.Number), parkLabel); err != nil {
		return false, err
	}
	if err := c.verifyIssueParkLanded(ctx, in.Repo, in.Number, parkLabel); err != nil {
		return false, err
	}
	return true, nil
}

// noPRWorkLeftRE matches an answer that names work still to do: a status
// report's "Still to do", "remaining work", "what is left".
var noPRWorkLeftRE = regexp.MustCompile(`(?i)\bstill to do\b|\bleft to do\b|\bremaining (?:work|steps?|tasks?|parts?|items?)\b|\bwhat(?:'s| is)? (?:remains|left)\b|\bwork (?:is )?(?:still )?left\b|\bthe rest (?:waits?|is waiting|still needs)\b|\bnot (?:yet )?done\b|\b(?:keep|leave) (?:this|the) issue open\b`)

// noPRAnswerLeavesAgentWork says why the hive's answer body leaves the issue
// to an agent rather than to the owner, or "" when it does not:
//
//   - it says the issue waits for an issue or pull request ("waits for
//     #951"). While that item is open the issue is nobody's to decide; once
//     it is closed the waiting work is the agent's to pick up again;
//   - it lists work still to do ("Still to do", "the rest waits").
//
// A blocker whose state cannot be read counts as open: the issue is not
// put in front of a person on a read failure, and the next check (an hour
// on) reads it again.
func (c *Client) noPRAnswerLeavesAgentWork(ctx context.Context, repo string, number int, body string) string {
	if strings.TrimSpace(body) == "" {
		return ""
	}
	var waits []BlockedRef
	if refs := parseBlockedOnRefs(body); len(refs) > 0 {
		for _, r := range refs {
			waits = append(waits, BlockedRef{Repo: r.repo, Number: r.number}.In(repo))
		}
	} else {
		waits = blockedProseRefs(repo, PlainOneLine(body, 0)).Refs
	}
	closed := ""
	for _, ref := range waits {
		if ref.Number == number && strings.EqualFold(ref.Repo, repo) {
			continue
		}
		state, err := c.BlockedRefStateOf(ctx, ref)
		if err != nil || state == BlockedRefOpen {
			return "waits for open " + ref.String()
		}
		if closed == "" {
			closed = "waited for " + ref.String() + ", now closed; the work is an agent's again"
		}
	}
	if closed != "" {
		return closed
	}
	if m := noPRWorkLeftRE.FindString(body); m != "" {
		return "lists work left (" + strings.ToLower(m) + ")"
	}
	return ""
}
