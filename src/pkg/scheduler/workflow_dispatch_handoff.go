package scheduler

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Whether a hand-off started (hivecommons/hive#18749).
//
// A kick that landed says only that the agent was told. The agent can
// decline (an advisory session asked to open a pull request does, and is
// right to), or end its turn having done nothing, and a record that counted
// the delivery as the hand-off would hide that for good: once per item and
// state, nothing retries. So a delivered hand-off is recorded as pending and
// reviewed on later passes, while the item is still in the state it was
// handed off in, against the deliverable the model requires for that state:
//
//   - a profile that opens a pull request: the item leaves the state when
//     the pull request covers it, so an item still in the state has no
//     deliverable yet;
//   - a reviewing profile: its comment moves the item's updated_at past the
//     hand-off.
//
// An item that left the state settles its hand-off as started
// (WorkflowHandoffLeftState).
//
// The hand-off is not started when the agent may not do what the profile
// needs (a record from before the resolver checked that), when the agent
// declined, when its turn ended and the deliverable has not shown up within
// WorkflowHandoffGrace, or, with no word on the turn at all, within
// WorkflowHandoffCeiling. A hand-off that was not started is planned again
// for a different agent; when no other agent qualifies, for the same agent
// once a doubling cooldown has passed (hivecommons/hive#20877). After
// WorkflowHandoffRetryPolicy.MaxAttempts hand-offs in all the item is parked
// with WorkflowHandoffParkLabel and one comment, and waits for the owner's
// "Send to <profile>", which starts the count over.

// Hand-off statuses (WorkflowDispatchEntry.Status).
const (
	// WorkflowHandoffPending: the kick landed; the deliverable is awaited.
	WorkflowHandoffPending = "handed_off"
	// WorkflowHandoffStarted: the deliverable showed up.
	WorkflowHandoffStarted = "started"
	// WorkflowHandoffNotStarted: the agent declined or did not act.
	WorkflowHandoffNotStarted = "not_started"
)

// WorkflowDispatchMaxAttempts is the default bound on the hand-offs of one
// item and state to agents that could do the work, the first included
// (workflow.dispatch.handoff_retry.max_attempts). Past it the item is parked
// for the owner.
const WorkflowDispatchMaxAttempts = config.DefaultWorkflowHandoffMaxAttempts

// WorkflowHandoffLastOutputMaxRunes bounds the agent output a not-started
// record keeps (WorkflowDispatchEntry.LastOutput).
const WorkflowHandoffLastOutputMaxRunes = 600

// workflowHandoffBackoffMaxDoublings stops the cooldown doubling long before
// a time.Duration could overflow; MaxCooldown caps it well before that.
const workflowHandoffBackoffMaxDoublings = 16

// WorkflowHandoffRetryPolicy is workflow.dispatch.handoff_retry in effect
// (hivecommons/hive#20877): how many hand-offs of one item and state are
// made in all, and how long a retry to the same agent waits.
type WorkflowHandoffRetryPolicy struct {
	MaxAttempts int
	// Cooldown is the wait before the first retry to the same agent; it
	// doubles with every attempt already made, up to MaxCooldown.
	Cooldown    time.Duration
	MaxCooldown time.Duration
}

// DefaultWorkflowHandoffRetryPolicy is the policy of a hive that sets
// nothing.
func DefaultWorkflowHandoffRetryPolicy() WorkflowHandoffRetryPolicy {
	return WorkflowHandoffRetryPolicyFrom(config.WorkflowHandoffRetryConfig{})
}

// WorkflowHandoffRetryPolicyFrom is the policy a config block sets.
func WorkflowHandoffRetryPolicyFrom(r config.WorkflowHandoffRetryConfig) WorkflowHandoffRetryPolicy {
	return WorkflowHandoffRetryPolicy{MaxAttempts: r.EffectiveMaxAttempts(), Cooldown: r.EffectiveCooldown(), MaxCooldown: r.EffectiveMaxCooldown()}
}

// withDefaults fills unset fields, so a zero policy behaves like the default.
func (p WorkflowHandoffRetryPolicy) withDefaults() WorkflowHandoffRetryPolicy {
	def := DefaultWorkflowHandoffRetryPolicy()
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = def.MaxAttempts
	}
	if p.Cooldown <= 0 {
		p.Cooldown = def.Cooldown
	}
	if p.MaxCooldown <= 0 {
		p.MaxCooldown = def.MaxCooldown
	}
	if p.MaxCooldown < p.Cooldown {
		p.MaxCooldown = p.Cooldown
	}
	return p
}

