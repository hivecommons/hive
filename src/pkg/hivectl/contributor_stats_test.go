package hivectl

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFetchContributorStats(t *testing.T) {
	const okBody = `{"schema":"hive.contributor.stats/v1","contributor":"octo","window":"all_time","tasks_completed":7,"prs_opened":5,"prs_merged":4,"future_field":1,` +
		`"tier":{"name":"contributor","allows":["claim"],"next":null},"leaderboard":null}`
	tests := []struct {
		name       string
		status     int
		body       string
		token      string
		wantErr    string
		wantNoHive bool
	}{
		{name: "ok ignores unknown fields", status: 200, body: okBody, token: "tok"},
		{name: "404 is unsupported", status: 404, body: "nope", token: "tok", wantNoHive: true},
		{name: "legacy catch-all 401 is unsupported", status: 401, body: "Invalid or missing GitHub token", token: "tok", wantNoHive: true},
		{name: "other 401 is a refused token", status: 401, body: "revoked", token: "tok", wantErr: "refused the registration token"},
		{name: "500 reports the status", status: 500, body: "boom", token: "tok", wantErr: "HTTP 500"},
		{name: "non-JSON body", status: 200, body: "<html>", token: "tok", wantErr: "non-JSON"},
		{name: "other schema version", status: 200, body: `{"schema":"hive.contributor.stats/v2"}`, token: "tok", wantErr: "upgrade hivectl"},
		{name: "missing token", token: " ", wantErr: "no registration token"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotAuth, gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			stats, err := FetchContributorStats(context.Background(), srv.URL, tc.token, 0)
			switch {
			case tc.wantNoHive:
				if !errors.Is(err, ErrStatsUnsupported) {
					t.Fatalf("err = %v, want ErrStatsUnsupported", err)
				}
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if stats.Contributor != "octo" || stats.PRsMerged != 4 || stats.Leaderboard != nil || stats.Tier.Name != "contributor" {
					t.Fatalf("stats = %+v", stats)
				}
				if gotAuth != "Bearer tok" || gotPath != contributorStatsPath {
					t.Fatalf("sent auth %q path %q", gotAuth, gotPath)
				}
			}
		})
	}
}

func TestFetchContributorStatsBadHubAndTimeout(t *testing.T) {
	if _, err := FetchContributorStats(context.Background(), "not a url", "tok", time.Second); err == nil {
		t.Fatal("want an error for an invalid hub URL")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	if _, err := FetchContributorStats(context.Background(), srv.URL, "tok", 50*time.Millisecond); err == nil || !strings.Contains(err.Error(), "for stats") {
		t.Fatalf("err = %v, want a transport error", err)
	}
}
