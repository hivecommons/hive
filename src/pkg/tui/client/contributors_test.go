package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func contributorsServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/contributors" || r.Method != http.MethodGet {
			t.Errorf("request = %s %s, want GET /api/contributors", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server
}

// TestContributorsKeepsRowsThatShareADisplayName pins the identity rule: two
// registrations under one GitHub login are two rows, keyed by contributor_id.
func TestContributorsKeepsRowsThatShareADisplayName(t *testing.T) {
	server := contributorsServer(t, http.StatusOK, `{"contributors":[
	  {"contributor_id":"c-1","github_username":"octo","trust_tier":"trusted","active":true,"sessions":2,
	   "current_task":{"task_id":"t1","kind":"issue","repo":"hivecommons/hive","number":42,"title":"x"}},
	  {"contributor_id":"c-2","github_username":"octo","trust_tier":"newcomer","online":true}
	],"contributorPool":{}}`)

	got, err := newTestClient(t, server, "tok").Contributors(context.Background())
	if err != nil {
		t.Fatalf("Contributors() = %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("Contributors() returned %d rows, want 2 distinct registrations", len(got))
	}
	if got[0].ID != "c-1" || got[1].ID != "c-2" {
		t.Errorf("ids = %q, %q; want c-1, c-2 in server order", got[0].ID, got[1].ID)
	}
	if !got[0].Active || got[0].Sessions != 2 || got[0].CurrentTask == nil || got[0].CurrentTask.Number != 42 {
		t.Errorf("first row = %+v", got[0])
	}
	if got[1].Active || !got[1].Online || got[1].TrustTier != "newcomer" {
		t.Errorf("second row = %+v", got[1])
	}
}

func TestContributorsEmptyRosterIsNotAnError(t *testing.T) {
	server := contributorsServer(t, http.StatusOK, `{"contributors":[]}`)
	got, err := newTestClient(t, server, "tok").Contributors(context.Background())
	if err != nil {
		t.Fatalf("Contributors() = %v, want an empty roster", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("Contributors() = %#v, want a non-nil empty slice", got)
	}
}

func TestContributorsFailuresAreErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"server error":    {http.StatusInternalServerError, `{"error":"boom"}`},
		"forbidden":       {http.StatusForbidden, `{"error":"owner only"}`},
		"missing list":    {http.StatusOK, `{}`},
		"null list":       {http.StatusOK, `{"contributors":null}`},
		"undecodable":     {http.StatusOK, `not json`},
		"wrong list type": {http.StatusOK, `{"contributors":{}}`},
	} {
		t.Run(name, func(t *testing.T) {
			server := contributorsServer(t, tc.status, tc.body)
			got, err := newTestClient(t, server, "tok").Contributors(context.Background())
			if err == nil {
				t.Fatalf("Contributors() = %#v, nil; a failed read must not look like an empty roster", got)
			}
		})
	}
}
