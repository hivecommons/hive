package spoke

import (
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/rotation"
)

// Fleet headroom pool-identity sources (hivecommons/hive#26148, RFC #5691
// slice 2). Precedence: an operator-supplied pool_id wins; the
// credential-source-derived identity (mount path / secret reference) is the
// default, because spokes sharing a credential are definitionally sharing a
// pool; provider-only aggregation is a last resort and is marked
// low-confidence by the hub.
const (
	// FleetPoolSourceOperator marks a pool identity the operator stated as
	// governor.rotation.providers.<name>.pool_id.
	FleetPoolSourceOperator = "operator"
	// FleetPoolSourceCredential marks a pool identity derived from the
	// credential the usage probe reads (rotation.CredentialPoolKey).
	FleetPoolSourceCredential = "credential"
	// FleetPoolSourceProvider marks the provider-only fallback: no pool
	// identity was derivable, so the hub aggregates by provider alone and
	// must mark the pool low-confidence.
	FleetPoolSourceProvider = "provider"
)

// FleetProviderHeadroom is one provider's normalized capacity reading as a
// spoke reports it to the hub (hivecommons/hive#26148, RFC #5691 slice 2,
// reusing RFC #5698's limit-window shape). The reading is a LIST of limit
// windows, never a scalar: short-term, weekly and scoped limits reset
// independently, and collapsing them to a max loses the binding constraint.
// Freshness (CapturedAt, Stale) and the error category (ErrorCause) travel
// with the reading so stale, unknown, unauthenticated, rate-limited and
// exhausted states stay distinguishable on the hub. PoolKey/PoolSource carry
// the quota-pool identity the hub aggregates by. Nothing here is credential
// material: the pool key names a path or an operator-chosen id, never a
// secret.
type FleetProviderHeadroom struct {
	// Provider is the rotation provider name (e.g. "anthropic").
	Provider string `json:"provider"`
	// PoolKey is the quota-pool identity: the operator-stated pool_id, or the
	// credential path the probe read. Empty when no identity was derivable
	// (PoolSource "provider").
	PoolKey string `json:"pool_key,omitempty"`
	// PoolSource is one of the FleetPoolSource* constants.
	PoolSource string `json:"pool_source,omitempty"`
	// Available is the probe's exhaustion verdict under the spoke's own
	// configured threshold; false with an empty ErrorCause and a CapturedAt
	// means measured exhaustion, not a failed probe.
	Available bool `json:"available"`
	// Limits are the RFC #5698 normalized limit windows.
	Limits []rotation.LimitWindow `json:"limits,omitempty"`
	// CapturedAt is when the reading was measured (RFC3339); empty means
	// unknown.
	CapturedAt string `json:"captured_at,omitempty"`
	// Stale is true when a transient rate limit forced reuse of a recent
	// last-good reading.
	Stale bool `json:"stale,omitempty"`
	// ErrorCause is the rotation ProbeErrorCause ("rate_limited",
	// "no_credentials", …) when the probe produced no usable reading; empty
	// when it did.
	ErrorCause string `json:"error_cause,omitempty"`
}

// maxFleetHeadroomProviders bounds the reported block. A hive runs a handful
// of providers; anything larger is a broken or hostile spoke.
const maxFleetHeadroomProviders = 16

// FleetHeadroomFromResponse normalizes one HeadroomResponse snapshot into
// the heartbeat's fleet-headroom block. It reads only already-stored probe
// results (the rotation manager's locked snapshot or the publish-only
// publisher's), so it is safe on every beat including the minimal upgrading
// beat. Providers config supplies the operator-stated pool_id precedence.
func FleetHeadroomFromResponse(resp rotation.HeadroomResponse, providers map[string]config.ProviderRotationConfig) []FleetProviderHeadroom {
	out := make([]FleetProviderHeadroom, 0, len(resp.Providers))
	for _, h := range resp.Providers {
		if len(out) >= maxFleetHeadroomProviders {
			break
		}
		if h.Provider == "" {
			continue
		}
		f := FleetProviderHeadroom{
			Provider:   h.Provider,
			Available:  h.Available,
			Stale:      h.Stale,
			ErrorCause: string(h.ProbeErrCause),
		}
		if !h.CapturedAt.IsZero() {
			f.CapturedAt = h.CapturedAt.UTC().Format(time.RFC3339)
		}
		if len(h.Limits) > 0 {
			f.Limits = append([]rotation.LimitWindow(nil), h.Limits...)
		}
		// Pool identity precedence: operator-supplied pool_id wins; the
		// credential-source-derived identity is the default; provider-only is
		// the low-confidence last resort.
		if pc, ok := providers[h.Provider]; ok && pc.PoolID != "" {
			f.PoolKey, f.PoolSource = pc.PoolID, FleetPoolSourceOperator
		} else if key := rotation.CredentialPoolKey(h.Provider); key != "" {
			f.PoolKey, f.PoolSource = key, FleetPoolSourceCredential
		} else {
			f.PoolKey, f.PoolSource = "", FleetPoolSourceProvider
		}
		out = append(out, f)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
