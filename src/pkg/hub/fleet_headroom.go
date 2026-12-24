package hub

import (
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/rotation"
)

// maxFleetHeadroomProviders bounds the spoke-reported fleet-headroom block on
// the hub side (the spoke already caps its own copy). A hive runs a handful
// of providers; anything larger is a broken or hostile spoke.
const maxFleetHeadroomProviders = 16

// maxFleetHeadroomWindows bounds the limit windows accepted per provider
// reading. RFC #5698 readings carry a handful of windows (session, weekly,
// weekly_scoped); anything larger is a broken or hostile spoke.
const maxFleetHeadroomWindows = 16

// maxFleetHeadroomScopeKeys bounds the scope map per window.
const maxFleetHeadroomScopeKeys = 8

// fleetHeadroomFreshBound is how long the hub trusts a reading's own
// freshness claim (Stale=false). The spoke re-probes every rotation poll
// interval (5m) and marks rate-limit-backed-off readings Stale itself, so a
// reading that still claims to be fresh but was captured longer ago than
// this belongs to a spoke that stopped reporting — dead, or its reporter was
// disabled and the nil-preserving carry-forward keeps the last readings in
// the registry. Such a reading is still a measurement, so it stays visible
// as stale rather than disappearing from the pool; it just no longer reads
// ok and no longer feeds the binding pace, because dividing a frozen
// remaining-percent by an ever-shrinking time-to-reset would inflate the
// apparent burn rate without any new spend.
const fleetHeadroomFreshBound = 30 * time.Minute

// fleetHeadroomReadingAged reports whether f's measurement is older than
// fleetHeadroomFreshBound. A reading with no parseable CapturedAt cannot be
// age-checked and is never aged: failed probes legitimately carry no capture
// time (only a kept last-good reading does), so those keep their error
// classification instead of collapsing into staleness.
func fleetHeadroomReadingAged(f spoke.FleetProviderHeadroom, now time.Time) bool {
	if f.CapturedAt == "" {
		return false
	}
	captured, err := time.Parse(time.RFC3339, f.CapturedAt)
	if err != nil {
		return false
	}
	return now.Sub(captured) > fleetHeadroomFreshBound
}

// knownFleetPoolSources is the closed pool-identity vocabulary
// (spoke.FleetPoolSource*). A value outside it degrades to the provider-only
// fallback so a newer spoke's source never fabricates a trusted pool
// identity on an older hub.
var knownFleetPoolSources = map[string]bool{
	spoke.FleetPoolSourceOperator:   true,
	spoke.FleetPoolSourceCredential: true,
	spoke.FleetPoolSourceProvider:   true,
}

// sanitizeFleetHeadroom cleans the spoke-reported fleet-headroom block
// (hivecommons/hive#26148, RFC #5691 slice 2). Provider names and pool keys
// are identifiers (the pool key is a path or an operator-chosen token, both
// inside the identifier allowlist); limit windows are clamped to 0–100 with
// bounded scope maps. nil stays nil (old spoke: no signal), so the
// nil-preserving carry-forward keeps working.
func sanitizeFleetHeadroom(in []spoke.FleetProviderHeadroom) []spoke.FleetProviderHeadroom {
	if in == nil {
		return nil
	}
	out := make([]spoke.FleetProviderHeadroom, 0, len(in))
	for _, f := range in {
		if len(out) >= maxFleetHeadroomProviders {
			break
		}
		provider := sanitizeHeartbeatField(f.Provider)
		if provider == "" {
			continue
		}
		poolSource := sanitizeHeartbeatField(f.PoolSource)
		if !knownFleetPoolSources[poolSource] {
			poolSource = spoke.FleetPoolSourceProvider
		}
		sanitized := spoke.FleetProviderHeadroom{
			Provider:   provider,
			PoolKey:    sanitizeHeartbeatField(f.PoolKey),
			PoolSource: poolSource,
			Available:  f.Available,
			CapturedAt: sanitizeHeartbeatTime(f.CapturedAt),
			Stale:      f.Stale,
			ErrorCause: sanitizeHeartbeatField(f.ErrorCause),
		}
		if len(f.Limits) > 0 {
			sanitized.Limits = make([]rotation.LimitWindow, 0, min(len(f.Limits), maxFleetHeadroomWindows))
			for _, w := range f.Limits {
				if len(sanitized.Limits) >= maxFleetHeadroomWindows {
					break
				}
				window := rotation.LimitWindow{
					ID:           sanitizeHeartbeatField(w.ID),
					Kind:         sanitizeHeartbeatField(w.Kind),
					PercentUsed:  clampInt(w.PercentUsed, 0, 100),
					PctRemaining: clampInt(w.PctRemaining, 0, 100),
					DurationMins: clampInt(w.DurationMins, 0, 100000),
				}
				// ResetAt arrives as a real time.Time (a malformed value
				// fails the heartbeat decode like every other timestamp
				// field); the zero value means "the provider did not state
				// one" and passes through unchanged.
				window.ResetAt = w.ResetAt
				if len(w.Scope) > 0 {
					window.Scope = make(map[string]string, min(len(w.Scope), maxFleetHeadroomScopeKeys))
					for k, v := range w.Scope {
						if len(window.Scope) >= maxFleetHeadroomScopeKeys {
							break
						}
						key := sanitizeHeartbeatField(k)
						if key == "" {
							continue
						}
						window.Scope[key] = sanitizeHeartbeatField(v)
					}
				}
				sanitized.Limits = append(sanitized.Limits, window)
			}
		}
		out = append(out, sanitized)
	}
	return out
}

