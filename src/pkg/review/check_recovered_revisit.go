package review

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// A review of another bot's PR can ask for changes only because a check the
// base requires was red when it ran: the head's one build died on a network
// error before any build step, and the review said to re-run it and confirm
// it passes. The hive never pushes to that bot's branch (fixPushAllowed), so
// the fix is withheld, and a verdict settles its head until the head moves.
// A person re-runs the check and it passes, but nothing reviews the head
// again: the review's own condition is met and nobody reads it, and the PR
// waits for its maintainers to close it or for the bot's next version.
//
// The planner re-asks such a head once (FixDispatchExcludedRevisitCheckRecovered)
// when every required check it saw red at the verdict has passed since and no
// required check is red or still running. Whether a check was red when the
// review ran is read from structured CI evidence only, never from the
// review's text: the check's latest run on the head completed failure or
// timed_out no later than the verdict arrived (verdictArrivedAt), and the
// snapshot that shows it was taken after that, so no later run had replaced
// it when the review ran. The snapshot holds only the latest run per check,
// so the red is noted while it is the latest (CheckRecoveredRevisit.Checks)
// and the recovery is a later snapshot whose run of that check completed
// success after the verdict arrived. A check already green when the review
// ran notes nothing, so a review that asked for changes to the code is not
// asked again.
//
// The verdict's time is when its reports reached the relay, not the
// aggregate's RecordedAt: every collect restamps RecordedAt (it is the
// retention clock), so against it a snapshot is never taken after the
// verdict and a record would be reset every cycle.

// RequiredCheckRun is one run, on a PR's current head, of a check the base
// requires (github.PRCIActivity.ChecksForRequired): its state and conclusion
// as the CI snapshot read them, and when it completed (zero when it has not,
// or when the snapshot did not say).
type RequiredCheckRun struct {
	Name        string
	State       string
	Conclusion  string
	CompletedAt time.Time
}

// CheckRecoveredRevisit is the per-head record behind the re-review: the
// verdict it is about (VerdictAt, verdictArrivedAt), the required checks that
// were red when that verdict arrived, when they were first seen so
// (ObservedAt), when the one re-review's first kick was planned (RevisitAt,
// zero until a kick is), what the re-review has kicked so far (Kicked), and
// when it ended (AnsweredAt). A head with RevisitAt set is never asked
// again once it ends, whatever the re-review says, and nothing in Kicked is
// ever kicked twice; a new head is a new record.
type CheckRecoveredRevisit struct {
	Repo       string               `json:"repo"`
	Number     int                  `json:"number"`
	HeadSHA    string               `json:"head_sha,omitempty"`
	VerdictAt  time.Time            `json:"verdict_at"`
	Checks     []string             `json:"checks,omitempty"`
	ObservedAt time.Time            `json:"observed_at"`
	RevisitAt  time.Time            `json:"revisit_at,omitzero"`
	Kicked     []CheckRecoveredKick `json:"kicked,omitempty"`
	AnsweredAt time.Time            `json:"answered_at,omitzero"`
}

// CheckRecoveredKick is one unit the re-review kicked: a perspective, one
// review head's ask of it (Head), or the heads' decision on it (Decision).
type CheckRecoveredKick struct {
	Perspective Perspective `json:"perspective"`
	Head        string      `json:"head,omitempty"`
	Decision    bool        `json:"decision,omitempty"`
}

// otherBotFixWithheldHead reports the head withholdFix records with the
// other-bot exclusion (FixDispatchExcludedOtherBotAuthor): no fix may be
// pushed, another bot owns the branch, and no supersede adoption moved the
// fixes to the hive's copy. A person's PR, a contributor's and the hive's
// own are never one.
func otherBotFixWithheldHead(pr PullRequest, opts DispatchOptions) bool {
	return !fixPushAllowed(pr, opts) && !pr.SupersededByHive && proposeFixesBotAuthor(pr, opts) != ""
}

