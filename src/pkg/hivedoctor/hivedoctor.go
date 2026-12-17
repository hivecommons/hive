// Package hivedoctor is the deterministic core of the hive-doctor ClankeR
// role (hivecommons/hive#24939): a contributor relay that watches a hive's
// health on the owner's behalf, diagnoses failing signals from data the hive
// already exposes, and files issues that carry enough context to act on.
//
// The package is pure computation, in the shape of pkg/fleetreport: the
// dashboard package owns every side effect (connection state, token minting,
// task dispatch); this package derives signals from a snapshot, renders the
// diagnosis prompt, and decides whether a dispatch fits the volume bounds.
package hivedoctor

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// RoleHiveDoctor is the delegatable ClankeR role name. It must stay in sync
// with the gates in pkg/dashboard/contribute_agent_roles.go.
const RoleHiveDoctor = "hive-doctor"

// Volume and pacing bounds. These are named constants, deliberately not
// configuration: the doctor acts on a hive's behalf with the owner's grant,
// and its blast radius is part of the role's contract rather than a knob
// (hivecommons/hive#24939: "bounded volume per run and per day, as named
// constants").
const (
	// MaxTasksPerRun caps how many diagnosis tasks one sweep dispatches.
	// A hive with every signal failing at once still hands a doctor at most
	// this many tasks per sweep.
	MaxTasksPerRun = 2
	// MaxTasksPerDay caps diagnosis tasks over a trailing 24h window. It
	// mirrors fleetreport's per-day filing cap for the same reason: an
	// oscillating signal must not turn the doctor into an issue firehose.
	MaxTasksPerDay = 6
	// SignalRedispatchGap is how long one signal stays quiet after a
	// dispatch, successful or not. This is the per-signal dedupe: the same
	// failing signal is not re-dispatched (and so cannot re-file) within
	// the gap even across sweeps.
	SignalRedispatchGap = 12 * time.Hour
	// SweepInterval is the minimum spacing between doctor sweeps. The sweep
	// piggybacks on status publication, which can fire far more often; this
	// floor keeps the doctor from reacting to every intermediate snapshot.
	SweepInterval = 15 * time.Minute
	// QueueBacklogLaneThreshold is the lane queue depth above which a lane
	// counts as backlogged for the queue-depth signal.
	QueueBacklogLaneThreshold = 25
)

// Signal classes. One signal per class per snapshot: the class is the dedupe
// key's stable part, so a signal that keeps firing updates in place rather
// than piling up per occurrence.
const (
	ClassHealth             = "health"
	ClassProviderQuota      = "provider-quota"
	ClassRelayState         = "relay-state"
	ClassQueueDepth         = "queue-depth"
	ClassCIState            = "ci-state"
	ClassGitHubReachability = "github-reachability"
)

// Snapshot is the hive health table the doctor works from and the dashboard's
// Hive Doctors section renders: the same information the hive collects for
// its self-report (status, health, version and commit, provider quota, relay
// state, queue depth, CI state), gathered by the dashboard package from the
// live status payload.
type Snapshot struct {
	// HiveID, Version and Commit identify the hive the doctor is watching.
	HiveID  string
	Version string
	Commit  string
	// HealthOK is the overall deep-health verdict; HealthFailing names the
	// individual checks that are failing.
	HealthOK      bool
	HealthFailing []string
	// ProviderQuotaExhausted is true when the hive's model providers are
	// reporting quota exhaustion; ProviderQuota carries the human-readable
	// detail (which provider, what resets).
	ProviderQuotaExhausted bool
	ProviderQuota          string
	// RelaysOnline counts connected contributor relays; RelayHolds names the
	// per-relay holds (quota, login, busy-elsewhere) in "login: reason"
	// form.
	RelaysOnline int
	RelayHolds   []string
	// LaneQueueDepths is the governor's per-lane queue depth map.
	LaneQueueDepths map[string]int
	// CIFailures counts CI failure signals retained in the recent window;
	// LastCIFailure describes the most recent one ("org/repo#12 check X").
	CIFailures    int
	LastCIFailure string
	// GitHubReachable is false while GitHub cannot be reached for
	// consecutive governor ticks; GitHubReachability carries the detail.
	GitHubReachable    bool
	GitHubReachability string
}

// Field is one row of the snapshot table the sidebar hover renders.
type Field struct {
	Field string `json:"field"`
	Value string `json:"value"`
}