// Backoff is the wait before handing the item back to the same agent after
// attempts hand-offs: Cooldown, doubled for every attempt past the first,
// capped at MaxCooldown.
func (p WorkflowHandoffRetryPolicy) Backoff(attempts int) time.Duration {
	p = p.withDefaults()
	d := p.Cooldown
	for i := 1; i < attempts && i < workflowHandoffBackoffMaxDoublings && d < p.MaxCooldown; i++ {
		d *= 2
	}
	if d > p.MaxCooldown {
		return p.MaxCooldown
	}
	return d
}

// SameAgentRetryAt is when a hand-off that was not started may go back to
// the same agent: the backoff after the time it was found not started.
func (p WorkflowHandoffRetryPolicy) SameAgentRetryAt(e WorkflowDispatchEntry) time.Time {
	return e.ReasonDecidedAt().Add(p.Backoff(e.Attempts))
}

// WorkflowHandoffGrace is how long after the agent's turn ended the
// deliverable may still show up (the pull-request relay opens the pull
// request after the turn, and the item is read from a cache).
const WorkflowHandoffGrace = 15 * time.Minute

// WorkflowHandoffCeiling is how long a hand-off may stay pending when
// nothing is known about the agent's turn (a restart forgets it).
const WorkflowHandoffCeiling = 2 * time.Hour

// Retryable reports whether the hand-off was not started and may be made
// again automatically under the default policy.
func (e WorkflowDispatchEntry) Retryable() bool {
	return e.RetryableUnder(DefaultWorkflowHandoffRetryPolicy())
}

// RetryableUnder is Retryable with the hive's configured policy.
func (e WorkflowDispatchEntry) RetryableUnder(p WorkflowHandoffRetryPolicy) bool {
	return e.Status == WorkflowHandoffNotStarted && e.Attempts < p.withDefaults().MaxAttempts
}

// Exhausted reports whether the hand-off was not started and no automatic
// attempt is left under p: the item is the owner's (WorkflowHandoffParkComment).
// A hand-off to an agent that could never do the work counts no attempt, so
// it is never exhausted on its own.
func (e WorkflowDispatchEntry) Exhausted(p WorkflowHandoffRetryPolicy) bool {
	return e.Status == WorkflowHandoffNotStarted && e.Attempts > 0 && !e.RetryableUnder(p)
}

// Settled reports whether nothing more will be learned about the hand-off
// from reviewing it.
func (e WorkflowDispatchEntry) Settled() bool {
	return e.Status == WorkflowHandoffStarted || e.Status == WorkflowHandoffNotStarted
}

// WorkflowHandoffEvidence is what a pass knows about a recorded hand-off
// whose item is still in the state it was handed off in.
type WorkflowHandoffEvidence struct {
	Now time.Time
	// Unqualified says why the recorded agent may not do what the profile
	// needs ("" when it may).
	Unqualified string
	// Reviews is true when the deliverable is a comment on the item, false
	// when it is a pull request.
	Reviews bool
	// ItemUpdatedAt is the item's updated_at as last read.
	ItemUpdatedAt time.Time
	// Declined is the line the agent ended the hand-off's turn on when it
	// declined, asked what to do or reported nothing produced.
	Declined string
	// TurnEndedAt is when the hand-off's turn was seen to be over; zero
	// while it runs or when nothing is known.
	TurnEndedAt time.Time
	// LastOutput is the tail of the agent's final screen for the hand-off's
	// turn, already scrubbed; empty when unknown. It is kept on a
	// not-started record (WorkflowDispatchEntry.LastOutput).
	LastOutput string
}

