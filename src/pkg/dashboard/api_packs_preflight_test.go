package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

type packPreflightResponse struct {
	Level    int                      `json:"level"`
	Name     string                   `json:"name"`
	Requires []string                 `json:"requires"`
	Ready    bool                     `json:"ready"`
	Unmet    []config.PackRequirement `json:"unmet"`
	Notes    []string                 `json:"notes"`
}

func getPackPreflight(t *testing.T, srv *Server, level string) (int, packPreflightResponse) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/packs/"+level+"/preflight", nil)
	req.SetPathValue("level", level)
	markOwnerRequest(req)
	w := httptest.NewRecorder()
	srv.handlePackPreflight(w, req)
	var resp packPreflightResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode preflight: %v; body=%s", err, w.Body.String())
		}
	}
	return w.Code, resp
}

// For every level: apply the pack to a fresh config (no model endpoint, no
// classifier backend) and the preflight names exactly what the level's pack
// declares, so the check and the pack cannot drift (hivecommons/hive#20520).
func TestPackPreflightMatchesDeclaredRequirementsPerLevel(t *testing.T) {
	t.Setenv(config.LiteLLMEndpointEnv, "")
	for _, pack := range config.ACMMPacks() {
		t.Run("L"+strconv.Itoa(pack.Level), func(t *testing.T) {
			srv := newFullServer(t)
			// This test exercises config-only requirements, not GitHub grants.
			srv.deps.Config.Project.Forge = config.ForgeForgejo
			if _, err := srv.ApplyPackForce(pack.Level); err != nil {
				t.Fatalf("ApplyPackForce(%d): %v", pack.Level, err)
			}
			code, resp := getPackPreflight(t, srv, strconv.Itoa(pack.Level))
			if code != http.StatusOK {
				t.Fatalf("status = %d", code)
			}
			got := []string{}
			for _, r := range resp.Unmet {
				got = append(got, r.ID)
			}
			want := []string{}
			for _, id := range pack.Requires {
				if id != config.PackRequirementGitHubAppPermissions {
					want = append(want, id)
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("L%d unmet = %v, want the declared %v", pack.Level, got, want)
			}
			if resp.Ready != (len(want) == 0) {
				t.Errorf("L%d ready = %v with unmet %v", pack.Level, resp.Ready, got)
			}
		})
	}
}

// The field case: moving to L5 with no endpoint must name the input
// classifier and the Trajectory Review reviewer before the apply.
func TestPackPreflightL5WithoutEndpointNamesClassifierAndReviewer(t *testing.T) {
	t.Setenv(config.LiteLLMEndpointEnv, "")
	srv := newFullServer(t)
	srv.deps.Config.Project.Forge = config.ForgeForgejo

	code, resp := getPackPreflight(t, srv, "5")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if resp.Level != 5 || resp.Ready {
		t.Fatalf("level=%d ready=%v, want level 5 not ready", resp.Level, resp.Ready)
	}
	byID := map[string]config.PackRequirement{}
	for _, r := range resp.Unmet {
		byID[r.ID] = r
	}
	for _, id := range []string{config.PackRequirementIoscanClassifier, config.PackRequirementTrajectoryReviewer} {
		r, ok := byID[id]
		if !ok {
			t.Errorf("preflight unmet = %+v, missing %q", resp.Unmet, id)
			continue
		}
		if r.Reason == "" || r.Settings == "" || r.Anchor == "" {
			t.Errorf("%s = %+v, want reason, settings and anchor", id, r)
		}
	}

	// Once an endpoint and model resolve, both are met.
	srv.deps.Config.Governor.LiteLLM.Endpoint = "http://litellm:4000"
	srv.deps.Config.Governor.LiteLLM.DefaultModel = "m"
	if _, resp := getPackPreflight(t, srv, "5"); !resp.Ready || len(resp.Unmet) != 0 {
		t.Errorf("with an endpoint and model: ready=%v unmet=%+v, want ready", resp.Ready, resp.Unmet)
	}
}

func TestPackPreflightRejectsBadLevel(t *testing.T) {
	srv := newFullServer(t)
	for _, level := range []string{"x", "0", "99"} {
		if code, _ := getPackPreflight(t, srv, level); code != http.StatusBadRequest {
			t.Errorf("level %q: status = %d, want 400", level, code)
		}
	}
}
