package spoke

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// ownerActionConsumedFile records approved action IDs until their approval
// expires, so a redelivery after a restart (including one the action itself
// caused) does not run the action again.
const ownerActionConsumedFile = "owner-actions-consumed.json"

const (
	OwnerActionResultOK       = "ok"
	OwnerActionResultRejected = "rejected"
	ownerActionResultMaxLen   = 200
)

// ownerActionAck is what the next heartbeat reports for a delivered action.
type ownerActionAck struct {
	ID     string
	Result string
}

// OwnerActionPolicy holds local enrollment and opt-in, never hub-supplied
// settings. Dispatch is serialized by the heartbeat loop.
type OwnerActionPolicy struct {
	hiveID    string
	publicKey string
	kinds     []string
	dashboard config.DashboardConfig
	consumed  map[string]int64
	loaded    bool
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

func (p *OwnerActionPolicy) dispatch(resp *HeartbeatResponse, callback OwnerActionCallback, now time.Time, logger *slog.Logger) ownerActionAck {
	if resp == nil || resp.OwnerAction == nil {
		return ownerActionAck{}
	}
	a := resp.OwnerAction
	if a.ID == "" || len(a.ID) > 128 {
		return ownerActionAck{}
	}
	if !p.allows(resp, now) {
		logger.Info("owner action ignored: local authorization failed", "action_id", a.ID, "kind", a.Kind, "requested_by", a.RequestedBy)
		return ownerActionAck{ID: a.ID, Result: OwnerActionResultRejected}
	}
	if callback == nil {
		return ownerActionAck{ID: a.ID, Result: "failed: this spoke cannot run owner actions"}
	}
	if err := p.load(); err != nil {
		// An unreadable or corrupt record cannot prove an approval has not
		// already run, so fail closed, as an unwritable one does below.
		logger.Error("owner action not run: replay record unusable", "action_id", a.ID, "kind", a.Kind, "path", p.consumedPath(), "error", err)
		return ownerActionAck{ID: a.ID, Result: ownerActionFailure(fmt.Errorf("replay record unusable: %w", err))}
	}
	for id, expiresAt := range p.consumed {
		if expiresAt <= now.Unix() {
			delete(p.consumed, id)
		}
	}
	if _, seen := p.consumed[a.ID]; seen {
		logger.Info("owner action already run; acknowledging the redelivery only", "action_id", a.ID, "kind", a.Kind)
		return ownerActionAck{ID: a.ID, Result: OwnerActionResultOK}
	}
	// Record before acting: a restart may end this process before the ack.
	p.consumed[a.ID] = a.Approval.ExpiresAt
	if err := p.save(); err != nil {
		delete(p.consumed, a.ID)
		logger.Error("owner action not run: could not record it against replay", "action_id", a.ID, "kind", a.Kind, "error", err)
		return ownerActionAck{ID: a.ID, Result: ownerActionFailure(fmt.Errorf("could not record the action against replay: %w", err))}
	}
	logger.Info("audit: owner action authorized", "action_id", a.ID, "kind", a.Kind, "requested_by", a.RequestedBy)
	if err := callback(a); err != nil {
		logger.Warn("owner action failed", "action_id", a.ID, "kind", a.Kind, "requested_by", a.RequestedBy, "error", err)
		return ownerActionAck{ID: a.ID, Result: ownerActionFailure(err)}
	}
	logger.Info("audit: owner action applied", "action_id", a.ID, "kind", a.Kind, "requested_by", a.RequestedBy)
	return ownerActionAck{ID: a.ID, Result: OwnerActionResultOK}
}

func ownerActionFailure(err error) string {
	msg := "failed: " + strings.Join(strings.Fields(err.Error()), " ")
	if len(msg) > ownerActionResultMaxLen {
		msg = msg[:ownerActionResultMaxLen]
	}
	return msg
}

func (p *OwnerActionPolicy) consumedPath() string {
	return filepath.Join(spokeVerifierStateDir, ownerActionConsumedFile)
}

// load reads the persisted replay record once. A missing record is an empty
// one; any other read or parse error is returned and load retries on the next
// dispatch, so the policy stays closed until the record is readable again.
func (p *OwnerActionPolicy) load() error {
	if p.loaded {
		return nil
	}
	raw, err := os.ReadFile(p.consumedPath())
	if err != nil {
		if os.IsNotExist(err) {
			p.loaded = true
			return nil
		}
		return err
	}
	var stored map[string]int64
	if err := json.Unmarshal(raw, &stored); err != nil {
		return fmt.Errorf("corrupt: %w", err)
	}
	for id, exp := range stored {
		p.consumed[id] = exp
	}
	p.loaded = true
	return nil
}

func (p *OwnerActionPolicy) save() error {
	raw, err := json.Marshal(p.consumed)
	if err != nil {
		return err
	}
	path := p.consumedPath()
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+ownerActionConsumedFile+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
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
