package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The hold guard reads the dashboard's hold note to tell a dashboard release
// from the hive's own lift (#20450). It lives in pkg/github and keeps its own
// copy of the format; this pins the two together.
func TestDashboardHoldNoteReadableByHoldGuard(t *testing.T) {
	if got := dashboardActorNoteMarker(dashboardActorKindHold); got != ghpkg.DashboardHoldNoteMarker {
		t.Fatalf("marker = %q, the hold guard reads %q", got, ghpkg.DashboardHoldNoteMarker)
	}
	at := time.Date(2026, 10, 22, 18, 19, 0, 0, time.UTC)
	marker := dashboardActorNoteMarker(dashboardActorKindHold)
	for _, tc := range []struct {
		actor dashboardActor
		want  string
	}{
		{dashboardActor{User: "ibmid:x", GitHubLogin: "alice"}, "alice"},
		{dashboardActor{User: "bob"}, "bob"},
		{dashboardActor{User: "custom:ops-1"}, "custom:ops-1"},
	} {
		release := dashboardActorEntry("Hold released", tc.actor, dashboardActorLabelChange(nil, []string{"hold", "decision-needed"}), at)
		body := renderDashboardActorNote(marker, "", release)
		got, ok := ghpkg.ParseDashboardHoldRelease(body, "decision-needed")
		if !ok || got != tc.want {
			t.Fatalf("release by %+v: got %q ok=%v, want %q", tc.actor, got, ok, tc.want)
		}
		if _, ok := ghpkg.ParseDashboardHoldRelease(body, "on-hold"); ok {
			t.Fatalf("release by %+v must not read as removing a label it did not remove", tc.actor)
		}
		added := renderDashboardActorNote(marker, body, dashboardActorEntry("Hold added", tc.actor, dashboardActorLabelChange([]string{"hold"}, nil), at))
		if _, ok := ghpkg.ParseDashboardHoldRelease(added, "hold"); ok {
			t.Fatalf("a newer hold-added entry must not read as a release")
		}
	}
	owner := renderDashboardActorNote(marker, "", dashboardActorEntry("Hold released", dashboardActor{}, dashboardActorLabelChange(nil, []string{"hold"}), at))
	if _, ok := ghpkg.ParseDashboardHoldRelease(owner, "hold"); ok {
		t.Fatal("a release naming no identity must not read as anyone's")
	}
}
