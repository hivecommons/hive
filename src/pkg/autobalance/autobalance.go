// Package autobalance suggests, deterministically, how the hive should move
// agent cadences between governor modes so the classes of agents produce,
// reduce and check work at rates that do not overwhelm the operator.
//
// It is deliberately not a model: the same inputs always yield the same
// suggestion, every rule is a named constant, and the package never applies
// anything. The dashboard surfaces a suggestion at most once per interval,
// and only when the state fingerprint changed, so a steady hive stays
// silent (hivecommons/hive#22459).
//
// Every lane is exactly one of three kinds: it produces work (opens issues and
// pull requests), drains work (merges, closes, verifies or advances it), or
// checks work (reviews or gates it without changing the queue). Flow balance
// may only ever recommend PAUSING a produce lane: pausing a drain or check
// lane cannot lower a queue that only that lane can empty.
package autobalance

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Effect is what one agent class does to the work queue. The three values are
// the three lane kinds: Produces opens work, Resolves drains it, Gates checks
// it.
type Effect string

const (
	// Produces (lane kind: produce) agents add items to the queue
	// (proposals, findings, reports).
	Produces Effect = "produces"
	// Resolves (lane kind: drain) agents remove, close, merge or advance
	// items (decisions, dedupe, CI fixes, verification).
	Resolves Effect = "resolves"
	// Gates (lane kind: check) agents judge work without changing the queue
	// (reviews, watchdogs).
	Gates Effect = "gates"
)

// roleEffects is the static lane-kind table. It is the single source of truth
// for the built-in defaults: config.DefaultQueueEffect reads it through
// RoleEffect, and a per-agent queue_effect in hive.yaml (hivecommons/hive#22460)
// is layered on top through Input.Effects without touching the rules.
//
// Every lane is classified explicitly, with the reason where it is not
// obvious. Replica-suffixed names ("scanner-2") resolve through the same
// base-name normalisation as EffectOf.
var roleEffects = map[string]Effect{
	// Produce lanes: opening work is what grows the queue, so these are the
	// only lanes flow balance may pause in surge.
	"strategist": Produces, // proposes goals, plans and follow-up work
	"outreach":   Produces, // opens outreach and follow-up work
	"architect":  Produces, // files design work and RFCs
	"quality":    Produces, // files quality findings as issues
	"sec-check":  Produces, // files security findings as issues
	"redteam":    Produces, // files adversarial findings as issues
	"telemetry":  Produces, // files telemetry findings and reports
	// guide and operations were classed check and drain. Their turns file
	// issues (documentation gaps, operational findings), which is what grows
	// the queue, so the owner classed both as producers
	// (hivecommons/hive#26131): Drain mode holds them and flow balance may
	// pause them in surge.
	"guide":      Produces, // files documentation and guide gaps as issues
	"operations": Produces, // files operational findings as issues

	// Drain lanes: these empty or advance the queue, so they must never be
	// paused to relieve a deep queue.
	"scanner":       Resolves, // verifies and closes completed work: without it the queue does not drain
	"adjudicator":   Resolves, // decides escalated items and closes them
	"dedupe":        Resolves, // merges duplicate reports and closes them
	"ci-maintainer": Resolves, // repairs CI so pull requests can merge

	// Check lanes: these judge work without changing the queue.
	"reviewer":     Gates, // reviews pull requests
	"final-review": Gates, // final review gate
	"supervisor":   Gates, // watches lanes and gates their progress
}

// UnknownEffect is what an unclassified agent reports.
const UnknownEffect Effect = "unknown"

// neverPause names lanes flow balance must never recommend pausing, even if an
// operator's queue_effect override calls them producers. The scanner verifies
// and closes completed work; with it paused the queue cannot drain, so pausing
// it is never a way out of a deep queue. Replicas ("scanner-2", "scanner-3")
// inherit this through base-name normalisation.
var neverPause = map[string]bool{
	"scanner": true,
}

// EffectOf returns the queue effect of an agent's role. An agent whose name
// carries a replica suffix ("scanner-2") resolves to its base role.
func EffectOf(name string) Effect {
	if e, ok := staticLaneKind(name); ok {
		return e
	}
	return UnknownEffect
}