// verdictArrivedAt is when agg's verdict reached the relay: the newest of its
// report receipts, or FirstRecorded for an aggregate that carries none. It
// does not move when an unchanged verdict is collected again.
func verdictArrivedAt(agg Aggregate) time.Time {
	var latest time.Time
	for _, r := range agg.ReportReceipts {
		if r.ReceivedAt.After(latest) {
			latest = r.ReceivedAt
		}
	}
	if latest.IsZero() {
		return agg.FirstRecorded()
	}
	return latest
}

// checkRecoveredAnswered reads how far the asked head's re-review has come.
// answered are the perspectives with a report that answers a dispatch
// planned at or after the ask (its receipt's DispatchedAt is not before
// rec.RevisitAt) and reached the relay after it: a plain report or a
// decision, never a review head's report alone, and never an advisory or
// queue-mode review, which has no dispatch of its own. A perspective the
// re-review already kicked (rec.Kicked) counts as answered too: the relay
// stamps no dispatch time on a report recorded before the kick was marked
// delivered, and such an answer, or one that never comes, must not get the
// perspective asked a second time. deliveredHeads are the review heads
// kicked per perspective, for the same reason. reported are the
// perspectives answered by a report alone (checkRecoveredReported). done is
// every perspective the head is owed (checkRecoveredOwed) answered or
// kicked, with no row the re-review dispatched still pending.
func (p *DispatchPlan) checkRecoveredAnswered(pr PullRequest, agg Aggregate, rec CheckRecoveredRevisit, opts DispatchOptions) (answered map[Perspective]Verdict, deliveredHeads map[Perspective][]string, reported map[Perspective]bool, done bool) {
	reported = checkRecoveredReported(agg, rec)
	for persp := range reported {
		if answered == nil {
			answered = map[Perspective]Verdict{}
		}
		answered[persp] = agg.Perspectives[persp]
	}
	kickedHeadsOnly := map[Perspective]bool{}
	for _, k := range rec.Kicked {
		if strings.TrimSpace(k.Head) != "" && !k.Decision {
			if deliveredHeads == nil {
				deliveredHeads = map[Perspective][]string{}
			}
			if !slices.Contains(deliveredHeads[k.Perspective], k.Head) {
				deliveredHeads[k.Perspective] = append(deliveredHeads[k.Perspective], k.Head)
			}
			kickedHeadsOnly[k.Perspective] = true
			continue
		}
		if answered == nil {
			answered = map[Perspective]Verdict{}
		}
		if _, ok := answered[k.Perspective]; !ok {
			answered[k.Perspective] = agg.Perspectives[k.Perspective]
		}
	}
	for _, persp := range checkRecoveredOwed(agg, opts) {
		if _, ok := answered[persp]; !ok && !kickedHeadsOnly[persp] {
			return answered, deliveredHeads, reported, false
		}
	}
	for _, row := range p.State.Pending {
		if samePRHead(row.Repo, row.Number, row.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) && !row.Dispatched.Before(rec.RevisitAt) {
			return answered, deliveredHeads, reported, false
		}
	}
	return answered, deliveredHeads, reported, true
}

// checkRecoveredReported are the perspectives with a report that answers
// the re-review's own dispatch (checkRecoveredAnswered's receipt rule).
func checkRecoveredReported(agg Aggregate, rec CheckRecoveredRevisit) map[Perspective]bool {
	out := map[Perspective]bool{}
	for _, r := range agg.ReportReceipts {
		if r.DispatchedAt.IsZero() || r.DispatchedAt.Before(rec.RevisitAt) || !r.ReceivedAt.After(rec.RevisitAt) {
			continue
		}
		if strings.TrimSpace(r.Head) != "" && !r.Decided {
			continue
		}
		out[r.Perspective] = true
	}
	return out
}