// Fleet headroom reading states (hivecommons/hive#26148, RFC #5691 slice 2).
// The hub stores freshness and error category precisely so these stay
// distinguishable: a stale last-good reading is a measurement, an
// unauthenticated or rate-limited probe is not, and measured exhaustion is
// neither.
const (
	fleetHeadroomStateOK              = "ok"
	fleetHeadroomStateExhausted       = "exhausted"
	fleetHeadroomStateStale           = "stale"
	fleetHeadroomStateRateLimited     = "rate_limited"
	fleetHeadroomStateUnauthenticated = "unauthenticated"
	fleetHeadroomStateUnknown         = "unknown"
)

// fleetHeadroomReadingState derives one reading's state. A reading with an
// error cause and no stale marker measured nothing (unauthenticated,
// rate-limited, or unknown why); a stale reading is a kept last-good
// measurement marked stale — by the spoke through a rate-limit backoff, or
// by the hub because the reading is older than fleetHeadroomFreshBound and
// nobody has confirmed it since; otherwise the probe's own exhaustion
// verdict stands. Scoped model caps never enter this verdict: rotation
// computes Available over account-wide windows only, because a scoped 100%
// limit once read as total exhaustion and parked an 11-agent fleet while the
// unscoped models answered normally.
func fleetHeadroomReadingState(f spoke.FleetProviderHeadroom, aged bool) string {
	if f.ErrorCause != "" && !f.Stale && !aged {
		switch f.ErrorCause {
		case "no_credentials":
			return fleetHeadroomStateUnauthenticated
		case "rate_limited":
			return fleetHeadroomStateRateLimited
		}
		return fleetHeadroomStateUnknown
	}
	if f.Stale || aged {
		return fleetHeadroomStateStale
	}
	if !f.Available {
		return fleetHeadroomStateExhausted
	}
	return fleetHeadroomStateOK
}

// fleetHeadroomPoolState is the worst state across a pool's spokes: measured
// exhaustion beats a degraded measurement, which beats staleness, which beats
// healthy. Unknown ranks above rate-limited (a throttled read says the
// provider was serving reads moments ago; an unclassified failure says
// nothing).
func fleetHeadroomPoolState(states []string) string {
	rank := map[string]int{
		fleetHeadroomStateExhausted:       4,
		fleetHeadroomStateUnauthenticated: 3,
		fleetHeadroomStateUnknown:         2,
		fleetHeadroomStateRateLimited:     1,
		fleetHeadroomStateStale:           1,
		fleetHeadroomStateOK:              0,
	}
	worst, worstRank := fleetHeadroomStateOK, 0
	for _, s := range states {
		if r := rank[s]; r > worstRank {
			worst, worstRank = s, r
		}
	}
	return worst
}

// FleetHeadroomSpokeReading is one spoke's contribution to a pool aggregate.
type FleetHeadroomSpokeReading struct {
	HiveID     string `json:"hive_id"`
	State      string `json:"state"`
	CapturedAt string `json:"captured_at,omitempty"`
	Stale      bool   `json:"stale,omitempty"`
	ErrorCause string `json:"error_cause,omitempty"`
}

// FleetHeadroomPool is one quota pool's aggregated reading
// (hivecommons/hive#26148, RFC #5691 slice 2). The hub aggregates by pool key
// and never calls provider usage endpoints itself — every number here came
// from a spoke's heartbeat.
type FleetHeadroomPool struct {
	// Provider is the rotation provider name (e.g. "anthropic").
	Provider string `json:"provider"`
	// PoolKey is the pool identity the spokes reported (operator pool_id or
	// credential path); empty for the provider-only fallback.
	PoolKey string `json:"pool_key,omitempty"`
	// PoolSource is where the identity came from: operator, credential, or
	// provider (the fallback).
	PoolSource string `json:"pool_source,omitempty"`
	// LowConfidence marks provider-only aggregation: no pool identity was
	// derivable, so spokes were grouped by provider alone.
	LowConfidence bool `json:"low_confidence,omitempty"`
	// State is the worst reading state across the pool's spokes.
	State string `json:"state"`
	// Spokes are the per-spoke readings, sorted by hive id.
	Spokes []FleetHeadroomSpokeReading `json:"spokes"`
	// BindingPacePctPerHour is the binding constraint across the pool's
	// UNSCOPED limit windows: the minimum of remaining-percent divided by
	// hours-to-reset. Two windows at 63% over 2.6h and 33% over 6.1h are very
	// different allowances, and which one binds depends on burn rate — a
	// collapsed max loses exactly that. nil when no unscoped window with a
	// future reset was reported.
	BindingPacePctPerHour *float64 `json:"binding_pace_pct_per_hour,omitempty"`
	// BindingWindow is the unscoped window that produced
	// BindingPacePctPerHour, so an operator can see which limit binds.
	BindingWindow *rotation.LimitWindow `json:"binding_window,omitempty"`
}