// staticLaneKind returns the built-in lane kind for name, resolving a replica
// suffix the same way EffectOf does. ok is false for an unclassified name.
func staticLaneKind(name string) (Effect, bool) {
	if e, ok := roleEffects[name]; ok {
		return e, true
	}
	if base, replica := splitReplica(name); replica {
		e, ok := roleEffects[base]
		return e, ok
	}
	return UnknownEffect, false
}

// splitReplica splits an agent name at its first dash. ok is false when the
// name carries no replica suffix.
func splitReplica(name string) (string, bool) {
	if base, _, ok := strings.Cut(name, "-"); ok {
		return base, true
	}
	return name, false
}

// isNeverPause reports whether agent, including a replica-suffixed name, is in
// the never-pause set.
func isNeverPause(name string) bool {
	if neverPause[name] {
		return true
	}
	if base, replica := splitReplica(name); replica {
		return neverPause[base]
	}
	return false
}

// RoleEffect returns the built-in queue effect for key, an agent name or role,
// matched exactly (case and surrounding space ignored). Unlike EffectOf it
// does not strip a replica suffix, so a caller that knows an agent's base name
// and role can resolve each in turn.
func RoleEffect(key string) (Effect, bool) {
	e, ok := roleEffects[strings.ToLower(strings.TrimSpace(key))]
	return e, ok
}

