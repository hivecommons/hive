package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

func TestSecurityAdvisoriesEndpointServesCountsOnly(t *testing.T) {
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/myorg/repo1":
			_, _ = w.Write([]byte(`{"full_name":"myorg/repo1","permissions":{"admin":true}}`))
		case "/repos/myorg/repo1/security-advisories":
			_, _ = w.Write([]byte(`[
				{"ghsa_id":"GHSA-aaaa-bbbb-cccc","summary":"embargoed","description":"secret detail","state":"triage","severity":"high","credits":[{"login":"finder"}]},
				{"ghsa_id":"GHSA-dddd-eeee-ffff","summary":"old","description":"fixed","state":"closed"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = ghpkg.NewClientForTest(gh.URL, "myorg", []string{"repo1"}, acmmEvalTestLogger())
	s.RegisterAPI(deps)

	rec := doGet(s, "/api/security-advisories")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, leaked := range []string{"ghsa", "GHSA", "summary", "description", "embargoed", "secret", "credits", "finder", "severity"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("endpoint leaks advisory detail %q: %s", leaked, body)
		}
	}
	var got ghpkg.SecurityAdvisoryCounts
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Known || got.Open != 1 || got.Triage != 1 || got.Closed != 1 || len(got.Repos) != 1 || got.Repos[0].Repo != "myorg/repo1" {
		t.Fatalf("counts = %+v, want known, 1 open (triage), 1 closed for myorg/repo1", got)
	}
}

func TestSecurityAdvisoriesEndpointWithoutGitHubIsUnknown(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	deps := testDeps(t)
	deps.GHClient = nil
	s.RegisterAPI(deps)

	rec := doGet(s, "/api/security-advisories")
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("status %d, body %s: %v", rec.Code, rec.Body, err)
	}
	if got["known"] != false || got["reason"] == "" {
		t.Fatalf("no GitHub client must read as unknown with a reason, got %v", got)
	}
}