// CheckRecoveredEnd is a head whose re-review ended THIS cycle: the head's
// verdict then (Verdict), and of the perspectives it was owed, how many
// answered the re-review's own dispatch and how many did not (only kicked:
// an answer the relay recorded without a dispatch time, none at all, or one
// the verdict ended the re-review before). The caller logs each one.
type CheckRecoveredEnd struct {
	Repo       string
	Number     int
	HeadSHA    string
	Verdict    Verdict
	Answered   int
	KickedOnly int
}

// endCheckRecovered ends rec's re-review now (AnsweredAt) and lists the end
// for the caller to log, counting the owed perspectives in reported as
// answered and the rest as only kicked.
func (p *DispatchPlan) endCheckRecovered(rec *CheckRecoveredRevisit, pr PullRequest, agg Aggregate, opts DispatchOptions, reported map[Perspective]bool, now time.Time) {
	rec.AnsweredAt = now
	end := CheckRecoveredEnd{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Verdict: agg.Verdict}
	for _, persp := range checkRecoveredOwed(agg, opts) {
		if reported[persp] {
			end.Answered++
		} else {
			end.KickedOnly++
		}
	}
	p.CheckRecoveredEnded = append(p.CheckRecoveredEnded, end)
}

// checkRecoveredRevisitDue reports whether pr's current head, whose verdict
// is agg, is due its one re-review after a recovered required check, and
// keeps the head's record in p.State.CheckRecovered. It does not spend the
// ask: markCheckRecoveredAsked does, once a kick for the head is planned, so
// a cycle with no slot or no free reviewer asks again next cycle. Once
// asked, the head stays due until every perspective it is owed has answered
// the re-review (checkRecoveredAnswered, then AnsweredAt), so a re-review
// asked one perspective at a time, or whose reviewer is busy or died, goes
// on under the usual in-flight guard and pending TTL; after that it is never
// due again. answered are the perspectives the re-review already has or
// kicked, and deliveredHeads the review heads it kicked, for the planner to
// count as delivered so nothing is asked twice. cutoff is
// the in-flight guard's line: when the verdict being redone arrived, as the
// record kept it, so the re-review's own answers never move it past the
// rows still in flight.
//
// A re-review the head's verdict takes out of this path (an approve, a
// requires_human, a reject, a security or person signal, a head the hive
// now owns) ends there and then: the record is closed and logged with that
// verdict, so it is never picked up again if the head later returns to
// changes_requested.
func (p *DispatchPlan) checkRecoveredRevisitDue(pr PullRequest, agg Aggregate, opts DispatchOptions, now time.Time) (due bool, cutoff time.Time, answered map[Perspective]Verdict, deliveredHeads map[Perspective][]string) {
	i := checkRecoveredIndex(p.State.CheckRecovered, pr)
	askOpen := i >= 0 && !p.State.CheckRecovered[i].RevisitAt.IsZero() && p.State.CheckRecovered[i].AnsweredAt.IsZero()
	if agg.Verdict != VerdictChangesRequested || !otherBotFixWithheldHead(pr, opts) || securityAskedForChanges(agg) {
		if askOpen {
			rec := &p.State.CheckRecovered[i]
			p.endCheckRecovered(rec, pr, agg, opts, checkRecoveredReported(agg, *rec), now)
		}
		return false, time.Time{}, nil, nil
	}
	verdictAt := verdictArrivedAt(agg)
	if verdictAt.IsZero() {
		return false, time.Time{}, nil, nil
	}
	if i >= 0 && !p.State.CheckRecovered[i].RevisitAt.IsZero() {
		rec := &p.State.CheckRecovered[i]
		if !askOpen {
			return false, time.Time{}, nil, nil
		}
		answered, deliveredHeads, reported, done := p.checkRecoveredAnswered(pr, agg, *rec, opts)
		if done {
			p.endCheckRecovered(rec, pr, agg, opts, reported, now)
			return false, time.Time{}, nil, nil
		}
		return true, rec.VerdictAt, answered, deliveredHeads
	}
	if i >= 0 && !p.State.CheckRecovered[i].VerdictAt.Equal(verdictAt) {
		// Another verdict replaced the one the record was read against:
		// what was red then says nothing about this one.
		p.State.CheckRecovered = append(p.State.CheckRecovered[:i], p.State.CheckRecovered[i+1:]...)
		i = -1
	}
	redAtVerdict, settled := requiredChecksAtVerdict(pr, verdictAt)
	if len(redAtVerdict) > 0 {
		if i < 0 {
			p.State.CheckRecovered = append(p.State.CheckRecovered, CheckRecoveredRevisit{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, VerdictAt: verdictAt, ObservedAt: now})
			i = len(p.State.CheckRecovered) - 1
		}
		for _, name := range redAtVerdict {
			if !slices.Contains(p.State.CheckRecovered[i].Checks, name) {
				p.State.CheckRecovered[i].Checks = append(p.State.CheckRecovered[i].Checks, name)
			}
		}
	}
	if !settled || i < 0 || len(p.State.CheckRecovered[i].Checks) == 0 {
		return false, time.Time{}, nil, nil
	}
	for _, name := range p.State.CheckRecovered[i].Checks {
		if !requiredCheckPassedAfter(pr.RequiredChecks, name, verdictAt) {
			return false, time.Time{}, nil, nil
		}
	}
	return true, verdictAt, nil, nil
}