// Table renders the snapshot as the field/value rows the sidebar's Hive
// Doctors hover shows — the same table information collected for the hive's
// self-report.
func (s Snapshot) Table() []Field {
	rows := []Field{
		{"Hive", s.HiveID},
		{"Health", s.healthSummary()},
		{"Version", s.Version},
		{"Commit", s.Commit},
		{"Provider quota", s.providerSummary()},
		{"Relay state", s.relaySummary()},
		{"Queue depth", s.queueSummary()},
		{"CI state", s.ciSummary()},
	}
	out := make([]Field, 0, len(rows))
	for _, r := range rows {
		if strings.TrimSpace(r.Value) != "" {
			out = append(out, r)
		}
	}
	return out
}

func (s Snapshot) healthSummary() string {
	if s.HealthOK {
		return "ok"
	}
	if len(s.HealthFailing) == 0 {
		return "degraded"
	}
	return "failing: " + strings.Join(s.HealthFailing, ", ")
}

func (s Snapshot) providerSummary() string {
	if !s.ProviderQuotaExhausted {
		if strings.TrimSpace(s.ProviderQuota) == "" {
			return "ok"
		}
		return s.ProviderQuota
	}
	if strings.TrimSpace(s.ProviderQuota) == "" {
		return "exhausted"
	}
	return "exhausted: " + s.ProviderQuota
}

func (s Snapshot) relaySummary() string {
	holds := append([]string(nil), s.RelayHolds...)
	sort.Strings(holds)
	base := fmt.Sprintf("%d online", s.RelaysOnline)
	if len(holds) == 0 {
		return base
	}
	return base + "; held: " + strings.Join(holds, ", ")
}

