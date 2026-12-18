package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

func TestSelfServiceUpgradeHeartbeat(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, runtime, schedule string
		landed                  *upgradeOutcome
		manual                  *dashboardUpgradeState
		outcome                 string
	}{
		{name: "unknown", runtime: "unknown"},
		{name: "local", runtime: "local", schedule: "manual"},
		{name: "host timer is not visible", runtime: "podman-quadlet", schedule: "external"},
		{name: "landed", runtime: "kubernetes", schedule: "external",
			landed: &upgradeOutcome{TargetSHA: "1234567", CompletedAt: now}, outcome: "done"},
		{name: "newer manual failure", runtime: "docker-compose", schedule: "external",
			landed:  &upgradeOutcome{TargetSHA: "1234567", CompletedAt: now.Add(-time.Hour)},
			manual:  &dashboardUpgradeState{Target: "2345678", State: dashboardUpgradeStateFailed, UpdatedAt: now},
			outcome: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := selfServiceUpgradeReport(tc.runtime, tc.landed, tc.manual)
			raw, err := json.Marshal(spoke.HeartbeatPayload{SelfServiceUpgrade: report})
			if err != nil {
				t.Fatal(err)
			}
			text := string(raw)
			for key, want := range map[string]string{"schedule": tc.schedule, "outcome": tc.outcome} {
				if want == "" {
					if strings.Contains(text, `"`+key+`":`) {
						t.Errorf("heartbeat should omit %s", key)
					}
				} else if !strings.Contains(text, `"`+key+`":"`+want+`"`) {
					t.Errorf("heartbeat should include %s=%s", key, want)
				}
			}
			if tc.runtime == "unknown" && strings.Contains(text, `"self_service_upgrade"`) {
				t.Error("heartbeat should omit its upgrade report when nothing is known")
			}
		})
	}
}
