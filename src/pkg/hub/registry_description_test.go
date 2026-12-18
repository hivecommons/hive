package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRegistryDescriptionFromHeartbeat(t *testing.T) {
	srv := newHubServerForTest(t)
	srv.setHubSecret("")

	for _, step := range []struct {
		name string
		wire string
		want string
	}{
		{name: "publish description", wire: `,"description":"  API & tooling for contributors  "`, want: "API & tooling for contributors"},
		{name: "legacy heartbeat", want: "API & tooling for contributors"},
		{name: "clear description", wire: `,"description":""`},
		{name: "omit whitespace", wire: `,"description":"  "`},
		{name: "omit markup", wire: `,"description":"<b>Markup</b>"`},
		{name: "omit link", wire: `,"description":"https://example.com"`},
		{name: "omit multiple lines", wire: `,"description":"first\nsecond"`},
		{name: "omit overlong description", wire: `,"description":"` + strings.Repeat("é", 201) + `"`},
		{name: "publish updated description", wire: `,"description":"Updated description"`, want: "Updated description"},
	} {
		t.Run(step.name, func(t *testing.T) {
			body := `{"hive_id":"description-hive","org":"testorg","primary_repo":"testrepo","is_public":true` + step.wire + `}`
			beat := httptest.NewRecorder()
			srv.mux.ServeHTTP(beat, httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(body)))
			if beat.Code != http.StatusOK {
				t.Fatalf("heartbeat status = %d, body = %s", beat.Code, beat.Body.String())
			}

			registry := httptest.NewRecorder()
			srv.mux.ServeHTTP(registry, httptest.NewRequest(http.MethodGet, "/api/registry", nil))
			if registry.Code != http.StatusOK {
				t.Fatalf("registry status = %d, body = %s", registry.Code, registry.Body.String())
			}
			var resp struct {
				Hives []struct {
					ID          string          `json:"id"`
					Description json.RawMessage `json:"description"`
				} `json:"hives"`
			}
			if err := json.Unmarshal(registry.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode registry: %v", err)
			}
			if len(resp.Hives) != 1 || resp.Hives[0].ID != "description-hive" {
				t.Fatalf("expected public description-hive row, got %s", registry.Body.String())
			}
			raw := resp.Hives[0].Description
			if step.want == "" {
				if raw != nil {
					t.Fatalf("description should be omitted, got %s", raw)
				}
				return
			}
			var got string
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("decode description %s: %v", raw, err)
			}
			if got != step.want {
				t.Errorf("description = %q, want %q", got, step.want)
			}
		})
	}
}