// ClassifiedRoles lists every name or role with a built-in queue effect,
// sorted.
func ClassifiedRoles() []string {
	out := make([]string, 0, len(roleEffects))
	for k := range roleEffects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// CadencePaused reports whether a configured cadence value means paused.
// Mirrors config.Cadence.IsPaused without importing config from here.
func CadencePaused(cadence string) bool {
	switch strings.ToLower(strings.TrimSpace(cadence)) {
	case "pause", "paused", "off", "0", "on demand":
		return true
	}
	return false
}

// Change is one cadence edit the suggestion would make.
type Change struct {
	Agent  string `json:"agent"`
	Mode   string `json:"mode"`
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`
}

// Suggestion is one deterministic recommendation.
type Suggestion struct {
	ID          string    `json:"id"`
	Fingerprint string    `json:"fingerprint"`
	At          time.Time `json:"at"`
	// Summary is the short, user-facing sentence. It names the trigger and the
	// one action, states the same queue quantity the rules tested, and names
	// only lanes that are safe to pause.
	Summary string   `json:"summary,omitempty"`
	Reasons []string `json:"reasons"`
	Changes []Change `json:"changes"`
}

// Input is everything Evaluate needs; it is built from state the hive already
// holds (status depth, your-turn count, the governor cadence map).
type Input struct {
	// Depth is the actionable queue the governor's thresholds apply to: open
	// actionable issues plus pull requests. Evaluate compares this number to
	// SurgeThreshold/QuietThreshold, and every alert states this same number.
	Depth int
	// OpenItems is every open item (issues + PRs), the denominator of the
	// your-turn decision count. It may exceed Depth when held, blocked or
	// outside items are counted; the alert names the denominator.
	OpenItems int
	// NeedsHuman is every your-turn item (issues + PRs) awaiting a decision.
	NeedsHuman int
	// ActionablePRs and BlockedPRs count pull requests that need drain or
	// repair work. When actionable PRs dominate the actionable queue, drain is
	// the bottleneck and pausing producers cannot help.
	ActionablePRs  int
	BlockedPRs     int
	SurgeThreshold int
	BusyThreshold  int
	QuietThreshold int
	NeedsHumanPct  int // advisory threshold in percent of open items
	SurgeMode      string
	BusyMode       string
	Cadences       map[string]map[string]string // agent -> mode -> cadence
	// Effects is each agent's effective queue effect when the caller knows
	// more than the name, such as a configured queue_effect
	// (hivecommons/hive#22460). An agent missing here falls back to EffectOf.
	Effects         map[string]Effect
	Now             time.Time
	Interval        time.Duration
	LastSuggestedAt time.Time
	LastFingerprint string
}

const (
	// DefaultInterval is the minimum spacing between suggestions.
	DefaultInterval = 4 * time.Hour
	// DefaultNeedsHumanPct mirrors the advisory engine's default.
	DefaultNeedsHumanPct = 30
	// fastResolveCadence is what the resolves class runs at when the human
	// queue is over its share.
	fastResolveCadence = "30m"
	// continuous is the reviewer cadence under human-queue pressure.
	continuous = "continuous"
	// drainBottleneckSharePct is the share of the actionable queue that must
	// be pull requests before flow balance reports drain as the bottleneck
	// instead of pausing producers. Pausing producers cannot empty a queue
	// whose weight is pull requests waiting to merge, be repaired or unblock.
	drainBottleneckSharePct = 50
)

// bottleneck says which class is holding the queue back.
type bottleneck int

const (
	bottleneckNone bottleneck = iota
	bottleneckHuman
	bottleneckDrain
)

// Outcome says why Evaluate returned what it did. It lets a caller tell a
// noise-control silence (keep showing what was last said) apart from a state
// that warrants no suggestion at all (drop what was last said).
type Outcome int

const (
	// OutcomeSuggested means the result carries a suggestion.
	OutcomeSuggested Outcome = iota
	// OutcomeUnchanged means the state fingerprint matches the last one, so
	// flow balance stays silent.
	OutcomeUnchanged
	// OutcomeTooSoon means the last suggestion is inside the interval, so
	// flow balance stays silent.
	OutcomeTooSoon
	// OutcomeNothing means the noise controls passed but the state warrants
	// no suggestion: an outstanding suggestion no longer holds.
	OutcomeNothing
)

// Result is Evaluate's answer with the reason behind it.
type Result struct {
	Suggestion  *Suggestion
	Outcome     Outcome
	Fingerprint string
}

// Evaluate returns the suggestion for this state, or nil when nothing should
// change or the noise controls say it is not time to speak. A suggestion may
// carry a summary with no changes: that is how flow balance says the queue is
// drain-bound and there is nothing safe to pause.
func Evaluate(in Input) *Suggestion {
	return EvaluateResult(in).Suggestion
}

// EvaluateResult is Evaluate with the outcome and state fingerprint attached,
// so a caller can clear a stale suggestion when the state stops warranting it.
func EvaluateResult(in Input) Result {
	if in.Interval <= 0 {
		in.Interval = DefaultInterval
	}
	if in.NeedsHumanPct <= 0 {
		in.NeedsHumanPct = DefaultNeedsHumanPct
	}
	band := depthBand(in)
	fp := fingerprint(in, band)
	if in.LastFingerprint != "" && fp == in.LastFingerprint {
		return Result{Outcome: OutcomeUnchanged, Fingerprint: fp} // the state has not moved: stay silent
	}
	if !in.LastSuggestedAt.IsZero() && in.Now.Sub(in.LastSuggestedAt) < in.Interval {
		return Result{Outcome: OutcomeTooSoon, Fingerprint: fp}
	}

	var changes []Change
	var reasons []string
	var summary string

	if band == "quiet" {
		reasons = append(reasons, "queue depth "+itoa(in.Depth)+" is under the quiet threshold "+itoa(in.QuietThreshold))
		for _, agent := range agentsWithEffect(in, Produces) {
			cur := in.Cadences[agent][in.SurgeMode]
			if !CadencePaused(cur) {
				continue
			}
			busy := in.Cadences[agent][in.BusyMode]
			if busy == "" || CadencePaused(busy) {
				continue
			}
			changes = append(changes, Change{Agent: agent, Mode: in.SurgeMode, From: cur, To: busy,
				Reason: "producer restored to its busy cadence now the queue is quiet"})
		}
		if names := changeAgents(changes); len(names) > 0 {
			summary = fmt.Sprintf("Queue depth %d is under the quiet threshold %d - restore producer lanes (%s) to their busy cadence.",
				in.Depth, in.QuietThreshold, strings.Join(names, ", "))
		}
	} else {
		switch in.bottleneck() {
		case bottleneckHuman:
			_, shown, total, _ := in.decisionShare()
			reasons = append(reasons, fmt.Sprintf("%d of %d open items need your decision", shown, total))
			changes = append(changes, in.resolverSpeedups()...)
			if len(changes) > 0 {
				summary = fmt.Sprintf("%d of %d open items need your decision - speeding the drain lanes, no producer pause recommended.",
					shown, total)
			} else {
				summary = fmt.Sprintf("%d of %d open items need your decision - no producer pause recommended.", shown, total)
			}
		case bottleneckDrain:
			// "Drain lanes", never bare "Drain": the hive also has a Drain
			// mode (producer hold), and this says that mode would not help.
			reasons = append(reasons, fmt.Sprintf("drain lanes are the bottleneck: %d PRs actionable, %d blocked", in.ActionablePRs, in.BlockedPRs))
			summary = fmt.Sprintf("Drain lanes are the bottleneck: %d PRs actionable, %d blocked - Drain mode (producer hold) would not help.",
				in.ActionablePRs, in.BlockedPRs)
		default:
			if band == "surge" {
				reasons = append(reasons, "queue depth "+itoa(in.Depth)+" is over the surge threshold "+itoa(in.SurgeThreshold))
				for _, agent := range agentsWithEffect(in, Produces) {
					if !in.mayPause(agent) {
						continue
					}
					cur := in.Cadences[agent][in.SurgeMode]
					if CadencePaused(cur) {
						continue
					}
					changes = append(changes, Change{Agent: agent, Mode: in.SurgeMode, From: cur, To: "pause",
						Reason: "producer paused while the queue is over the surge threshold"})
				}
				if names := pauseAgents(changes); len(names) > 0 {
					summary = fmt.Sprintf("Queue depth %d is over the surge threshold %d - pause producer lanes (%s).",
						in.Depth, in.SurgeThreshold, strings.Join(names, ", "))
				}
			}
		}
	}

	// Structural guard: whatever the table or a configured effect produced,
	// no pause change may name a lane that is not a produce lane. The summary
	// is built from the surviving changes so it cannot name one either.
	changes = dropUnsafePauses(in, changes)
	if len(changes) == 0 && summary == "" {
		return Result{Outcome: OutcomeNothing, Fingerprint: fp}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Agent < changes[j].Agent })
	return Result{
		Suggestion:  &Suggestion{ID: suggestionID(fp, summary, changes), Fingerprint: fp, At: in.Now, Summary: summary, Reasons: reasons, Changes: changes},
		Outcome:     OutcomeSuggested,
		Fingerprint: fp,
	}
}

// depthBand maps the depth to the governor ladder's own bands.
func depthBand(in Input) string {
	switch {
	case in.SurgeThreshold > 0 && in.Depth > in.SurgeThreshold:
		return "surge"
	case in.QuietThreshold >= 0 && in.Depth < in.QuietThreshold:
		return "quiet"
	default:
		return "busy"
	}
}

// decisionShare returns the your-turn proportion of open items as a real
// 0..100 share. The numerator is clamped to the denominator because an
// upstream snapshot can report more your-turn items than open items, and a
// share of open items can never exceed all of them. shown is the clamped count
// and total the denominator, so the message says "N of M open items" rather
// than printing an impossible percentage.
func (in Input) decisionShare() (pct, shown, total int, ok bool) {
	if in.OpenItems <= 0 {
		return 0, 0, 0, false
	}
	shown = in.NeedsHuman
	if shown < 0 {
		shown = 0
	}
	if shown > in.OpenItems {
		shown = in.OpenItems
	}
	return shown * 100 / in.OpenItems, shown, in.OpenItems, true
}

// bottleneck reports which class is holding the queue back. A high your-turn
// share is a human decision bottleneck; an actionable queue dominated by pull
// requests is a drain bottleneck. In either case pausing producers cannot
// empty the queue and flow balance recommends no pause.
func (in Input) bottleneck() bottleneck {
	if pct, _, _, ok := in.decisionShare(); ok && pct >= in.NeedsHumanPct {
		return bottleneckHuman
	}
	if in.Depth > 0 && in.ActionablePRs > 0 && in.ActionablePRs*100 >= in.Depth*drainBottleneckSharePct {
		return bottleneckDrain
	}
	return bottleneckNone
}

// resolverSpeedups raises the drain lanes when the human queue is over its
// share. These are non-pause changes; flow balance never pauses a drain lane.
func (in Input) resolverSpeedups() []Change {
	var out []Change
	for _, agent := range agentsWithEffect(in, Resolves) {
		if agent != "adjudicator" {
			continue
		}
		cur := in.Cadences[agent][in.SurgeMode]
		if CadencePaused(cur) || cur == fastResolveCadence {
			continue
		}
		out = append(out, Change{Agent: agent, Mode: in.SurgeMode, From: cur, To: fastResolveCadence,
			Reason: "human queue over its share"})
	}
	if cur := in.Cadences["reviewer"][in.SurgeMode]; cur != "" && !CadencePaused(cur) && cur != continuous {
		out = append(out, Change{Agent: "reviewer", Mode: in.SurgeMode, From: cur, To: continuous,
			Reason: "human queue over its share"})
	}
	return out
}

// mayPause is the structural guard behind every pause recommendation: flow
// balance may pause only a produce lane. A known drain or check lane is never
// pausable, regardless of a queue_effect override; an unclassified (custom)
// lane follows its configured effect, and the scanner is always excluded.
func (in Input) mayPause(agent string) bool {
	if isNeverPause(agent) {
		return false
	}
	if kind, ok := staticLaneKind(agent); ok {
		return kind == Produces
	}
	return in.effectOf(agent) == Produces
}

// dropUnsafePauses removes any pause change that names a non-produce lane.
func dropUnsafePauses(in Input, changes []Change) []Change {
	out := make([]Change, 0, len(changes))
	for _, c := range changes {
		if c.To == "pause" && !in.mayPause(c.Agent) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// effectOf is the agent's queue effect: the caller's Effects entry, else the
// built-in classification of the name.
func (in Input) effectOf(agent string) Effect {
	if e, ok := in.Effects[agent]; ok && e != "" {
		return e
	}
	return EffectOf(agent)
}

func agentsWithEffect(in Input, e Effect) []string {
	var out []string
	for agent := range in.Cadences {
		if in.effectOf(agent) == e {
			out = append(out, agent)
		}
	}
	sort.Strings(out)
	return out
}

func changeAgents(changes []Change) []string {
	out := make([]string, 0, len(changes))
	for _, c := range changes {
		out = append(out, c.Agent)
	}
	return out
}

func pauseAgents(changes []Change) []string {
	var out []string
	for _, c := range changes {
		if c.To == "pause" {
			out = append(out, c.Agent)
		}
	}
	return out
}

// fingerprint names the state band that produced a suggestion: the depth band,
// the paused/active shape of every class in the surge mode, the human share
// band, and which class is the bottleneck. A suggestion is repeated only when
// this changes.
func fingerprint(in Input, band string) string {
	var b strings.Builder
	b.WriteString(band)
	pct, _, _, _ := in.decisionShare()
	b.WriteString("|nh:")
	b.WriteString(strconv.Itoa(pct / 10)) // 10-point bands
	b.WriteString("|bn:")
	b.WriteString(strconv.Itoa(int(in.bottleneck())))
	agents := make([]string, 0, len(in.Cadences))
	for agent := range in.Cadences {
		agents = append(agents, agent)
	}
	sort.Strings(agents)
	for _, agent := range agents {
		b.WriteString("|")
		b.WriteString(agent)
		b.WriteString("=")
		if CadencePaused(in.Cadences[agent][in.SurgeMode]) {
			b.WriteString("off")
		} else {
			b.WriteString("on")
		}
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

func suggestionID(fp, summary string, changes []Change) string {
	var b strings.Builder
	b.WriteString(fp)
	b.WriteString("|s:")
	b.WriteString(summary)
	for _, c := range changes {
		b.WriteString("|")
		b.WriteString(c.Agent)
		b.WriteString(":")
		b.WriteString(c.Mode)
		b.WriteString(":")
		b.WriteString(c.To)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:6])
}

func itoa(n int) string { return strconv.Itoa(n) }
