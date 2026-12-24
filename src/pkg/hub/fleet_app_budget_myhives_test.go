package hub

import (
	"encoding/json"
	"net/url"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// The GitHub App installation budget reading (#26148, RFC #5691 slice 3)
// exposes the operators' installation usage: the owner of the hive sees it,
// a read-only member does not, matching the admin-gated fleet rollup.
func TestMyHivesGitHubAppBudgetOwnerOnly(t *testing.T) {
	s, _ := newTunnelDashboardHub(t, tdDomain, true)
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: tdStranger, Hives: map[string]string{tdHive: "read"}}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.registry.Hives = []RegistryEntry{{
		ID: tdHive, Owner: tdOwner, HiveType: SelfServiceHiveType, Online: true,
		LastHeartbeat: time.Now().Format(time.RFC3339),
		GitHubAppBudget: &spoke.GitHubAppBudgetReport{
			AppID: 100, AppSlug: "acme-hive", InstallationID: 9,
			Remaining: 2000, Limit: 15000,
			CapturedAt: time.Now().UTC().Format(time.RFC3339),
		},
	}}
	s.mu.Unlock()
	for user, wantVisible := range map[string]bool{tdOwner: true, tdStranger: false} {
		body, err := s.buildMyHivesResponse(user, url.Values{})
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Hives []struct {
				Budget *spoke.GitHubAppBudgetReport `json:"githubAppBudget"`
			} `json:"hives"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Hives) != 1 {
			t.Fatalf("%s: expected one hive: %s", user, body)
		}
		if has := got.Hives[0].Budget != nil; has != wantVisible {
			t.Fatalf("%s: githubAppBudget visible=%v, want %v", user, has, wantVisible)
		}
		if wantVisible && got.Hives[0].Budget.Remaining != 2000 {
			t.Fatalf("%s: remaining = %d, want 2000", user, got.Hives[0].Budget.Remaining)
		}
	}
}
