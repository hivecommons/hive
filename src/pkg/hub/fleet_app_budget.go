package hub

import (
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// GitHub App installation budget pressure (hivecommons/hive#26148, RFC #5691
// slice 3). Where several spokes share one GitHub App installation they spend
// its hourly core budget together; the hub aggregates the readings the spokes
// already have (the passive core-bucket snapshot their REST transports keep
// from response headers) keyed by App/installation ID, and renders budget
// pressure. The hub never mints an installation token and never calls GitHub
// for this — every number here came from a spoke's heartbeat. Cooperative
// budget negotiation beyond display stays deferred until steady-state
// evidence shows it is needed.

// fleetAppBudgetFreshBound is how long the hub trusts a reading's own
// freshness. The snapshot updates on every GitHub response a spoke makes, and
// the enumeration pass runs every governor cycle, so a reading older than
// this belongs to a spoke that stopped calling GitHub entirely — idle agents,
// or a dead process whose readings the registry keeps until eviction. Like
// fleetHeadroomFreshBound, such a reading stays visible as stale rather than
// disappearing: it is still a measurement, just not a fresh one.
const fleetAppBudgetFreshBound = 30 * time.Minute

// fleetAppBudgetPressurePct is the remaining fraction of the hourly limit
// below which an installation reads as under pressure. One fifth: with
// GitHub App installations at 15,000/h it leaves ~3,000 calls — plenty for a
// healthy fleet's reads, but close enough to the floor that an operator
// should see it before bringup or a burst spends the rest.
const fleetAppBudgetPressurePct = 20

// GitHub App budget reading states (hivecommons/hive#26148, RFC #5691
// slice 3). As with fleet headroom, the states exist so a degraded
// measurement is never confused with a measured problem: a stale reading is
// a measurement nobody refreshed, exhaustion is a measured empty bucket, and
// pressure is a measured low one.
const (
	fleetAppBudgetStateOK        = "ok"
	fleetAppBudgetStatePressure  = "pressure"
	fleetAppBudgetStateExhausted = "exhausted"
	fleetAppBudgetStateStale     = "stale"
	fleetAppBudgetStateUnknown   = "unknown"
)

// fleetAppBudgetReadingAged reports whether b's measurement is older than
// fleetAppBudgetFreshBound. A reading with no parseable CapturedAt cannot be
// age-checked and is never aged, mirroring fleetHeadroomReadingAged.
func fleetAppBudgetReadingAged(b *spoke.GitHubAppBudgetReport, now time.Time) bool {
	if b == nil || b.CapturedAt == "" {
		return false
	}
	captured, err := time.Parse(time.RFC3339, b.CapturedAt)
	if err != nil {
		return false
	}
	return now.Sub(captured) > fleetAppBudgetFreshBound
}

// fleetAppBudgetReadingState derives one reading's state. Spokes sharing an
// installation all see the same bucket, so a disagreement between their
// readings is a timing artifact, not a conflict; the aggregate takes the
// worst state and the minimum remaining, which is the conservative reading
// on every dimension.
func fleetAppBudgetReadingState(b *spoke.GitHubAppBudgetReport, aged bool) string {
	if b == nil {
		return fleetAppBudgetStateUnknown
	}
	if aged {
		return fleetAppBudgetStateStale
	}
	if b.Remaining <= 0 {
		return fleetAppBudgetStateExhausted
	}
	if b.Limit > 0 && b.Remaining*100 < b.Limit*fleetAppBudgetPressurePct {
		return fleetAppBudgetStatePressure
	}
	return fleetAppBudgetStateOK
}

// fleetAppBudgetPoolState is the worst state across an installation's
// spokes. Exhaustion beats pressure, which beats staleness, which beats
// healthy; unknown ranks above exhaustion and pressure (silence from one
// spoke is not evidence the bucket is empty) but below stale — a stale
// reading is at least a real measurement.
func fleetAppBudgetPoolState(states []string) string {
	rank := map[string]int{
		fleetAppBudgetStateExhausted: 4,
		fleetAppBudgetStatePressure:  3,
		fleetAppBudgetStateUnknown:   2,
		fleetAppBudgetStateStale:     1,
		fleetAppBudgetStateOK:        0,
	}
	worst, worstRank := fleetAppBudgetStateOK, 0
	for _, s := range states {
		if r := rank[s]; r > worstRank {
			worst, worstRank = s, r
		}
	}
	return worst
}

// sanitizeGitHubAppBudget cleans the spoke-reported App-budget block
// (hivecommons/hive#26148, RFC #5691 slice 3). The block is dropped unless
// it names an App AND an installation — the hub aggregates by that pair, and
// a reading that names neither is not a budget reading. A block naming the
// placeholder app_id sentinel is dropped too: that hive has no real App, so
// whatever bucket it measured (a PAT's user account on a spoke old enough
// to still report it) is not an installation budget, and aggregating it
// would mint a phantom installation out of several hives' PATs (#26772
// review). Counts are clamped non-negative; strings are sanitized like
// every other spoke-reported field. nil stays nil (old spoke or PAT-authed
// hive: no signal), so the nil-preserving carry-forward keeps working.
// Nothing here is credential material: identifiers and counts only.
func sanitizeGitHubAppBudget(in *spoke.GitHubAppBudgetReport) *spoke.GitHubAppBudgetReport {
	if in == nil {
		return nil
	}
	if in.AppID <= 0 || in.InstallationID <= 0 || in.AppID == config.PlaceholderAppID {
		return nil
	}
	return &spoke.GitHubAppBudgetReport{
		AppID:          clampInt64(in.AppID, 1, 1_000_000_000),
		AppSlug:        sanitizeHeartbeatField(in.AppSlug),
		InstallationID: clampInt64(in.InstallationID, 1, 1_000_000_000),
		Remaining:      clampInt(in.Remaining, 0, 100_000_000),
		Limit:          clampInt(in.Limit, 0, 100_000_000),
		ResetAt:        sanitizeHeartbeatTime(in.ResetAt),
		CapturedAt:     sanitizeHeartbeatTime(in.CapturedAt),
	}
}

// FleetAppBudgetSpokeReading is one spoke's contribution to an installation's
// aggregate.
type FleetAppBudgetSpokeReading struct {
	HiveID     string `json:"hive_id"`
	State      string `json:"state"`
	Remaining  int    `json:"remaining"`
	CapturedAt string `json:"captured_at,omitempty"`
}

// FleetAppBudgetInstallation is one GitHub App installation's aggregated
// budget pressure (hivecommons/hive#26148, RFC #5691 slice 3). Every number
// came from a spoke's heartbeat; the hub never calls GitHub itself.
type FleetAppBudgetInstallation struct {
	// Host is the GitHub instance the installation lives on (installation
	// IDs are forge-scoped: an ID issued by one forge names nothing on
	// another).
	Host string `json:"host,omitempty"`
	// AppID / AppSlug / InstallationID identify the shared budget.
	AppID          int64  `json:"app_id"`
	AppSlug        string `json:"app_slug,omitempty"`
	InstallationID int64  `json:"installation_id"`
	// State is the worst reading state across the installation's spokes.
	State string `json:"state"`
	// Spokes are the per-spoke readings, sorted by hive id.
	Spokes []FleetAppBudgetSpokeReading `json:"spokes"`
	// MinRemaining is the lowest remaining any fresh spoke reading reported
	// (spokes sharing an installation see the same bucket; the minimum is
	// the conservative view). ResetAt is that reading's reset.
	MinRemaining int    `json:"min_remaining"`
	ResetAt      string `json:"reset_at,omitempty"`
	// Limit is the largest core-bucket limit reported for the installation.
	Limit int `json:"limit,omitempty"`
}

// fleetAppBudgetKey is the aggregation key: forge host plus App id plus
// installation id. Two Apps never share an installation budget, and the same
// installation ID on two forges is two budgets. The slug is deliberately NOT
// part of the key — it is display-only, and a fleet mid-upgrade where some
// spokes report it and some do not still shares one budget.
type fleetAppBudgetKey struct {
	host          string
	appID, instID int64
}

// computeFleetAppBudget aggregates the spokes' reported App-budget readings
// by App/installation. Readings older than fleetAppBudgetFreshBound read as
// stale and do not feed MinRemaining: a frozen remaining count over a
// long-gone reset window would either over- or under-state the bucket with
// no new measurement behind it.
func computeFleetAppBudget(hives []RegistryEntry, now time.Time) []FleetAppBudgetInstallation {
	insts := make(map[fleetAppBudgetKey]*FleetAppBudgetInstallation)
	states := make(map[fleetAppBudgetKey][]string)
	minSet := make(map[fleetAppBudgetKey]bool)
	for _, h := range hives {
		b := h.GitHubAppBudget
		if b == nil || b.AppID <= 0 || b.InstallationID <= 0 {
			continue
		}
		k := fleetAppBudgetKey{host: h.GitHubHost, appID: b.AppID, instID: b.InstallationID}
		p, ok := insts[k]
		if !ok {
			p = &FleetAppBudgetInstallation{
				Host:           h.GitHubHost,
				AppID:          b.AppID,
				AppSlug:        b.AppSlug,
				InstallationID: b.InstallationID,
			}
			insts[k] = p
			states[k] = nil
		}
		aged := fleetAppBudgetReadingAged(b, now)
		state := fleetAppBudgetReadingState(b, aged)
		states[k] = append(states[k], state)
		p.Spokes = append(p.Spokes, FleetAppBudgetSpokeReading{
			HiveID:     h.ID,
			State:      state,
			Remaining:  b.Remaining,
			CapturedAt: b.CapturedAt,
		})
		if b.Limit > p.Limit {
			p.Limit = b.Limit
		}
		// MinRemaining over fresh readings only, tracked with its own reset
		// so the number and the refill time describe the same reading.
		if aged {
			continue
		}
		if !minSet[k] || b.Remaining < p.MinRemaining {
			minSet[k] = true
			p.MinRemaining = b.Remaining
			p.ResetAt = b.ResetAt
		}
	}
	out := make([]FleetAppBudgetInstallation, 0, len(insts))
	for k, p := range insts {
		p.State = fleetAppBudgetPoolState(states[k])
		sort.Slice(p.Spokes, func(i, j int) bool { return p.Spokes[i].HiveID < p.Spokes[j].HiveID })
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		if out[i].AppID != out[j].AppID {
			return out[i].AppID < out[j].AppID
		}
		return out[i].InstallationID < out[j].InstallationID
	})
	return out
}

// handleFleetAppBudget is GET /api/saas/admin/fleet-app-budget: the fleet's
// GitHub App installation budget pressure, keyed by App/installation ID
// (hivecommons/hive#26148, RFC #5691 slice 3). Admin-gated like
// fleet-headroom: the readings expose how hard the operators' installations
// are being spent. The hub aggregates what spokes reported by heartbeat and
// never calls GitHub itself.
func (s *HubServer) handleFleetAppBudget(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	hives := make([]RegistryEntry, len(s.registry.Hives))
	copy(hives, s.registry.Hives)
	s.mu.RUnlock()
	installations := computeFleetAppBudget(hives, time.Now().UTC())
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"installations": installations,
		"updated_at":    time.Now().UTC().Format(time.RFC3339),
	})
}
