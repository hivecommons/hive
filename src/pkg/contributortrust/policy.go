package contributortrust

import (
	"fmt"
	"strings"
	"time"
)

// Action is one contributor MCP tool, as the policy sees it.
type Action string

const (
	// Read-only tools. They are rate-limited but never stopped by the kill
	// switch, so a stopped agent can still see that it is stopped.
	ActionListTasks   Action = "list_tasks"
	ActionWhoami      Action = "whoami"
	ActionUsageStatus Action = "usage_status"

	// Mutating tools. Each maps to a GitHub label, comment or link write.
	ActionClaim         Action = "claim_task"
	ActionHeartbeat     Action = "heartbeat"
	ActionReportBlocked Action = "report_blocked"
	ActionSubmit        Action = "submit_work"
	ActionRelease       Action = "release_task"
	ActionReportUsage   Action = "report_usage"
	ActionFileIssue     Action = "file_issue"
	ActionSetLabels     Action = "set_labels"

	// Authorities no tier has. They are listed so a request for one is
	// refused and audited rather than treated as unknown.
	ActionMerge   Action = "merge"
	ActionPublish Action = "publish"
	ActionSign    Action = "sign"
	ActionDeploy  Action = "deploy"
)

// Mutating reports whether the action writes to GitHub or to the queue.
func (a Action) Mutating() bool {
	switch a {
	case ActionListTasks, ActionWhoami, ActionUsageStatus:
		return false
	}
	return true
}

// Forbidden reports whether the action is an authority no tier grants.
func (a Action) Forbidden() bool {
	switch a {
	case ActionMerge, ActionPublish, ActionSign, ActionDeploy:
		return true
	}
	return false
}

// WindsDown reports whether the action only shrinks the agent's footprint
// (releasing a claim, reporting it blocked). The kill switch lets these
// through so a stopped agent can hand its work back instead of having its
// claims reaped as abandoned and counted as strikes.
func (a Action) WindsDown() bool {
	switch a {
	case ActionRelease, ActionReportBlocked:
		return true
	}
	return false
}

// ActionTierChange is not a tool: it is the audit-only action under which
// Policy.RecordTierChange logs a promotion or demotion.
const ActionTierChange Action = "tier_change"

// Labels the guardrails key on.
const (
	// LabelApprovedDirection marks an issue a maintainer approved for
	// agents; newcomers may only claim these, and no agent may add it.
	LabelApprovedDirection = "approved-direction"
	// LabelNeedsTriage marks an issue nobody has triaged yet.
	LabelNeedsTriage = "needs-triage"
	// LabelNeedsHuman marks an issue reserved for people.
	LabelNeedsHuman = "needs-human"
)

// securityLabels are the labels that make an issue sensitive.
var securityLabels = []string{"security", "kind/security", "area/security"}

// protectedLabels are labels no agent may add or remove through any tool:
// the maintainer statements (approved-direction, needs-human, hold), the
// triage and security markers the claim guardrails key on, and the Prow
// merge gates. Removing one would let an agent claim what the guardrails
// refuse or merge its own PR; adding one would let it approve itself.
var protectedLabels = []string{
	LabelApprovedDirection, LabelNeedsHuman, LabelNeedsTriage,
	"hold", "lgtm", "approved", "approve",
	"security", "kind/security", "area/security",
}

// protectedLabelPrefixes are label families no agent may touch: the stage
// state machine (#25286), merge-method and merge-blocking labels belong to
// the server and the maintainers.
var protectedLabelPrefixes = []string{"stage/", "do-not-merge", "merge-method/", "tide/", "hive-", "adoption/"}

// DefaultAllowedLabelPrefixes are the label families set_labels may add when
// Caps.AllowedLabels does not list the label itself: classification an
// agent can honestly supply about an issue it works.
var DefaultAllowedLabelPrefixes = []string{"kind/", "area/"}

