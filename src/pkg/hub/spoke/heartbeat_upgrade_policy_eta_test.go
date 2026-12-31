package spoke

import (
	"encoding/json"
	"testing"
)

// #10256: the hub's next-update ETA decodes from the heartbeat response, and an
// older hub that does not send it leaves the field empty (unknown).
func TestHeartbeatUpgradePolicyDecodesNextUpdateAt(t *testing.T) {
	var resp HeartbeatResponse
	if err := json.Unmarshal([]byte(`{"ok":true,"upgrade_policy":{"hub_managed":true,"channel":"stable","target_resolved":true,"next_update_at":"2026-10-03T13:00:00Z","next_update_status":"queued"}}`), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.UpgradePolicy == nil || resp.UpgradePolicy.NextUpdateAt != "2026-10-03T13:00:00Z" || resp.UpgradePolicy.NextUpdateStatus != "queued" {
		t.Fatalf("UpgradePolicy = %+v, want next_update_at/status decoded", resp.UpgradePolicy)
	}

	var old HeartbeatResponse
	if err := json.Unmarshal([]byte(`{"ok":true,"upgrade_policy":{"hub_managed":true,"channel":"stable","target_resolved":true}}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.UpgradePolicy == nil || old.UpgradePolicy.NextUpdateAt != "" {
		t.Fatalf("UpgradePolicy = %+v, want empty NextUpdateAt from an older hub", old.UpgradePolicy)
	}
}

// #28744: the hub relays an instant hive's cooldown — and an interval hive's
// own minimum — on the same two fields, so they must decode here; an older
// hub that does not send them leaves both empty (unknown).
func TestHeartbeatUpgradePolicyDecodesCooldownFields(t *testing.T) {
	var resp HeartbeatResponse
	if err := json.Unmarshal([]byte(`{"ok":true,"upgrade_policy":{"hub_managed":true,"schedule":"interval","target_resolved":true,"cooldown_seconds":43200,"next_eligible_at":"2026-10-03T19:00:00Z"}}`), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.UpgradePolicy == nil || resp.UpgradePolicy.CooldownSeconds != 43200 || resp.UpgradePolicy.NextEligibleAt != "2026-10-03T19:00:00Z" {
		t.Fatalf("UpgradePolicy = %+v, want cooldown_seconds/next_eligible_at decoded", resp.UpgradePolicy)
	}

	var old HeartbeatResponse
	if err := json.Unmarshal([]byte(`{"ok":true,"upgrade_policy":{"hub_managed":true,"schedule":"instant","target_resolved":true}}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.UpgradePolicy == nil || old.UpgradePolicy.CooldownSeconds != 0 || old.UpgradePolicy.NextEligibleAt != "" {
		t.Fatalf("UpgradePolicy = %+v, want empty cooldown fields from an older hub", old.UpgradePolicy)
	}
}
