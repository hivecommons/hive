// Package autobalance suggests, deterministically, how the hive should move
// agent cadences between governor modes so the classes of agents produce,
// reduce and check work at rates that do not overwhelm the operator.
//
// It is deliberately not a model: the same inputs always yield the same
// suggestion, every rule is a named constant, and the package never applies
// anything. The dashboard surfaces a suggestion at most once per interval,
// and only when the state fingerprint changed, so a steady hive stays
// silent (hivecommons/hive#22459).
package autobalance

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Effect is what one agent class does to the work queue.
type Effect string

const (
	// Produces agents add items to the queue (proposals, findings, reports).
	Produces Effect = "produces"
	// Resolves agents remove or advance items (decisions, dedupe, CI fixes).
	Resolves Effect = "resolves"
	// Gates agents judge work without changing the queue (reviews, watchdogs).
	Gates Effect = "gates"
)

// roleEffects is the static classification. It is the single source of truth
// for the built-in defaults: config.DefaultQueueEffect reads it through
// RoleEffect, and a per-agent queue_effect in hive.yaml (hivecommons/hive#22460)
// is layered on top through Input.Effects without touching the rules.
var roleEffects = map[string]Effect{
	"strategist":    Produces,
	"outreach":      Produces,
	"architect":     Produces,
	"quality":       Produces,
	"sec-check":     Produces,
	"redteam":       Produces,
	"scanner":       Produces,
	"telemetry":     Produces,
	"adjudicator":   Resolves,
	"dedupe":        Resolves,
	"ci-maintainer": Resolves,
	"operations":    Resolves,
	"reviewer":      Gates,
	"final-review":  Gates,
	"supervisor":    Gates,
	"guide":         Gates,
}

// UnknownEffect is what an unclassified agent reports.
const UnknownEffect Effect = "unknown"

// EffectOf returns the queue effect of an agent's role. An agent whose name
// carries a replica suffix ("scanner-2") resolves to its base role.
func EffectOf(name string) Effect {
	if e, ok := roleEffects[name]; ok {
		return e
	}
	if base, _, ok := strings.Cut(name, "-"); ok {
		if e, ok := roleEffects[base]; ok {
			return e
		}
	}
	return UnknownEffect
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
	Reasons     []string  `json:"reasons"`
	Changes     []Change  `json:"changes"`
}

// Input is everything Evaluate needs; it is built from state the hive already
// holds (status depth, needs-human count, the governor cadence map).
type Input struct {
	Depth          int // open actionable issues + PRs
	OpenIssues     int
	NeedsHuman     int
	SurgeThreshold int
	BusyThreshold  int
	QuietThreshold int
	NeedsHumanPct  int // advisory threshold in percent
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
)

// Evaluate returns the suggestion for this state, or nil when nothing should
// change or the noise controls say it is not time to speak.
func Evaluate(in Input) *Suggestion {
	if in.Interval <= 0 {
		in.Interval = DefaultInterval
	}
	if in.NeedsHumanPct <= 0 {
		in.NeedsHumanPct = DefaultNeedsHumanPct
	}
	band := depthBand(in)
	fp := fingerprint(in, band)
	if in.LastFingerprint != "" && fp == in.LastFingerprint {
		return nil // the state has not moved: stay silent
	}
	if !in.LastSuggestedAt.IsZero() && in.Now.Sub(in.LastSuggestedAt) < in.Interval {
		return nil
	}

	var changes []Change
	var reasons []string

	switch band {
	case "surge":
		reasons = append(reasons, "queue depth "+itoa(in.Depth)+" is over the surge threshold "+itoa(in.SurgeThreshold))
		for _, agent := range agentsWithEffect(in, Produces) {
			cur := in.Cadences[agent][in.SurgeMode]
			if CadencePaused(cur) {
				continue
			}
			changes = append(changes, Change{Agent: agent, Mode: in.SurgeMode, From: cur, To: "pause",
				Reason: "producer paused while the queue is over the surge threshold"})
		}
	case "quiet":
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
	}

	if pct, ok := needsHumanShare(in); ok && pct >= in.NeedsHumanPct {
		reasons = append(reasons, "your-turn share "+itoa(pct)+"% is at or over "+itoa(in.NeedsHumanPct)+"% of open issues")
		for _, agent := range agentsWithEffect(in, Resolves) {
			cur := in.Cadences[agent][in.SurgeMode]
			if CadencePaused(cur) {
				continue
			}
			if agent == "adjudicator" && cur != fastResolveCadence {
				changes = append(changes, Change{Agent: agent, Mode: in.SurgeMode, From: cur, To: fastResolveCadence,
					Reason: "human queue over its share"})
			}
		}
		if cur := in.Cadences["reviewer"][in.SurgeMode]; cur != "" && !CadencePaused(cur) && cur != continuous {
			changes = append(changes, Change{Agent: "reviewer", Mode: in.SurgeMode, From: cur, To: continuous,
				Reason: "human queue over its share"})
		}
	}

	if len(changes) == 0 {
		return nil
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Agent < changes[j].Agent })
	return &Suggestion{ID: suggestionID(fp, changes), Fingerprint: fp, At: in.Now, Reasons: reasons, Changes: changes}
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

func needsHumanShare(in Input) (int, bool) {
	if in.OpenIssues <= 0 {
		return 0, false
	}
	return in.NeedsHuman * 100 / in.OpenIssues, true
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

// fingerprint names the state band that produced a suggestion: the depth band,
// the paused/active shape of every class in the surge mode, and the human
// share band. A suggestion is repeated only when this changes.
func fingerprint(in Input, band string) string {
	var b strings.Builder
	b.WriteString(band)
	pct, _ := needsHumanShare(in)
	b.WriteString("|nh:")
	b.WriteString(strconv.Itoa(pct / 10)) // 10-point bands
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

func suggestionID(fp string, changes []Change) string {
	var b strings.Builder
	b.WriteString(fp)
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
