package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestPrimaryDefaultBranchBuild(t *testing.T) {
	const sha = "abcdef1234567"
	run := `{"id":1,"name":"lint","status":"completed","conclusion":"success","head_sha":"abcdef1234567"}`
	for _, c := range []struct {
		name, statuses string
		moreStatuses   bool
		fail           string
		want           DefaultBranchBuild
		wantErr        bool
	}{
		{
			name: "red status over green check run",
			statuses: `{"context":"ci/b","state":"error"},{"context":"ci/a","state":"failure"},` +
				`{"context":"ci/c","state":"pending"},{"context":"ci/d","state":"success"},` +
				`{"context":"netlify/site","state":"failure"}`,
			want: DefaultBranchBuild{SHA: sha, Failing: []string{"ci/a", "ci/b"}, Pending: 1, Passed: 2},
		},
		{name: "statuses truncated", moreStatuses: true, want: DefaultBranchBuild{SHA: sha, Passed: 1, Truncated: true}},
		{name: "status error", fail: "/status", wantErr: true},
		{name: "check-run error", fail: "/check-runs", want: DefaultBranchBuild{SHA: sha}, wantErr: true},
		{name: "repo error", fail: "/repo1", wantErr: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var ts *httptest.Server
			ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case c.fail != "" && strings.HasSuffix(r.URL.Path, c.fail):
					http.NotFound(w, r)
				case strings.HasSuffix(r.URL.Path, "/repos/myorg/repo1"):
					fmt.Fprint(w, `{"default_branch":"v9"}`)
				case strings.HasSuffix(r.URL.Path, "/status"):
					if c.moreStatuses {
						w.Header().Set("Link", fmt.Sprintf(`<%s%s?page=2>; rel="next"`, ts.URL, r.URL.Path))
					}
					fmt.Fprintf(w, `{"sha":%q,"statuses":[%s]}`, sha, c.statuses)
				case strings.HasSuffix(r.URL.Path, "/commits/"+sha+"/check-runs"):
					fmt.Fprintf(w, `{"check_runs":[%s]}`, run)
				default:
					http.NotFound(w, r)
				}
			}))
			defer ts.Close()
			got, err := newTestClient(t, ts, "myorg", []string{"repo1"}).PrimaryDefaultBranchBuild(context.Background())
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, c.wantErr)
			}
			c.want.Repo = "myorg/repo1"
			if c.fail != "/repo1" {
				c.want.Branch = "v9"
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestPrimaryDefaultBranchBuildUnconfigured(t *testing.T) {
	var nilClient *Client
	if _, err := nilClient.PrimaryDefaultBranchBuild(context.Background()); !errors.Is(err, ErrNoGitHubClient) {
		t.Errorf("nil client: err = %v", err)
	}
	ts := httptest.NewServer(http.NotFoundHandler())
	defer ts.Close()
	if _, err := newTestClient(t, ts, "myorg", nil).PrimaryDefaultBranchBuild(context.Background()); err == nil {
		t.Error("no repositories: want an error")
	}
}
