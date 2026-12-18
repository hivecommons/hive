package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

const statsFixture = `{"schema":"hive.contributor.stats/v1","contributor":"octocat","window":"all_time","tasks_completed":7,"prs_opened":6,"prs_merged":4,
"tier":{"name":"contributor","allows":["default delegated roles"],"next":{"name":"trusted","requires":["operator grant"],"progress":{"tasks_with_pr":6,"tasks_with_pr_needed":20}}},
"leaderboard":{"rank":2,"of":9,"opted_in":true},"added_by_a_newer_hive":{"x":1}}`

func seedStatsHive(t *testing.T, h *hivesHarness, hubURL string) {
	t.Helper()
	h.seed(t, &hivectl.ProfileSet{
		Version: hivectl.ProfilesVersion,
		Active:  "acme",
		Profiles: []hivectl.Profile{{
			Name: "acme", Hub: "ws" + strings.TrimPrefix(hubURL, "http") + "/contribute", RegistrationToken: "reg-token",
		}},
	})
}

func TestHivesStats(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		args       []string
		wantErr    string
		wantOut    []string
		wantNotOut []string
	}{
		{name: "table", status: 200, body: statsFixture, args: []string{"hives", "stats", "acme"},
			wantOut: []string{"octocat on acme (all time)", "Tasks completed: 7", "PRs opened: 6", "PRs merged: 4", "Tier: contributor",
				"Next tier: trusted", "requires: operator grant", "progress tasks_with_pr: 6", "Leaderboard: #2 of 9"}},
		{name: "json ignores unknown fields", status: 200, body: statsFixture, args: []string{"hives", "stats", "acme", "-o", "json"},
			wantOut: []string{`"schema": "hive.contributor.stats/v1"`, `"prs_merged": 4`}, wantNotOut: []string{"added_by_a_newer_hive"}},
		{name: "opted out", status: 200, args: []string{"hives", "stats", "acme"},
			body:    strings.Replace(statsFixture, `"leaderboard":{"rank":2,"of":9,"opted_in":true}`, `"leaderboard":null`, 1),
			wantOut: []string{"Leaderboard: not listed"}},
		{name: "hive without the endpoint", status: 404, body: `{"error":"not found"}`, args: []string{"hives", "stats", "acme"},
			wantErr: "this hive does not offer stats"},
		{name: "legacy catch-all 401", status: 401, body: `{"error":"Invalid or missing GitHub token. Use: Authorization: Bearer <gh-token>"}`,
			args: []string{"hives", "stats", "acme"}, wantErr: "this hive does not offer stats"},
		{name: "refused token", status: 401, body: `{"error":"token expired"}`, args: []string{"hives", "stats", "acme"},
			wantErr: "refused the registration token"},
		{name: "newer schema major", status: 200, body: `{"schema":"hive.contributor.stats/v2"}`, args: []string{"hives", "stats", "acme"},
			wantErr: "upgrade hivectl"},
		{name: "unknown hive", status: 200, body: statsFixture, args: []string{"hives", "stats", "nope"}, wantErr: `no hive named "nope"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			var gotAuth, gotPath atomic.Value
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				gotAuth.Store(r.Header.Get("Authorization"))
				gotPath.Store(r.URL.RequestURI())
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			h := newHivesHarness(t)
			seedStatsHive(t, h, srv.URL)

			err := h.run(t, "", tc.args...)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if gotAuth.Load() != "Bearer reg-token" || gotPath.Load() != "/api/v1/contributor/me/stats" {
				t.Fatalf("request = %v %v: the token goes as a bearer and nothing selects another contributor", gotAuth.Load(), gotPath.Load())
			}
			for _, want := range tc.wantOut {
				if !strings.Contains(h.out.String(), want) {
					t.Fatalf("output missing %q:\n%s", want, h.out.String())
				}
			}
			for _, bad := range tc.wantNotOut {
				if strings.Contains(h.out.String(), bad) {
					t.Fatalf("output has %q:\n%s", bad, h.out.String())
				}
			}
			if strings.Contains(strings.Join(tc.args, " "), "json") {
				var got hivectl.ContributorStats
				if err := json.Unmarshal(h.out.Bytes(), &got); err != nil || got.Tier.Next == nil || got.Leaderboard == nil {
					t.Fatalf("json did not round-trip: %v %+v", err, got)
				}
			}
		})
	}
}

func TestHivesStatsRedirectNeverForwardsToken(t *testing.T) {
	var other atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other.Add(1) }))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusFound)
	}))
	defer srv.Close()
	h := newHivesHarness(t)
	seedStatsHive(t, h, srv.URL)
	if err := h.run(t, "", "hives", "stats", "acme"); err == nil {
		t.Fatal("a redirect must not be treated as stats")
	}
	if other.Load() != 0 {
		t.Fatal("the redirect target received a request carrying the token")
	}
}