// ReviewWorkflowHandoff decides what the evidence says about a recorded
// hand-off. It returns the record to store and whether it changed.
func ReviewWorkflowHandoff(e WorkflowDispatchEntry, ev WorkflowHandoffEvidence) (WorkflowDispatchEntry, bool) {
	if e.Settled() {
		return e, false
	}
	deliverable := "opening the pull request"
	if ev.Reviews {
		deliverable = "commenting on the item"
	}
	notStarted := func(reason string, counts bool) (WorkflowDispatchEntry, bool) {
		e.Status, e.Reason = WorkflowHandoffNotStarted, reason
		e.LastOutput = boundLastOutput(ev.LastOutput)
		if e.LastOutput == "" {
			e.LastOutput = boundLastOutput(ev.Declined)
		}
		e = stampReason(e, ev.Now)
		if counts {
			if e.Attempts < 1 {
				e.Attempts = 1
			}
			e.Tried = appendUnique(e.Tried, e.Agent)
		} else {
			// The agent could never have done it: the hand-off is no
			// attempt, and the agent is free to be picked once it can.
			if e.Attempts > 0 {
				e.Attempts--
			}
			e.Tried = without(e.Tried, e.Agent)
		}
		at := ev.Now
		e.CheckedAt = &at
		return e, true
	}
	started := func() (WorkflowDispatchEntry, bool) {
		e.Status, e.Reason, e.LastOutput = WorkflowHandoffStarted, "", ""
		e = clearReason(e)
		at := ev.Now
		e.CheckedAt = &at
		return e, true
	}
	if ev.Unqualified != "" {
		return notStarted(e.Agent+" "+ev.Unqualified, false)
	}
	if ev.Declined != "" {
		return notStarted(fmt.Sprintf("%s declined the hand-off: %s", e.Agent, declineReason(ev.Declined)), true)
	}
	turnOver := !ev.TurnEndedAt.IsZero() && !ev.TurnEndedAt.Before(e.At)
	pastCeiling := ev.Now.Sub(e.At) >= WorkflowHandoffCeiling
	if ev.Reviews && (turnOver || pastCeiling) && ev.ItemUpdatedAt.After(e.At) {
		return started()
	}
	if turnOver {
		if ev.Now.Sub(ev.TurnEndedAt) < WorkflowHandoffGrace {
			return e, false
		}
		return notStarted(fmt.Sprintf("%s ended its turn without %s", e.Agent, deliverable), true)
	}
	if pastCeiling {
		return notStarted(fmt.Sprintf("%s did not finish %s within %s of the hand-off", e.Agent, deliverable, WorkflowHandoffCeiling), true)
	}
	return e, false
}

// WorkflowHandoffLeftState is the record of an undecided hand-off whose item
// is no longer in the state it was handed off in: the deliverable landed (a
// pull request covers the issue) or a person moved the item on. Either way
// the hand-off is over, and if the item ever returns to the state (a
// discarded draft) it is not handed off again on its own: that retry is a
// person's choice.
func WorkflowHandoffLeftState(e WorkflowDispatchEntry, now time.Time) WorkflowDispatchEntry {
	e.Status, e.Reason, e.LastOutput = WorkflowHandoffStarted, "", ""
	e = clearReason(e)
	e.CheckedAt = &now
	return e
}

// NextWorkflowDispatchEntry is the record a new hand-off of the same key
// writes when its kick lands: pending, with the attempts and agents of the
// hand-offs before it carried over.
func NextWorkflowDispatchEntry(e WorkflowDispatchEntry, prior *WorkflowDispatchEntry) WorkflowDispatchEntry {
	e.Status, e.Reason, e.CheckedAt = WorkflowHandoffPending, "", nil
	e.LastOutput, e.ParkedAt = "", nil
	e = clearReason(e)
	e.Attempts, e.Tried = 1, []string{e.Agent}
	if prior != nil {
		e.Attempts = prior.Attempts + 1
		e.Tried = appendUnique(append([]string(nil), prior.Tried...), e.Agent)
	}
	return e
}

