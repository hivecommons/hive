package hub

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A member without ownership must not learn which hub admin set a charter
// override; the owner still sees the value and its provenance.
func TestMyHivesCharterOverrideProvenanceOwnerOnly(t *testing.T) {
	s, _ := newTunnelDashboardHub(t, tdDomain, true)
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: tdStranger, Hives: map[string]string{tdHive: "read"}}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.registry.Hives = []RegistryEntry{{
		ID: tdHive, Owner: tdOwner, HiveType: SelfServiceHiveType, Online: true,
		LastHeartbeat: time.Now().Format(time.RFC3339),
		CharterOverride: &RegistryCharterOverride{
			Value: "packaging", UpdatedAt: time.Now().Format(time.RFC3339), UpdatedBy: "hub-admin",
		},
	}}
	s.mu.Unlock()
	for user, wantBy := range map[string]bool{tdOwner: true, tdStranger: false} {
		body, err := s.buildMyHivesResponse(user, url.Values{})
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Hives []struct {
				Override *RegistryCharterOverride `json:"charterOverride"`
			} `json:"hives"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Hives) != 1 || got.Hives[0].Override == nil || got.Hives[0].Override.Value != "packaging" {
			t.Fatalf("%s: override missing: %s", user, body)
		}
		if has := strings.Contains(got.Hives[0].Override.UpdatedBy, "hub-admin"); has != wantBy {
			t.Fatalf("%s: updated_by visible=%v, want %v", user, has, wantBy)
		}
	}
}
