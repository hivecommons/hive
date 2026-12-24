package spoke

import (
	"time"
)

// GitHub App installation budget visibility (hivecommons/hive#26148, RFC
// #5691 slice 3). Several spokes may share one GitHub App installation
// (deliberately or by fleet default); they then spend that installation's
// hourly core budget together, and a new spoke walking its whole repo list
// at once during bringup once exhausted the budget and failed all 18 repos
// with 403 API rate limit exceeded. The recommendation is separate
// installations per spoke for strict isolation (see
// docs/constellation-github-app-budget.md); where installations are shared,
// each spoke reports the reading it ALREADY has — the passive core-bucket
// snapshot its REST transport maintains from response headers — so the hub
// can render budget pressure keyed by App/installation ID without any spoke
// spending an extra API call. The hub never mints tokens or calls GitHub on
// its own for this.

// GitHubAppBudgetReport is the spoke's view of the GitHub App installation
// budget it spends (hivecommons/hive#26148, RFC #5691 slice 3). It is
// reported only by a spoke that authenticates as a GitHub App installation
// AND already holds a core-bucket reading; nil (older spokes, PAT-authed
// hives, a spoke that has made no GitHub calls yet) is "no signal", and the
// hub preserves its stored value. Nothing here is credential material: the
// App ID, slug and installation ID are non-secret identifiers the heartbeat
// already reports individually.
type GitHubAppBudgetReport struct {
	// AppID / AppSlug / InstallationID identify the installation whose
	// budget this reading describes, so the hub can aggregate by
	// App/installation across spokes. Installation IDs are forge-scoped; the
	// hub keys by the hive's GitHubHost as well.
	AppID          int64  `json:"app_id,omitempty"`
	AppSlug        string `json:"app_slug,omitempty"`
	InstallationID int64  `json:"installation_id,omitempty"`
	// Remaining is the installation's core-bucket remaining count. The wire
	// name is the RFC #5691 slice-3 field name, kept verbatim so the tracker
	// and the API reference say the same thing.
	Remaining int `json:"installation_rate_limit_remaining"`
	// Limit is the core-bucket size the same response reported (a GitHub
	// App installation runs 15,000/h). The shared snapshot only tracks the
	// hive's own credential's bucket — unauthenticated and foreign-bucket
	// readings never enter it — so this describes the installation's budget.
	// Zero when the response carried no limit header.
	Limit int `json:"limit,omitempty"`
	// ResetAt is when the core bucket refills (RFC3339); empty when the
	// response carried no reset header.
	ResetAt string `json:"reset_at,omitempty"`
	// CapturedAt is when the reading was actually observed (RFC3339) — the
	// observation time of the last response that moved the snapshot, not the
	// beat time. The hub ages readings by it.
	CapturedAt string `json:"captured_at,omitempty"`
}

// GitHubAppBudgetFromCoreReading normalizes the hive's own core-bucket
// reading into the heartbeat's App-budget block. The heartbeat calls it only
// for a client that authenticates as a GitHub App installation and already
// holds a reading — "when it already has that data": the reading is the
// passive REST-transport snapshot, so building this block never spends an
// API call and is cheap enough for every beat, including the minimal
// upgrading one. A PAT-authed hive reports nothing: its core bucket is the
// user account's, not an installation's, and the hub must not render it as
// App budget pressure — that gate lives in the caller (the live client's App
// auth), because only it can tell a real installation credential from a
// config that merely names one. The zero-ID test inside is a defensive
// sanity check on the values, not that gate.
func GitHubAppBudgetFromCoreReading(appID, installationID int64, appSlug string, remaining, limit int, reset, observed time.Time) *GitHubAppBudgetReport {
	if appID <= 0 || installationID <= 0 {
		return nil
	}
	r := &GitHubAppBudgetReport{
		AppID:          appID,
		AppSlug:        appSlug,
		InstallationID: installationID,
		Remaining:      remaining,
		Limit:          limit,
	}
	if !reset.IsZero() {
		r.ResetAt = reset.UTC().Format(time.RFC3339)
	}
	if !observed.IsZero() {
		r.CapturedAt = observed.UTC().Format(time.RFC3339)
	}
	return r
}
