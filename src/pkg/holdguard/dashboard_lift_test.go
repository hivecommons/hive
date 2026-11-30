package holdguard

import (
	"testing"
	"time"
)

func TestWithTrustedDashboardActor(t *testing.T) {
	at := time.Date(2026, 10, 22, 18, 19, 0, 0, time.UTC)
	hiveLift := GateLift{LiftedAt: at, LatestPushAt: at.Add(-time.Hour), ActorIsHive: true, ActorIsBot: true, DashboardActor: "alice"}
	trusted := func(login string) bool { return login == "alice" }

	got := hiveLift.WithTrustedDashboardActor(trusted)
	if got.ActorIsHive || got.ActorIsBot || !LiftCoversCurrentHead(got) {
		t.Fatalf("dashboard release by a trusted merger must read as a human lift, got %+v", got)
	}

	for name, lift := range map[string]GateLift{
		"untrusted actor":   {LiftedAt: at, LatestPushAt: at.Add(-time.Hour), ActorIsHive: true, ActorIsBot: true, DashboardActor: "mallory"},
		"no dashboard note": {LiftedAt: at, LatestPushAt: at.Add(-time.Hour), ActorIsHive: true, ActorIsBot: true},
		"other bot lift":    {LiftedAt: at, LatestPushAt: at.Add(-time.Hour), ActorIsBot: true, DashboardActor: "alice"},
	} {
		if got := lift.WithTrustedDashboardActor(trusted); got != lift || LiftCoversCurrentHead(got) {
			t.Fatalf("%s: lift must stay fail-closed, got %+v", name, got)
		}
	}
	if got := hiveLift.WithTrustedDashboardActor(nil); got != hiveLift {
		t.Fatalf("nil trust check must change nothing, got %+v", got)
	}
}