// ProtectedLabel reports whether l is a label no agent may add or remove.
func ProtectedLabel(l string) bool {
	l = strings.ToLower(strings.TrimSpace(l))
	for _, p := range protectedLabels {
		if l == p {
			return true
		}
	}
	for _, p := range protectedLabelPrefixes {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	return false
}

// DefaultFilingsPerDay is the per-agent cap on new issues filed per rolling
// day when Caps.FilingsPerDay is not set.
const DefaultFilingsPerDay = 10

// MaxFilingsPerDay bounds the configured filing cap.
const MaxFilingsPerDay = 1000

// Caps are the operator-tunable limits. Zero fields take the defaults.
type Caps struct {
	// FilingsPerDay is how many issues one agent may file per rolling day.
	FilingsPerDay int `yaml:"filings_per_day,omitempty" json:"filings_per_day,omitempty"`
	// ClaimCaps overrides the per-tier concurrent claim cap; a missing or
	// non-positive entry keeps the tier's built-in cap. An override may
	// lower a cap but never raise it above the tier's built-in value.
	ClaimCaps map[Tier]int `yaml:"claim_caps,omitempty" json:"claim_caps,omitempty"`
	// AllowedLabels are exact labels set_labels may add on top of
	// DefaultAllowedLabelPrefixes. A protected label listed here is still
	// refused: the allow-list can widen classification, never authority.
	AllowedLabels []string `yaml:"allowed_labels,omitempty" json:"allowed_labels,omitempty"`
}

// MayAddLabel reports whether set_labels may add l under c.
func (c Caps) MayAddLabel(l string) bool {
	if ProtectedLabel(l) {
		return false
	}
	if hasLabel(c.AllowedLabels, l) {
		return true
	}
	l = strings.ToLower(strings.TrimSpace(l))
	for _, p := range DefaultAllowedLabelPrefixes {
		if strings.HasPrefix(l, p) && len(l) > len(p) {
			return true
		}
	}
	return false
}

// ClaimCap is the effective concurrent claim cap for t under c.
func (c Caps) ClaimCap(t Tier) int {
	limit := t.ClaimCap()
	if v, ok := c.ClaimCaps[t]; ok && v > 0 && v < limit {
		return v
	}
	return limit
}

func (c Caps) filingsPerDay() int {
	switch {
	case c.FilingsPerDay <= 0:
		return DefaultFilingsPerDay
	case c.FilingsPerDay > MaxFilingsPerDay:
		return MaxFilingsPerDay
	}
	return c.FilingsPerDay
}

// Request is one tool call the MCP server wants authorized.
type Request struct {
	// Agent is the sponsor/agent identity (e.g. hanthor/muse).
	Agent string
	// ClientKey is the rate-limit key for the caller; the agent identity
	// when empty. Unauthenticated calls pass the client address.
	ClientKey string
	// Repo is the owner/repo the action targets, if any.
	Repo string
	// Issue is the issue or PR number the action targets, if any.
	Issue int
	// Action is the tool.
	Action Action
	// Record is the agent's history as the server stores it. When set, the
	// tier is derived from it with Evaluate and Tier is ignored, so a
	// caller cannot assert a tier its record does not earn. An integrator
	// that leaves it nil must set Tier from Evaluate itself.
	Record *Record
	// Tier is the agent's current tier; see Record.
	Tier Tier
	// ActiveClaims is how many claims the agent holds right now.
	ActiveClaims int
	// FilingsToday is how many issues the agent filed in the last day.
	FilingsToday int
	// IssueLabels are the labels on the target issue.
	IssueLabels []string
	// Labels are the labels the action wants to add.
	Labels []string
	// RemoveLabels are the labels the action wants to remove.
	RemoveLabels []string
	// Note is the agent's free-text note, if any.
	Note string
	// Now is the decision time; time.Now when zero.
	Now time.Time
}

func (r Request) key() string {
	if r.ClientKey != "" {
		return r.ClientKey
	}
	return r.Agent
}

// Decision is the policy's answer.
type Decision struct {
	// Allowed is true when the server may perform the action. In dry-run
	// mode it stays true and DryRun says not to write.
	Allowed bool
	// DryRun is true when the action passed every check but the policy is
	// in dry-run mode: record it, write nothing.
	DryRun bool
	// Reason explains a refusal.
	Reason string
	// RetryAfter is set on rate-limit refusals.
	RetryAfter time.Duration
	// Note is the agent's note after scrubbing; publish this, never the
	// original.
	Note string
	// NoteRedactions is how many spans ScrubNote masked.
	NoteRedactions int
	// Entry is the audit record written for this decision.
	Entry AuditEntry
}

// Policy is the server-side gate: tiers and caps, the kill switch, the rate
// limiter and the audit log, evaluated in that order of severity for every
// request. Construct it with New.
type Policy struct {
	Caps    Caps
	DryRun  bool
	Limiter *Limiter
	Kill    *KillSwitch
	Audit   *Audit
}

// New returns a policy with the given caps and rate limits and fresh
// kill-switch and audit state. dryRun makes every allowed decision a
// dry-run.
func New(caps Caps, limits RateLimits, dryRun bool) *Policy {
	return &Policy{
		Caps:    caps,
		DryRun:  dryRun,
		Limiter: NewLimiter(limits),
		Kill:    NewKillSwitch(),
		Audit:   NewAudit(0),
	}
}

// Authorize decides r. Every call is audited, including refusals, and every
// refusal counts toward the caller's abuse cooldown.
func (p *Policy) Authorize(r Request) Decision {
	now := r.Now
	if now.IsZero() {
		now = time.Now()
	}
	if r.Record != nil {
		r.Tier = Evaluate(*r.Record, now)
	}
	note, redactions := ScrubNote(r.Note)
	d := Decision{Note: note, NoteRedactions: redactions}

	reason, retry := p.check(r, note, now)
	switch {
	case reason != "":
		d.Reason = reason
		d.RetryAfter = retry
		if !strings.HasPrefix(reason, rateLimitPrefix) {
			// Rate-limit refusals already counted in the limiter.
			p.Limiter.Penalize(r.key(), now)
		}
	case p.DryRun:
		d.Allowed = true
		d.DryRun = true
	default:
		d.Allowed = true
	}
	d.Entry = p.Audit.Record(AuditEntry{
		At:      now,
		Agent:   r.Agent,
		Repo:    r.Repo,
		Issue:   r.Issue,
		Action:  r.Action,
		Tier:    r.Tier,
		Outcome: d.outcome(),
		Reason:  d.Reason,
		Note:    note,
	})
	return d
}

// RecordTierChange compares the tier previously recorded for agent with the
// one rec earns at now and, when they differ, writes an audit entry under
// ActionTierChange whose Tier is the new tier and whose Reason names the old
// one and the record that caused it. It returns the change and whether one
// was recorded. The server calls it whenever it re-evaluates an agent (after
// a merge, a reap, a sponsorship grant), so every promotion and demotion is
// queryable like any decision.
func (p *Policy) RecordTierChange(agent string, previous Tier, rec Record, now time.Time) (TierChange, bool) {
	if now.IsZero() {
		now = time.Now()
	}
	ch, ok := Diff(previous, rec, now)
	if !ok {
		return ch, false
	}
	verb := "demoted"
	if ch.Promotion {
		verb = "promoted"
	}
	p.Audit.Record(AuditEntry{
		At:      now,
		Agent:   agent,
		Action:  ActionTierChange,
		Tier:    ch.To,
		Outcome: OutcomeAllowed,
		Reason:  fmt.Sprintf("%s from %s to %s (merged %d, recent strikes %d, sponsored %v)", verb, ch.From, ch.To, rec.MergedPRs, rec.RecentStrikes(now), rec.Sponsored),
	})
	return ch, true
}

func (d Decision) outcome() Outcome {
	switch {
	case !d.Allowed:
		return OutcomeDenied
	case d.DryRun:
		return OutcomeDryRun
	}
	return OutcomeAllowed
}

// rateLimitPrefix starts every rate-limit reason so Authorize can tell them
// from guardrail refusals without a second return value.
const rateLimitPrefix = "rate limit: "

func reasonRateLimited(retry time.Duration) string {
	if retry <= 0 {
		return ""
	}
	return rateLimitPrefix + "retry after " + retry.Round(time.Second).String()
}

// check returns the refusal reason, or "" when the request passes. retry is
// set only for rate-limit refusals.
func (p *Policy) check(r Request, note string, now time.Time) (reason string, retry time.Duration) {
	if r.Action.Forbidden() {
		return fmt.Sprintf("%s is not an authority any contributor tier grants (merge, publish, signing and production stay with maintainers)", r.Action), 0
	}
	if v := p.Limiter.Allow(r.key(), r.Action.Mutating(), now); !v.Allowed {
		retry = v.RetryAfter
		if retry <= 0 {
			retry = time.Second
		}
		return reasonRateLimited(retry), retry
	}
	if !r.Action.Mutating() {
		return "", 0
	}
	if s, ok := p.Kill.Stopped(r.Agent, r.Repo); ok && !r.Action.WindsDown() {
		return fmt.Sprintf("stopped by %s (%s): %s", s.By, s.Scope(), s.Reason), 0
	}
	if hasLabel(r.Labels, LabelApprovedDirection) {
		return "approved-direction is granted by a maintainer; an agent cannot add it to its own task", 0
	}
	if l, ok := firstProtected(r.Labels); ok {
		return fmt.Sprintf("label %q is set by maintainers or by the hive; an agent cannot add it", l), 0
	}
	if l, ok := firstProtected(r.RemoveLabels); ok {
		return fmt.Sprintf("label %q is set by maintainers or by the hive; an agent cannot remove it", l), 0
	}
	switch r.Action {
	case ActionClaim:
		return p.checkClaim(r, note), 0
	case ActionSetLabels:
		for _, l := range r.Labels {
			if !p.Caps.MayAddLabel(l) {
				return fmt.Sprintf("label %q is not on the set_labels allow-list (%s prefixes%s)", strings.TrimSpace(l), strings.Join(DefaultAllowedLabelPrefixes, ", "), allowedSuffix(p.Caps.AllowedLabels)), 0
			}
		}
	case ActionFileIssue:
		if limit := p.Caps.filingsPerDay(); r.FilingsToday >= limit {
			return fmt.Sprintf("filing cap reached: %d issues per day", limit), 0
		}
	}
	return "", 0
}

func (p *Policy) checkClaim(r Request, note string) string {
	if limit := p.Caps.ClaimCap(r.Tier); r.ActiveClaims >= limit {
		return fmt.Sprintf("claim cap reached: %s tier holds at most %d open claim(s)", r.Tier, limit)
	}
	sensitive := hasLabel(r.IssueLabels, LabelNeedsHuman)
	for _, l := range securityLabels {
		sensitive = sensitive || hasLabel(r.IssueLabels, l)
	}
	if sensitive && !r.Tier.MayClaimSensitive() {
		return fmt.Sprintf("needs-human and security issues need the %s tier", TierMaintainerSponsored)
	}
	if hasLabel(r.IssueLabels, LabelNeedsTriage) {
		if !r.Tier.MayClaimNeedsTriage() {
			return fmt.Sprintf("needs-triage issues need the %s tier", TierMaintainerSponsored)
		}
		if strings.TrimSpace(note) == "" {
			return "a needs-triage claim needs a note saying why the issue is ready to work"
		}
	}
	if r.Tier.ApprovedDirectionOnly() && !hasLabel(r.IssueLabels, LabelApprovedDirection) {
		return fmt.Sprintf("%s tier may only claim issues labelled %s", r.Tier, LabelApprovedDirection)
	}
	return ""
}

func firstProtected(labels []string) (string, bool) {
	for _, l := range labels {
		if ProtectedLabel(l) {
			return strings.TrimSpace(l), true
		}
	}
	return "", false
}

func allowedSuffix(extra []string) string {
	if len(extra) == 0 {
		return ""
	}
	return " or " + strings.Join(extra, ", ")
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), want) {
			return true
		}
	}
	return false
}
