package doctor

import "strings"

// Source is one diagnostic the doctor is expected to read, and the endpoint or
// command that serves it. The list is deliberately made of things the hive
// ALREADY exposes: the doctor's job is to read and interpret, not to invent
// probes. A source the hive does not serve would make the doctor's verdict
// unfalsifiable, so every entry here names a real route on the dashboard or a
// real command a relay can run.
type Source struct {
	// Signal is the short name the report and the dedupe key use.
	Signal string
	// What is what the signal tells the doctor.
	What string
	// Where is the endpoint or command that serves it.
	Where string
}

// Sources is the closed diagnostics list. Order is the order the policy and the
// kick present them, and it follows the order a doctor should investigate: is
// the hive up, then who is on it, then why the work is not moving.
var Sources = []Source{
	{
		Signal: "health",
		What:   "the hive is answering at all",
		Where:  "GET /api/health",
	},
	{
		Signal: "status",
		What:   "agent states, governor mode, queue pressure and the hive's own advice",
		Where:  "GET /api/status",
	},
	{
		Signal: "version",
		What:   "the running version and commit, against the version the hive expects",
		Where:  "GET /api/version (and status.version / status.commit)",
	},
	{
		Signal: "provider-quota",
		What:   "provider headroom and the budget that gates agent work",
		Where:  "GET /api/providers/headroom and GET /api/budget/history",
	},
	{
		Signal: "relay-state",
		What:   "connected relays, their assigned roles, their last activity and stalled tasks",
		Where:  "GET /api/contribute/fleet",
	},
	{
		Signal: "queue-depth",
		What:   "offerable work, work in flight, held work and cooldown",
		Where:  "GET /api/contribute/status (and /api/v1/queue for a token-scoped read)",
	},
	{
		Signal: "ci-state",
		What:   "the CI verdict on a pull request the hive is trying to move",
		Where:  "GET /api/canvas/ci, and `hive-gh pr checks <N> --repo <owner/repo>` for one pull request",
	},
}

// SourceLines renders the sources as "signal — what (where)" lines for the
// policy and the kick. It is generated rather than duplicated in prose so a
// route rename has one place to change.
func SourceLines() []string {
	out := make([]string, 0, len(Sources))
	for _, source := range Sources {
		out = append(out, source.Signal+" — "+source.What+" ("+source.Where+")")
	}
	return out
}

// SourceSignals is the closed set of signal names. A filed report must name
// one of these, which is what makes per-signal dedupe meaningful: an invented
// signal name would be a new title every time.
func SourceSignals() []string {
	out := make([]string, 0, len(Sources))
	for _, source := range Sources {
		out = append(out, source.Signal)
	}
	return out
}

// IsDiagnosticSignal reports whether signal is one the doctor is told to read.
func IsDiagnosticSignal(signal string) bool {
	signal = strings.TrimSpace(signal)
	for _, source := range Sources {
		if source.Signal == signal {
			return true
		}
	}
	return false
}