// securityAskedForChanges reports a verdict whose security perspective did
// not approve. A security finding is never re-asked because a build went
// green: the re-review would ask it from scratch, and its softer answer
// would replace the finding (KeepsPriorReport lets a re-review asked after
// it do so). In a changes_requested aggregate a security requires_human
// already reads changes_requested (markRequiresHumanPerspectivesAsChangesRequested)
// and a reject makes the aggregate a reject; all three are refused anyway.
//
// A head the security review routed to a person is refused the same way,
// read from the aggregate's own records of it: SecurityRoutedToPerson (the
// security report returned requires_human), a HumanSummaries entry the
// security perspective wrote (SecurityRequiresHumanSummary), and a decision
// question for a person (DecisionRequested), whoever asked it, since a
// green build answers no question put to a person.
func securityAskedForChanges(agg Aggregate) bool {
	switch agg.Perspectives[PerspectiveSecurity] {
	case VerdictChangesRequested, VerdictRequiresHuman, VerdictReject:
		return true
	}
	if agg.SecurityRoutedToPerson || agg.DecisionRequested {
		return true
	}
	for _, summary := range agg.HumanSummaries {
		if SecurityRequiresHumanSummary(summary) {
			return true
		}
	}
	return false
}

// checkRecoveredOwed is what the re-review must hear from: the perspectives
// the head's verdict recorded it was owed (agg.Owed) that the hive still
// asks, else every perspective it asks. One switched off since is never
// asked again, so it never holds the head open.
func checkRecoveredOwed(agg Aggregate, opts DispatchOptions) []Perspective {
	configured := opts.Perspectives.List()
	var owed []Perspective
	for _, persp := range agg.Owed {
		if slices.Contains(configured, persp) {
			owed = append(owed, persp)
		}
	}
	if len(owed) == 0 {
		return configured
	}
	return owed
}

// markCheckRecoveredAsked records the review kicks planned this cycle for
// each head in due (keyed by checkRecoveredKey) in its record's Kicked, one
// unit per perspective a kick covers, so none is kicked twice. The first
// kick spends the head's one ask: RevisitAt is set and the head is listed
// for the caller to log. A due head with no kick (no slot, no free
// reviewer, a model skip) keeps its ask for a later cycle.
func (p *DispatchPlan) markCheckRecoveredAsked(due map[string]bool, now time.Time) {
	if len(due) == 0 {
		return
	}
	kicks := map[string][]DispatchKick{}
	for _, k := range p.ReviewKicks {
		key := checkRecoveredKey(k.Repo, k.Number, k.HeadSHA)
		kicks[key] = append(kicks[key], k)
	}
	for i := range p.State.CheckRecovered {
		rec := &p.State.CheckRecovered[i]
		key := checkRecoveredKey(rec.Repo, rec.Number, rec.HeadSHA)
		if !due[key] || len(kicks[key]) == 0 || !rec.AnsweredAt.IsZero() {
			continue
		}
		for _, k := range kicks[key] {
			for _, persp := range kickPerspectives(k) {
				unit := CheckRecoveredKick{Perspective: persp, Head: strings.TrimSpace(k.Head), Decision: k.Decision}
				if !slices.Contains(rec.Kicked, unit) {
					rec.Kicked = append(rec.Kicked, unit)
				}
			}
		}
		if rec.RevisitAt.IsZero() {
			rec.RevisitAt = now
			p.CheckRecoveredRevisits = append(p.CheckRecoveredRevisits, *rec)
		}
	}
}