// computeFleetHeadroom aggregates the spokes' reported readings by quota
// pool. Pool identity precedence is applied spoke-side (operator pool_id
// wins, credential source is the default); the hub only groups by the
// reported key, marking provider-only groups low-confidence. Scoped
// (model-class) windows are excluded from the availability verdict and the
// binding pace — they constrain the matching model, never the provider.
// Readings older than fleetHeadroomFreshBound read as stale and stop
// feeding the pace: a spoke that stopped heartbeating keeps its last
// readings in the registry until eviction, and without the bound its final
// reading would keep the pool ok forever.
func computeFleetHeadroom(hives []RegistryEntry, now time.Time) []FleetHeadroomPool {
	pools := make(map[fleetHeadroomPoolKey]*FleetHeadroomPool)
	states := make(map[fleetHeadroomPoolKey][]string)
	for _, h := range hives {
		for _, f := range h.ProviderHeadroom {
			if f.Provider == "" {
				continue
			}
			k := fleetHeadroomPoolKey{f.Provider, f.PoolKey}
			p, ok := pools[k]
			if !ok {
				p = &FleetHeadroomPool{
					Provider:      f.Provider,
					PoolKey:       f.PoolKey,
					PoolSource:    f.PoolSource,
					LowConfidence: f.PoolSource == spoke.FleetPoolSourceProvider || f.PoolKey == "",
				}
				pools[k] = p
				states[k] = nil
			}
			aged := fleetHeadroomReadingAged(f, now)
			state := fleetHeadroomReadingState(f, aged)
			states[k] = append(states[k], state)
			// The spoke-level Stale flag is the spoke's own rate-limit
			// marker; aged adds the hub's freshness verdict so the row's
			// stale flag always agrees with its state.
			p.Spokes = append(p.Spokes, FleetHeadroomSpokeReading{
				HiveID:     h.ID,
				State:      state,
				CapturedAt: f.CapturedAt,
				Stale:      f.Stale || aged,
				ErrorCause: f.ErrorCause,
			})
			// Binding pace over UNSCOPED windows only: the minimum of
			// remaining percent per hour-to-reset across every window every
			// spoke in the pool reported. Aged readings are excluded — a
			// spoke-marked stale reading is minutes old and still counts,
			// but a reading nobody has refreshed extrapolates a frozen
			// measurement over a shrinking window.
			if aged {
				continue
			}
			for _, w := range f.Limits {
				if !w.AccountWide() || !w.ResetAt.After(now) {
					continue
				}
				hours := w.ResetAt.Sub(now).Hours()
				if hours <= 0 {
					continue
				}
				pace := float64(w.PctRemaining) / hours
				if p.BindingPacePctPerHour == nil || pace < *p.BindingPacePctPerHour {
					v := pace
					p.BindingPacePctPerHour = &v
					wCopy := w
					p.BindingWindow = &wCopy
				}
			}
		}
	}
	out := make([]FleetHeadroomPool, 0, len(pools))
	for k, p := range pools {
		p.State = fleetHeadroomPoolState(states[k])
		sort.Slice(p.Spokes, func(i, j int) bool { return p.Spokes[i].HiveID < p.Spokes[j].HiveID })
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].PoolKey < out[j].PoolKey
	})
	return out
}

// fleetHeadroomPoolKey is the aggregation key: provider plus pool identity.
// Two providers never share a quota pool, and two different identities on
// one provider are two pools — an identity mismatch between spokes of one
// deployment shows up as two pools rather than a silent merge.
type fleetHeadroomPoolKey struct{ provider, key string }

// handleFleetHeadroom is GET /api/saas/admin/fleet-headroom: the fleet's
// provider headroom aggregated by quota pool (hivecommons/hive#26148, RFC
// #5691 slice 2). Admin-gated — the readings expose subscription usage of
// the operators' accounts. The hub aggregates what spokes reported by
// heartbeat and never calls a provider usage endpoint itself.
func (s *HubServer) handleFleetHeadroom(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	hives := make([]RegistryEntry, len(s.registry.Hives))
	copy(hives, s.registry.Hives)
	s.mu.RUnlock()
	pools := computeFleetHeadroom(hives, time.Now().UTC())
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"pools":      pools,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
}
