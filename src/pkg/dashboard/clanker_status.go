package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Activity counts and cannot-act warnings for the clanker-requested policy
// (hivecommons/hive#23935). /api/status carries them as clankerRequested,
// which the admin MCP's fleet_status tool returns unchanged.

// clankerActivityWindows are the windows each repository's counts cover.
var clankerActivityWindows = []struct {
	name string
	d    time.Duration
}{
	{"24h", 24 * time.Hour},
	{"7d", 7 * 24 * time.Hour},
	{"30d", 30 * 24 * time.Hour},
}

// ClankerRequestedActivity is one repository's counts over one window.
type ClankerRequestedActivity struct {
	Closed     int `json:"closed"`
	Reclosed   int `json:"reclosed"`
	Parked     int `json:"parked"`
	WouldClose int `json:"wouldClose"`
	// Reopened counts maintainer reopens of PRs the policy closed;
	// ReopenedPercent is their share of the window's closes.
	Reopened        int    `json:"reopened"`
	ReopenedPercent int    `json:"reopenedPercent"`
	LastClosedAt    string `json:"lastClosedAt,omitempty"`
	// Skipped counts PRs left undecided because a check failed or a limit
	// deferred them, each PR once per window.
	Skipped int `json:"skipped"`
}

// ClankerRequestedRepoStatus is one active repository's activity and
// warnings.
type ClankerRequestedRepoStatus struct {
	Repo     string                              `json:"repo"`
	Action   string                              `json:"action"`
	Windows  map[string]ClankerRequestedActivity `json:"windows"`
	Warnings []ClankerRequestedWarning           `json:"warnings,omitempty"`
}

// ClankerRequestedWarning names one reason the policy cannot act.
type ClankerRequestedWarning struct {
	Cause   string `json:"cause"`
	Message string `json:"message"`
	Until   string `json:"until,omitempty"`
}

// ClankerRequestedStatus is the /api/status clankerRequested block.
type ClankerRequestedStatus struct {
	Repos []ClankerRequestedRepoStatus `json:"repos"`
	// BackstopOnly is set when this hive has never received a GitHub event
	// delivery: PRs are handled by the backstop poll alone.
	BackstopOnly bool `json:"backstopOnly,omitempty"`
}

var clankerWarningMessages = map[github.ClankerRequestedCause]string{
	github.ClankerCauseRefusedWrites: "GitHub refused the last closes or notices; clears at the next successful close.",
	github.ClankerCauseFailedChecks:  "The last approval checks could not be completed; clears at the next completed check.",
	github.ClankerCauseSafetyLimit:   "The hourly limit of automatic closes is reached; further PRs are parked until the hour ends.",
	github.ClankerCauseMissingEvents: "PRs were found whose opening never arrived as a GitHub event; clears once a PR arrives through event delivery.",
}

// clankerWebhookEverReceived reports whether this hive has ever accepted a
// GitHub event delivery, including before a restart; a variable so tests can
// pin it.
var clankerWebhookEverReceived = func(s *Server) bool {
	return s.webhookEverDelivered(github.WebhookHealthSnapshot())
}

// ClankerRequestedStatus builds the block for every repository where the
// policy is active; nil when it is active nowhere.
func (s *Server) ClankerRequestedStatus(now time.Time) *ClankerRequestedStatus {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return nil
	}
	cfg := s.deps.Config
	var repos []ClankerRequestedRepoStatus
	index := map[string]int{}
	for _, repo := range cfg.Project.Repos {
		full := config.QualifyRepo(cfg.Project.Org, strings.TrimSpace(repo))
		key := clankerRepoKey(full)
		if _, dup := index[key]; dup || full == "" {
			continue
		}
		action := cfg.ClankerRequestedPolicyForRepo(full).Action
		if action == config.ClankerActionOff {
			continue
		}
		windows := make(map[string]ClankerRequestedActivity, len(clankerActivityWindows))
		for _, w := range clankerActivityWindows {
			windows[w.name] = ClankerRequestedActivity{}
		}
		index[key] = len(repos)
		repos = append(repos, ClankerRequestedRepoStatus{Repo: full, Action: string(action), Windows: windows})
	}
	if len(repos) == 0 {
		return nil
	}
	out := &ClankerRequestedStatus{Repos: repos, BackstopOnly: !clankerWebhookEverReceived(s)}
	if s.audit != nil {
		longest := clankerActivityWindows[len(clankerActivityWindows)-1].d
		rows := s.audit.ActionsWithPrefixSince(now.Add(-longest), "clanker_requested_", "")
		for i := range out.Repos {
			for _, w := range clankerActivityWindows {
				out.Repos[i].Windows[w.name] = clankerActivityFor(rows, clankerRepoKey(out.Repos[i].Repo), now.Add(-w.d))
			}
		}
	}
	if s.deps.GHClient != nil {
		health := s.deps.GHClient.ClankerRequestedHealth(now)
		for i := range out.Repos {
			if out.Repos[i].Action != string(config.ClankerActionClose) {
				continue
			}
			h := health[clankerRepoKey(out.Repos[i].Repo)]
			for _, cause := range h.Causes(now, !out.BackstopOnly) {
				w := ClankerRequestedWarning{Cause: string(cause), Message: clankerWarningMessages[cause]}
				if cause == github.ClankerCauseSafetyLimit {
					w.Until = h.SafetyLimitUntil.UTC().Format(time.RFC3339)
				}
				out.Repos[i].Warnings = append(out.Repos[i].Warnings, w)
			}
		}
	}
	return out
}

// clankerActivityFor counts one repository's audit rows at or after since.
func clankerActivityFor(rows []AuditEntry, repo string, since time.Time) ClankerRequestedActivity {
	var a ClankerRequestedActivity
	skipped := map[int]bool{}
	for _, e := range rows {
		if clankerRepoKey(e.Repo) != repo {
			continue
		}
		at, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil || at.Before(since) {
			continue
		}
		switch e.Action {
		case github.AuditActionClankerRequestedClosed:
			a.Closed++
			if a.LastClosedAt == "" || e.Timestamp > a.LastClosedAt {
				a.LastClosedAt = e.Timestamp
			}
		case github.AuditActionClankerRequestedReclosed:
			a.Reclosed++
		case github.AuditActionClankerRequestedParked:
			a.Parked++
		case github.AuditActionClankerRequestedWouldClose:
			a.WouldClose++
		case github.AuditActionClankerRequestedReleased:
			if clankerDetailValue(e.Detail, "via") == github.ClankerReleaseViaReopen {
				a.Reopened++
			}
		case github.AuditActionClankerRequestedSkipped, github.AuditActionClankerRequestedSafetyDeferred:
			if e.Target > 0 {
				skipped[e.Target] = true
			}
		}
	}
	a.Skipped = len(skipped)
	if a.Closed > 0 {
		a.ReopenedPercent = a.Reopened * 100 / a.Closed
	}
	return a
}

// clankerDetailValue reads one key=value pair from an audit detail string.
func clankerDetailValue(detail, key string) string {
	for _, part := range strings.Split(detail, ", ") {
		if k, v, ok := strings.Cut(part, "="); ok && k == key {
			return v
		}
	}
	return ""
}