func checkRecoveredKey(repo string, number int, head string) string {
	return fmt.Sprintf("%s#%d:%s", strings.ToLower(strings.TrimSpace(repo)), number, strings.ToLower(strings.TrimSpace(head)))
}

// requiredChecksAtVerdict reads pr's required check runs against a verdict
// that arrived at verdictAt. redAtVerdict names the checks whose run
// completed failure or timed_out no later than verdictAt, in a snapshot
// taken no earlier than verdictAt (pr.RequiredChecksObservedAt): the run was
// still the check's latest after the verdict, so it was when the review ran.
// settled is false while any required run is not completed or did not
// conclude green (requiredCheckGreen: a cancelled, stale or action_required
// run is red too, though only failure and timed_out are noted as the red);
// a run that is not completed (queued, running, stuck, waiting on a
// deployment approval, or "unknown" because its producer is not the one the
// policy pins) keeps the head from being re-asked.
func requiredChecksAtVerdict(pr PullRequest, verdictAt time.Time) (redAtVerdict []string, settled bool) {
	observedAfter := !pr.RequiredChecksObservedAt.IsZero() && !pr.RequiredChecksObservedAt.Before(verdictAt)
	settled = true
	for _, run := range pr.RequiredChecks {
		if run.State != "completed" {
			settled = false
			continue
		}
		if !requiredCheckGreen(run.Conclusion) {
			settled = false
		}
		if !requiredCheckFailed(run.Conclusion) {
			continue
		}
		if observedAfter && !run.CompletedAt.IsZero() && !run.CompletedAt.After(verdictAt) && !slices.Contains(redAtVerdict, run.Name) {
			redAtVerdict = append(redAtVerdict, run.Name)
		}
	}
	return redAtVerdict, settled
}

// requiredCheckFailed is the conclusions the dashboard's re-run row and the
// merge-request relay read as a failed check: failure and timed_out. A
// cancelled, stale or action_required run is red but not failed.
func requiredCheckFailed(conclusion string) bool {
	return conclusion == "failure" || conclusion == "timed_out"
}

// requiredCheckGreen is the conclusions a settled head may carry on every
// required run: success, neutral and skipped.
func requiredCheckGreen(conclusion string) bool {
	return conclusion == "success" || conclusion == "neutral" || conclusion == "skipped"
}

// requiredCheckPassedAfter reports whether every run of the required check
// name on the head completed success after verdictAt, and there is one. A
// re-run that concludes neutral or skipped is not evidence the failure was
// transient (the job may simply not have run), so only success re-asks.
func requiredCheckPassedAfter(runs []RequiredCheckRun, name string, verdictAt time.Time) bool {
	seen := false
	for _, run := range runs {
		if run.Name != name {
			continue
		}
		if run.State != "completed" || run.Conclusion != "success" || !run.CompletedAt.After(verdictAt) {
			return false
		}
		seen = true
	}
	return seen
}

func checkRecoveredIndex(items []CheckRecoveredRevisit, pr PullRequest) int {
	for i, r := range items {
		if samePRHead(r.Repo, r.Number, r.HeadSHA, pr.Repo, pr.Number, pr.HeadSHA) {
			return i
		}
	}
	return -1
}