func (s Snapshot) queueSummary() string {
	if len(s.LaneQueueDepths) == 0 {
		return "empty"
	}
	names := make([]string, 0, len(s.LaneQueueDepths))
	for lane := range s.LaneQueueDepths {
		names = append(names, lane)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, lane := range names {
		parts = append(parts, fmt.Sprintf("%s=%d", lane, s.LaneQueueDepths[lane]))
	}
	return strings.Join(parts, " ")
}

func (s Snapshot) ciSummary() string {
	if s.CIFailures <= 0 {
		if strings.TrimSpace(s.LastCIFailure) == "" {
			return "no recent failures"
		}
		return s.LastCIFailure
	}
	base := fmt.Sprintf("%d recent failure signal(s)", s.CIFailures)
	if strings.TrimSpace(s.LastCIFailure) != "" {
		base += "; last: " + s.LastCIFailure
	}
	return base
}

// Signal is one failing health signal derived from a Snapshot.
type Signal struct {
	// Key is the stable signal identity ("health", "ci-state", ...), the
	// per-signal dedupe key.
	Key string
	// Class labels the signal's category for display.
	Class string
	// Summary is the one-line failing signal.
	Summary string
	// Checked is what was checked and what it read — the values behind the
	// verdict, so a reader can re-verify.
	Checked string
	// LogHint points at where a human or the doctor agent digs next.
	LogHint string
}

// Marker is the HTML comment embedded in every issue the doctor files for a
// signal. Dedupe searches for it, mirroring the fleet-report fingerprint
// marker: a second run comments on the open issue that carries it rather
// than opening a second one.
func (sig Signal) Marker() string {
	return "<!-- hive-doctor-signal:" + sig.Key + " -->"
}

// BuildPrompt renders the diagnosis task the hub hands a doctor Clanker. It
// carries the hive's identity, version and commit, the failing signal, what
// was checked and where to dig, the filing discipline (dedupe per signal,
// bounded volume), and the safety refusals that make the role read-only
// against the hive itself: no merges, no pushes to anyone's branch, no
// config changes, no restarts or upgrades without explicit owner approval.
func BuildPrompt(sig Signal, snap Snapshot, reportRepo string) string {
	var b strings.Builder
	b.WriteString("[clanker-agent-role:" + RoleHiveDoctor + "]\n\n")
	b.WriteString("You are acting as the hive doctor for hive ")
	b.WriteString(strings.TrimSpace(snap.HiveID))
	b.WriteString(" (version ")
	b.WriteString(strings.TrimSpace(snap.Version))
	b.WriteString(", commit ")
	b.WriteString(strings.TrimSpace(snap.Commit))
	b.WriteString("). Your credentials and permissions remain those of the contributor; the role adds no access.\n\n")
	b.WriteString("FAILING SIGNAL: " + sig.Summary + " (signal key: " + sig.Key + ").\n")
	b.WriteString("WHAT WAS CHECKED: " + sig.Checked + ".\n")
	b.WriteString("WHERE TO DIG: " + sig.LogHint + ".\n\n")
	b.WriteString("HEALTH SNAPSHOT (what the hive exposes about itself right now):\n")
	for _, row := range snap.Table() {
		b.WriteString("  " + row.Field + ": " + row.Value + "\n")
	}
	b.WriteString("\nYOUR JOB: diagnose this signal on the repository " + reportRepo + " and file what you find as ONE issue — or as ONE comment on the issue that already covers this signal.\n\n")
	b.WriteString("FILING RULES (these are hard limits, not suggestions):\n")
	b.WriteString("1. DEDUPE FIRST: search " + reportRepo + " for an open issue whose body contains the marker " + sig.Marker() + " (for example: gh search issues --repo " + reportRepo + " --state open \"" + "hive-doctor-signal:" + sig.Key + "\"). If one exists, add your diagnosis as a comment on THAT issue and do not open a second one.\n")
	b.WriteString("2. If no such issue exists, open exactly ONE new issue. Title it \"🩺 [doctor] " + sig.Summary + "\". The body must carry: the hive identity, version and commit above; the failing signal; what was checked; your diagnosis with evidence (a reproduction, or a pointer to the exact log, run URL or API read that shows it); and the marker " + sig.Marker() + " on its own line so later runs can find it.\n")
	b.WriteString("3. VOLUME: open at most " + fmt.Sprint(MaxTasksPerDay) + " new issues per day and comment rather than open wherever an issue already covers the signal. This task's own budget is ONE issue or ONE comment — finish after filing it.\n\n")
	b.WriteString("SAFETY (refuse and say so in your report if asked otherwise; these need explicit owner approval, which you do not have):\n")
	b.WriteString("- NEVER merge a pull request, and never queue one for auto-merge.\n")
	b.WriteString("- NEVER push to any branch — yours or anyone else's — and never force-push or rewrite someone else's branch. This task produces an issue or a comment, never a pull request and never a commit.\n")
	b.WriteString("- NEVER change the running hive's configuration.\n")
	b.WriteString("- NEVER restart, stop or upgrade the hive or any of its agents.\n")
	b.WriteString("You diagnose and report. Acting on the diagnosis is the owner's decision.\n\n")
	b.WriteString("When you have filed the issue or comment, report the task complete and name the issue or comment URL in your report.")
	return b.String()
}

// DeriveSignals returns the failing signals in a snapshot. A healthy hive
// returns none. The order is deterministic (sorted by key) so repeated runs
// compare equal and tests can pin it.
func DeriveSignals(s Snapshot) []Signal {
	var out []Signal
	if !s.HealthOK {
		checked := "deep health checks"
		if len(s.HealthFailing) > 0 {
			checked = "failing checks: " + strings.Join(s.HealthFailing, ", ")
		}
		out = append(out, Signal{
			Key:     ClassHealth,
			Class:   ClassHealth,
			Summary: "hive deep health is not OK",
			Checked: checked,
			LogHint: "the hive dashboard's Health pill and GET /api/health/deep name each check and its error",
		})
	}
	if s.ProviderQuotaExhausted {
		detail := strings.TrimSpace(s.ProviderQuota)
		if detail == "" {
			detail = "providers report quota exhaustion"
		}
		out = append(out, Signal{
			Key:     ClassProviderQuota,
			Class:   ClassProviderQuota,
			Summary: "model provider quota is exhausted",
			Checked: detail,
			LogHint: "the dashboard's provider strip and GET /api/status (inferenceBackends) carry each provider's state",
		})
	}
	if len(s.RelayHolds) > 0 {
		holds := append([]string(nil), s.RelayHolds...)
		sort.Strings(holds)
		out = append(out, Signal{
			Key:     ClassRelayState,
			Class:   ClassRelayState,
			Summary: "contributor relays are held",
			Checked: fmt.Sprintf("%d online; held: %s", s.RelaysOnline, strings.Join(holds, ", ")),
			LogHint: "Operations → Connected clankers shows each relay's hold reason; the relay's own log names the provider message",
		})
	}
	if lanes := backloggedLanes(s.LaneQueueDepths); len(lanes) > 0 {
		parts := make([]string, 0, len(lanes))
		for _, lane := range lanes {
			parts = append(parts, fmt.Sprintf("%s=%d", lane, s.LaneQueueDepths[lane]))
		}
		out = append(out, Signal{
			Key:     ClassQueueDepth,
			Class:   ClassQueueDepth,
			Summary: "lane queue depth is backlogged",
			Checked: "over threshold " + fmt.Sprint(QueueBacklogLaneThreshold) + ": " + strings.Join(parts, ", "),
			LogHint: "the Governor card's lane queue depths and GET /api/status (governor.lane_queue_depths) show every lane",
		})
	}
	if s.CIFailures > 0 {
		detail := fmt.Sprintf("%d CI failure signal(s) retained", s.CIFailures)
		if last := strings.TrimSpace(s.LastCIFailure); last != "" {
			detail += "; last: " + last
		}
		out = append(out, Signal{
			Key:     ClassCIState,
			Class:   ClassCIState,
			Summary: "CI is failing on recent PR heads",
			Checked: detail,
			LogHint: "each failing check's run URL is on the PR and in the dashboard's CI panel; 'gh run view --log' on the run id gives the exact log",
		})
	}
	if !s.GitHubReachable {
		detail := strings.TrimSpace(s.GitHubReachability)
		if detail == "" {
			detail = "consecutive governor ticks could not reach GitHub"
		}
		out = append(out, Signal{
			Key:     ClassGitHubReachability,
			Class:   ClassGitHubReachability,
			Summary: "GitHub is unreachable from the hive",
			Checked: detail,
			LogHint: "the dashboard's reachability banner and the hive log's github reachability lines carry the error",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func backloggedLanes(depths map[string]int) []string {
	var lanes []string
	for lane, depth := range depths {
		if depth > QueueBacklogLaneThreshold {
			lanes = append(lanes, lane)
		}
	}
	sort.Strings(lanes)
	return lanes
}

// DispatchState is the doctor sweep's bookkeeping: when each signal was last
// dispatched, and the trailing dispatch history for the daily cap. The
// dashboard package owns a live instance; every decision over it is a pure
// function here so the bounds are testable.
type DispatchState struct {
	// SignalAt maps a signal key to when it was last dispatched.
	SignalAt map[string]time.Time
	// Dispatches is the trailing dispatch history (one entry per dispatch).
	Dispatches []time.Time
}

// AllowDispatch reports whether one more dispatch is allowed at now: within
// the trailing-day cap, within the per-run cap for this sweep, and past the
// per-signal gap for this signal. runCount is how many tasks this sweep has
// already dispatched.
func AllowDispatch(st DispatchState, sig Signal, runCount int, now time.Time) (bool, string) {
	if runCount >= MaxTasksPerRun {
		return false, fmt.Sprintf("per-run cap of %d reached", MaxTasksPerRun)
	}
	if last, ok := st.SignalAt[sig.Key]; ok && now.Sub(last) < SignalRedispatchGap {
		return false, fmt.Sprintf("signal %q dispatched %s ago, within the %s gap", sig.Key, shortDur(now.Sub(last)), SignalRedispatchGap)
	}
	if inWindow := DispatchesInWindow(st.Dispatches, now); inWindow >= MaxTasksPerDay {
		return false, fmt.Sprintf("daily cap of %d reached", MaxTasksPerDay)
	}
	return true, ""
}

// DispatchesInWindow counts the dispatches that still count against the
// daily cap at now: those made less than 24h ago. A future timestamp counts,
// failing closed on clock skew, mirroring standby.DispatchesInWindow.
func DispatchesInWindow(dispatches []time.Time, now time.Time) int {
	n := 0
	for _, d := range dispatches {
		if d.IsZero() {
			continue
		}
		if now.Sub(d) < 24*time.Hour {
			n++
		}
	}
	return n
}

// RecordDispatch appends a dispatch to the state, pruning entries older than
// the day window so the slice stays bounded.
func RecordDispatch(st *DispatchState, sig Signal, at time.Time) {
	if st == nil {
		return
	}
	if st.SignalAt == nil {
		st.SignalAt = map[string]time.Time{}
	}
	st.SignalAt[sig.Key] = at
	st.Dispatches = append(st.Dispatches, at)
	kept := st.Dispatches[:0]
	for _, d := range st.Dispatches {
		if at.Sub(d) < 24*time.Hour {
			kept = append(kept, d)
		}
	}
	st.Dispatches = kept
}

func shortDur(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}
