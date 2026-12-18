package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// advisoryServer serves GET /repos/{o}/{r} and the advisory listing for the
// repos it holds, counting every call so a test can prove the cache held and
// that no listing follows a failed access check.
type advisoryServer struct {
	mu       sync.Mutex
	admin    map[string]bool     // "o/r" -> permissions.admin
	states   map[string][]string // "o/r" -> one state per advisory
	listCode map[string]int      // "o/r" -> non-200 status for the listing
	repoGets int
	lists    int
}

func (s *advisoryServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 3 || parts[0] != "repos" {
			http.NotFound(w, r)
			return
		}
		full := parts[1] + "/" + parts[2]
		w.Header().Set("Content-Type", "application/json")
		switch {
		case len(parts) == 3:
			s.repoGets++
			_ = json.NewEncoder(w).Encode(map[string]any{"full_name": full, "permissions": map[string]bool{"admin": s.admin[full], "push": true, "pull": true}})
		case len(parts) == 4 && parts[3] == "security-advisories":
			s.lists++
			if code := s.listCode[full]; code != 0 {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"message":"Resource not accessible"}`))
				return
			}
			all := s.states[full]
			start := 0
			if a := r.URL.Query().Get("after"); a != "" {
				_, _ = fmt.Sscanf(a, "c%d", &start)
			}
			end := min(start+securityAdvisoryPerPage, len(all))
			if end < len(all) {
				w.Header().Set("Link", fmt.Sprintf(`<%s%s?after=c%d&per_page=%d>; rel="next"`, "http://"+r.Host, r.URL.Path, end, securityAdvisoryPerPage))
			}
			page := make([]map[string]any, 0, end-start)
			for i, st := range all[start:end] {
				page = append(page, map[string]any{
					"ghsa_id":     fmt.Sprintf("GHSA-xxxx-xxxx-%04d", start+i),
					"summary":     "embargoed summary",
					"description": "embargoed description",
					"severity":    "critical",
					"state":       st,
					"credits":     []map[string]any{{"login": "reporter", "type": "reporter"}},
				})
			}
			_ = json.NewEncoder(w).Encode(page)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newAdvisoryClient(t *testing.T, srv *httptest.Server, repos ...string) *Client {
	t.Helper()
	resetRESTAccountingForTest(t, time.Now())
	return NewClientForTest(srv.URL, "o", repos, testLogger())
}

func TestSecurityAdvisoryCountsReturnsOnlyCountsByState(t *testing.T) {
	prev := securityAdvisoryPerPage
	securityAdvisoryPerPage = 2
	t.Cleanup(func() { securityAdvisoryPerPage = prev })
	s := &advisoryServer{
		admin:  map[string]bool{"o/r": true},
		states: map[string][]string{"o/r": {"triage", "draft", "triage", "closed", "closed", "published", "closed"}},
	}
	c := newAdvisoryClient(t, s.start(t), "r")

	got := c.SecurityAdvisoryCounts(context.Background(), time.Now())
	if !got.Known || got.Open != 3 || got.Triage != 2 || got.Draft != 1 || got.Closed != 3 || got.Published != 1 {
		t.Fatalf("counts = %+v, want known open=3 triage=2 draft=1 closed=3 published=1 across 4 pages", got)
	}
	if len(got.Repos) != 1 || got.Repos[0].Repo != "o/r" || !got.Repos[0].Known || got.Repos[0].Open != 3 {
		t.Fatalf("repos = %+v, want one known o/r with 3 open", got.Repos)
	}
	body, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"summary", "description", "ghsa", "GHSA", "credits", "reporter", "severity", "critical", "embargoed"} {
		if strings.Contains(string(body), leaked) {
			t.Fatalf("payload carries advisory detail %q: %s", leaked, body)
		}
	}
}

func TestSecurityAdvisoryCountsCachesForTheTTL(t *testing.T) {
	s := &advisoryServer{admin: map[string]bool{"o/r": true}, states: map[string][]string{"o/r": {"triage"}}}
	c := newAdvisoryClient(t, s.start(t), "r")
	now := time.Now()

	c.SecurityAdvisoryCounts(context.Background(), now)
	c.SecurityAdvisoryCounts(context.Background(), now.Add(securityAdvisoryTTL-time.Second))
	if s.lists != 1 || s.repoGets != 1 {
		t.Fatalf("within the TTL: %d listings, %d repo reads, want 1 each", s.lists, s.repoGets)
	}
	s.mu.Lock()
	s.states["o/r"] = []string{"triage", "draft"}
	s.mu.Unlock()
	got := c.SecurityAdvisoryCounts(context.Background(), now.Add(securityAdvisoryTTL))
	if s.lists != 2 || got.Open != 2 {
		t.Fatalf("after the TTL: %d listings, open %d, want a fresh read showing 2", s.lists, got.Open)
	}
}

func TestSecurityAdvisoryCountsNonAdminTokenIsUnknownNotZero(t *testing.T) {
	s := &advisoryServer{admin: map[string]bool{"o/r": false}, states: map[string][]string{"o/r": {"closed", "closed"}}}
	c := newAdvisoryClient(t, s.start(t), "r")

	got := c.SecurityAdvisoryCounts(context.Background(), time.Now())
	if got.Known || got.Repos[0].Known {
		t.Fatalf("a non-admin token must read as unknown, got %+v", got)
	}
	if got.Closed != 0 || got.Repos[0].Closed != 0 {
		t.Fatalf("an unknown reading must not carry the partial count GitHub returns, got %+v", got)
	}
	if !strings.Contains(got.Repos[0].Reason, "not a repository admin") {
		t.Fatalf("reason = %q, want it to name the missing admin access", got.Repos[0].Reason)
	}
	if s.lists != 0 {
		t.Fatalf("listed advisories %d times without full access, want 0", s.lists)
	}
	body, _ := json.Marshal(got)
	if !strings.Contains(string(body), `"known":false`) {
		t.Fatalf("payload must say known:false, got %s", body)
	}
}

func TestSecurityAdvisoryCountsAppPermission(t *testing.T) {
	for _, tc := range []struct {
		name      string
		perms     map[string]string
		probeErr  error
		wantKnown bool
		wantWhy   string
	}{
		{name: "granted", perms: map[string]string{"repository_advisories": "read"}, wantKnown: true},
		{name: "not granted", perms: map[string]string{"issues": "write"}, wantWhy: "lacks the repository_advisories: read permission"},
		{name: "permissions unreadable", probeErr: fmt.Errorf("jwt refused"), wantWhy: "could not read its GitHub App's permissions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubInstallation(t, tc.perms, tc.probeErr)
			// admin false: in App mode the installation permission decides,
			// not the repository's permissions block.
			s := &advisoryServer{admin: map[string]bool{"o/r": false}, states: map[string][]string{"o/r": {"triage", "closed"}}}
			c := newAdvisoryClient(t, s.start(t), "r")
			c.appAuth = &AppAuth{}

			got := c.SecurityAdvisoryCounts(context.Background(), time.Now())
			if got.Known != tc.wantKnown {
				t.Fatalf("known = %v, want %v (%+v)", got.Known, tc.wantKnown, got)
			}
			if tc.wantKnown && (got.Open != 1 || got.Closed != 1) {
				t.Fatalf("counts = %+v, want open 1 closed 1", got)
			}
			if !tc.wantKnown && (got.Open != 0 || got.Closed != 0 || !strings.Contains(got.Repos[0].Reason, tc.wantWhy)) {
				t.Fatalf("unknown reading = %+v, want zero counts and reason %q", got, tc.wantWhy)
			}
		})
	}
}

func TestSecurityAdvisoryCountsOneUnreadableRepoMakesTheTotalUnknown(t *testing.T) {
	s := &advisoryServer{
		admin:    map[string]bool{"o/a": true, "o/b": true},
		states:   map[string][]string{"o/a": {"triage", "draft"}},
		listCode: map[string]int{"o/b": http.StatusForbidden},
	}
	c := newAdvisoryClient(t, s.start(t), "a", "b")

	got := c.SecurityAdvisoryCounts(context.Background(), time.Now())
	if got.Known || got.Open != 0 {
		t.Fatalf("total = %+v, want unknown with no undercount", got)
	}
	if len(got.Repos) != 2 || !got.Repos[0].Known || got.Repos[0].Open != 2 {
		t.Fatalf("o/a = %+v, want known with 2 open", got.Repos)
	}
	if got.Repos[1].Known || got.Repos[1].Reason != "listing advisories failed: GitHub answered HTTP 403" {
		t.Fatalf("o/b = %+v, want unknown naming HTTP 403", got.Repos[1])
	}
}

func TestSecurityAdvisoryCountsNilClientIsUnknown(t *testing.T) {
	var c *Client
	got := c.SecurityAdvisoryCounts(context.Background(), time.Now())
	if got.Known || got.Reason == "" || got.Repos == nil {
		t.Fatalf("nil client = %+v, want unknown with a reason and an empty repo list", got)
	}
}
