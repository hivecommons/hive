package spoke

import (
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// OwnerActionPolicy holds local enrollment and opt-in, never hub-supplied
// settings. Dispatch is serialized by the heartbeat loop.
type OwnerActionPolicy struct {
	hiveID    string
	publicKey string
	kinds     []string
	dashboard config.DashboardConfig
	consumed  map[string]int64
}

func NewOwnerActionPolicy(hiveID string, hub config.HubConfig, dashboard config.DashboardConfig) *OwnerActionPolicy {
	return &OwnerActionPolicy{
		hiveID:    hiveID,
		publicKey: strings.TrimSpace(hub.OwnerActionPublicKey),
		kinds:     slices.Clone(hub.OwnerActions),
		dashboard: config.DashboardConfig{AuthorizedUsers: slices.Clone(dashboard.AuthorizedUsers)},
		consumed:  make(map[string]int64),
	}
}

func (p *OwnerActionPolicy) dispatch(resp *HeartbeatResponse, callback OwnerActionCallback, now time.Time, logger *slog.Logger) string {
	if resp.OwnerAction == nil {
		return ""
	}
	a := resp.OwnerAction
	if !p.allows(resp, now) {
		logger.Info("owner action ignored: local authorization failed", "action_id", a.ID, "kind", a.Kind, "requested_by", a.RequestedBy)
		return ""
	}
	if callback == nil {
		return ""
	}
	for id, expiresAt := range p.consumed {
		if expiresAt <= now.Unix() {
			delete(p.consumed, id)
		}
	}
	if _, seen := p.consumed[a.ID]; seen {
		return a.ID
	}
	id := a.ID
	p.consumed[id] = a.Approval.ExpiresAt
	logger.Info("audit: owner action authorized", "action_id", id, "kind", a.Kind, "requested_by", a.RequestedBy)
	callback(a)
	return id
}

func (p *OwnerActionPolicy) allows(resp *HeartbeatResponse, now time.Time) bool {
	if p == nil || !resp.signatureVerified || resp.SigHiveID != p.hiveID ||
		!strings.HasPrefix(p.hiveID, "byo-") || p.publicKey == "" {
		return false
	}
	a := resp.OwnerAction
	switch a.Kind {
	case "upgrade", "switch_channel", "restart", "breaker", "reset_agent_restarts":
	default:
		return false
	}
	role, _ := p.dashboard.AuthorizedRole(a.RequestedBy)
	if role != config.RoleOwner || !slices.Contains(p.kinds, a.Kind) {
		return false
	}
	for _, hubKey := range SpokeSSOPublicKeys() {
		if strings.EqualFold(p.publicKey, hubKey) {
			return false
		}
	}
	return a.Approval.Verify(p.publicKey, p.hiveID, a.ID, a.Kind, a.Args, a.RequestedBy, now)
}