// NotStarted returns the hand-offs that were not started, by reference.
func (l *WorkflowDispatchLog) NotStarted() []WorkflowDispatchEntry {
	var out []WorkflowDispatchEntry
	for _, e := range l.Entries() {
		if e.Status == WorkflowHandoffNotStarted {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

// WorkflowHandoffNext says what happens to a hand-off that was not started,
// under the default policy.
func WorkflowHandoffNext(e WorkflowDispatchEntry) string {
	return WorkflowHandoffNextUnder(e, DefaultWorkflowHandoffRetryPolicy())
}

// WorkflowHandoffNextUnder says what happens to a hand-off that was not
// started, under p.
func WorkflowHandoffNextUnder(e WorkflowDispatchEntry, p WorkflowHandoffRetryPolicy) string {
	p = p.withDefaults()
	if e.RetryableUnder(p) {
		back := "back to " + e.Agent
		if e.Agent == "" {
			back = "back to the same agent"
		}
		return fmt.Sprintf("the hive hands it to another agent that qualifies, else %s after %s (attempt %d of %d)",
			back, HandoffAge(p.Backoff(e.Attempts)), e.Attempts+1, p.MaxAttempts)
	}
	return fmt.Sprintf("left for the owner after %d hand-offs (labeled %s): Send to %s on the item's row", e.Attempts, WorkflowHandoffParkLabel, strings.TrimSpace(e.Profile))
}

// WorkflowHandoffParkLabel is the label an item whose hand-offs ran out is
// parked with: the hive's existing needs-human park (escalation.NeedsHumanLabel,
// which a test keeps equal), so every lane already leaves it alone.
const WorkflowHandoffParkLabel = "needs-human"

// WorkflowHandoffParkComment is the one comment posted on an item whose
// hand-offs ran out (hivecommons/hive#20877): how many were not started, the
// last reason and what the agent last showed, and how to send it again.
func WorkflowHandoffParkComment(e WorkflowDispatchEntry) string {
	var b strings.Builder
	profile := strings.TrimSpace(e.Profile)
	fmt.Fprintf(&b, "The hive handed this item to the `%s` profile %d times and the hand-off was not started", profile, e.Attempts)
	if len(e.Tried) > 0 {
		b.WriteString(" (agents: " + backtickJoin(e.Tried) + ")")
	}
	b.WriteString(", so it stops retrying and labels the item `" + WorkflowHandoffParkLabel + "`.\n\n")
	// Agent text goes in code spans and blocks, where GitHub neither links a
	// mention nor renders markup.
	if r := strings.TrimSpace(e.Reason); r != "" {
		b.WriteString("Last reason: `" + strings.ReplaceAll(r, "`", "'") + "`\n\n")
	}
	if out := strings.TrimSpace(e.LastOutput); out != "" {
		b.WriteString("What the agent last showed:\n\n```text\n" + strings.ReplaceAll(out, "```", "'''") + "\n```\n\n")
	}
	fmt.Fprintf(&b, "To try again, fix what stopped the agent and use **Send to %s** on this item's row in the dashboard's Activity Monitor. That starts the attempt count over. Removing `%s` alone does not resend it.", profile, WorkflowHandoffParkLabel)
	return b.String()
}

// boundLastOutput trims agent output to WorkflowHandoffLastOutputMaxRunes,
// keeping the end (where a turn's conclusion is).
func boundLastOutput(s string) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= WorkflowHandoffLastOutputMaxRunes {
		return s
	}
	return "…" + strings.TrimSpace(string(r[len(r)-WorkflowHandoffLastOutputMaxRunes+1:]))
}

// declineMarkerRe matches the stand-down marker a declining agent's line
// opens with (WorkflowDeclineMarker, after any bullet).
var declineMarkerRe = regexp.MustCompile(`(?i)^[^a-z0-9]*stand(?:ing)?[ -]down[^a-z0-9]*`)

// declineReason is the agent's line without the marker it opens with. The
// reason is repeated in the retry's prompt, where a line that happened to
// start with the marker would read as the next agent standing down.
func declineReason(line string) string {
	reason := strings.TrimSpace(declineMarkerRe.ReplaceAllString(strings.TrimSpace(line), ""))
	if reason == "" {
		return "it stood down without a reason"
	}
	return reason
}

func appendUnique(list []string, s string) []string {
	if s == "" {
		return list
	}
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

func without(list []string, s string) []string {
	var out []string
	for _, x := range list {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}
