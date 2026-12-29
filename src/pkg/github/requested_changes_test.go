package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
)

func TestRequestedChangesBindToDeliveredReview(t *testing.T) {
	pending := pendingVerdict("o/r", 5, review.PerspectiveCorrectness, "reviewer")
	pending.HeadSHA, pending.Delivered = requestChangesH2, time.Now()
	pending.RequestedChanges = review.RequestedChanges{{ID: "4:body:1", ReviewID: 4, Reviewer: "maintainer", ReviewedHead: requestChangesH1, Point: "Handle the timeout"}}
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{pending}})
	client := reviewTestClient(t, "https://example.invalid")
	report := review.PerspectiveReport{Repo: "o/r", Number: 5, HeadSHA: requestChangesH2, Perspective: pending.Perspective,
		Verdict: review.VerdictApprove, RequestedChanges: review.RequestedChanges{{ID: "4:body:1", Point: "Different request", Done: true, Evidence: "timeout.go:21 returns the error"}}}
	req := ReviewRequest{Repo: "o/r", Number: 5, Agent: "reviewer"}
	bound, _, _, ok := client.prepareOneVerdict(context.Background(), req, report, t.TempDir(), nil, nil, true)
	if !ok || !bound.RequestedChanges.Covers(pending.RequestedChanges) {
		t.Fatalf("bound review = %+v", bound.RequestedChanges)
	}
	report.HeadSHA = ""
	wrongHead, _, _, _ := client.prepareOneVerdict(context.Background(), req, report, t.TempDir(), nil, nil, true)
	if len(wrongHead.RequestedChanges) != 1 || wrongHead.RequestedChanges.AllDone() {
		t.Fatalf("a report with no head must leave every point outstanding: %+v", wrongHead.RequestedChanges)
	}
	reports := []review.PerspectiveReport{wrongHead}
	for _, p := range review.DefaultPerspectives {
		if p != wrongHead.Perspective {
			reports = append(reports, review.PerspectiveReport{Repo: "o/r", Number: 5, HeadSHA: requestChangesH2, Perspective: p, Verdict: review.VerdictApprove})
		}
	}
	if agg := review.AggregateReports(reports, review.AggregateOptions{}); len(agg.RequestedChanges) != 1 || agg.Verdict != review.VerdictChangesRequested {
		t.Fatalf("an approval that never named its head must not settle the request: %+v", agg)
	}
	report.HeadSHA = requestChangesH2[:12]
	short, _, _, _ := client.prepareOneVerdict(context.Background(), req, report, t.TempDir(), nil, nil, true)
	if !short.RequestedChanges.AllDone() {
		t.Fatalf("an abbreviated head names the same commit: %+v", short.RequestedChanges)
	}
}

func TestDismissCheckedChangeRequests(t *testing.T) {
	for _, tc := range []struct {
		name, mode, author                                                string
		enabled, trusted, missing, edited, moved, current, denied, paused bool
		want                                                              bool
	}{
		{name: "default off", mode: config.OneRuleModeEnforce, author: requestChangesBot},
		{name: "report only", mode: config.OneRuleModeReport, enabled: true, author: requestChangesBot},
		{name: "hive", mode: config.OneRuleModeEnforce, enabled: true, author: requestChangesBot, want: true},
		{name: "maintainer", mode: config.OneRuleModeEnforce, enabled: true, author: "sam", trusted: true, want: true},
		{name: "outside author", mode: config.OneRuleModeEnforce, enabled: true, author: "sam"},
		{name: "missing permission", mode: config.OneRuleModeEnforce, enabled: true, author: "sam", trusted: true, denied: true},
		{name: "missing point", mode: config.OneRuleModeEnforce, enabled: true, author: requestChangesBot, missing: true},
		{name: "edited review", mode: config.OneRuleModeEnforce, enabled: true, author: requestChangesBot, edited: true},
		{name: "new head", mode: config.OneRuleModeEnforce, enabled: true, author: requestChangesBot, moved: true},
		{name: "current request", mode: config.OneRuleModeEnforce, enabled: true, author: requestChangesBot, current: true},
		{name: "paused", mode: config.OneRuleModeEnforce, enabled: true, author: requestChangesBot, paused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const path = "/repos/o/r/pulls/5"
			body, head, reviewed := "- Handle timeouts\n- Add a test", requestChangesH2, requestChangesH1
			var dismissed []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case path + "/reviews":
					fmt.Fprintf(w, `[{"id":4,"state":"CHANGES_REQUESTED","commit_id":%q,"submitted_at":"2026-01-01T00:00:00Z","user":{"login":"amy","type":"User"},"author_association":"MEMBER","body":%q}]`, reviewed, body)
				case path + "/comments":
					fmt.Fprint(w, `[{"id":17,"pull_request_review_id":4,"user":{"login":"amy"},"body":"Preserve the error"},{"id":18,"pull_request_review_id":9,"user":{"login":"amy"},"body":"Another review"}]`)
				case path + "/commits":
					fmt.Fprintf(w, `[{"sha":%q,"author":{"login":%q},"commit":{"author":{"date":"2026-01-02T00:00:00Z"}}}]`, requestChangesH2, tc.author)
				case "/repos/o/r/collaborators/amy/permission":
					fmt.Fprint(w, `{"permission":"write"}`)
				case "/repos/o/r/collaborators/sam/permission":
					if tc.denied {
						http.NotFound(w, r)
						return
					}
					fmt.Fprint(w, `{"permission":"maintain"}`)
				case path:
					fmt.Fprintf(w, `{"number":5,"state":"open","title":"Timeout","mergeable":true,"user":{"login":%q},"base":{"repo":{"id":3}},"head":{"sha":%q,"repo":{"id":3}}}`, tc.author, head)
				case path + "/reviews/4/dismissals":
					var req struct {
						Message string `json:"message"`
					}
					if r.Method != http.MethodPut || json.NewDecoder(r.Body).Decode(&req) != nil {
						t.Error("invalid dismissal")
					}
					dismissed = append(dismissed, req.Message)
					fmt.Fprint(w, `{"id":4,"state":"DISMISSED"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			client := reviewTestClient(t, srv.URL)
			client.appBotLogin = requestChangesBot
			client.SetRepoPausedFunc(func(string) bool { return tc.paused })
			client.SetOneRule(OneRuleHooks{
				Mode:     func() string { return tc.mode },
				Settings: func() askpolicy.Settings { return askpolicy.Settings{DismissStaleChangeRequest: tc.enabled} },
			})
			pr := PullRequest{Repo: "o/r", Number: 5, HeadSHA: requestChangesH2, Author: tc.author, CIStatus: "success", Mergeable: MergeableYes, BodyDigest: review.PullRequestBodyDigest("Timeout", "")}
			points, err := client.RequestedChanges(context.Background(), pr)
			if err != nil || len(points) != 3 || points[2].Point != "Preserve the error" {
				t.Fatalf("points = %+v, err = %v", points, err)
			}
			for i := range points {
				points[i].Done, points[i].Evidence = true, "timeout.go:20 returns the original error"
			}
			if tc.missing {
				points = points[:2]
			}
			if tc.edited {
				body += "\n- Handle cancellation"
			}
			if tc.moved {
				head = "newer-head"
			}
			if tc.current {
				reviewed = requestChangesH2
			}
			agg := review.Aggregate{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, BodyDigest: pr.BodyDigest, Verdict: review.VerdictApprove, MergeEligible: true, RequestedChanges: points}
			if err := client.DismissCheckedChangeRequests(context.Background(), pr, agg, func(string) bool { return tc.trusted }); err != nil {
				t.Fatal(err)
			}
			if tc.want && (len(dismissed) != 1 || !strings.Contains(dismissed[0], "3 of 3 requested changes done") || !strings.Contains(dismissed[0], pr.HeadSHA)) {
				t.Fatalf("dismissed = %v", dismissed)
			}
			if !tc.want && len(dismissed) != 0 {
				t.Fatalf("unexpected dismissal: %v", dismissed)
			}
		})
	}
}

func TestRequestedChangesMarksAPartialRead(t *testing.T) {
	for _, tc := range []struct {
		name            string
		secondReview    string
		endlessComments bool
		partial         bool
	}{
		{name: "whole read"},
		{name: "another reviewer has not been answered", partial: true,
			secondReview: `,{"id":6,"state":"CHANGES_REQUESTED","commit_id":"` + requestChangesH2 + `","submitted_at":"2026-01-03T00:00:00Z","user":{"login":"sam","type":"User"},"author_association":"MEMBER","body":"Rename it"}`},
		{name: "more comments than the page cap", endlessComments: true, partial: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const path = "/repos/o/r/pulls/5"
			commentPages := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case path + "/reviews":
					fmt.Fprintf(w, `[{"id":4,"state":"CHANGES_REQUESTED","commit_id":%q,"submitted_at":"2026-01-01T00:00:00Z","user":{"login":"amy","type":"User"},"author_association":"MEMBER","body":"Handle timeouts"}%s]`, requestChangesH1, tc.secondReview)
				case path + "/comments":
					commentPages++
					if tc.endlessComments && commentPages <= 2*maxPRCommitPages {
						w.Header().Set("Link", fmt.Sprintf(`<http://%s%s/comments?page=%d>; rel="next"`, r.Host, path, commentPages+1))
					}
					fmt.Fprint(w, `[]`)
				case path + "/commits":
					fmt.Fprintf(w, `[{"sha":%q,"author":{"login":%q},"commit":{"author":{"date":"2026-01-02T00:00:00Z"}}}]`, requestChangesH2, requestChangesBot)
				case "/repos/o/r/collaborators/amy/permission", "/repos/o/r/collaborators/sam/permission":
					fmt.Fprint(w, `{"permission":"write"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			points, err := reviewTestClient(t, srv.URL).RequestedChanges(context.Background(), PullRequest{Repo: "o/r", Number: 5, HeadSHA: requestChangesH2, Author: requestChangesBot})
			if err != nil || len(points) != 1 {
				t.Fatalf("points = %+v, err = %v", points, err)
			}
			points[0].Done, points[0].Evidence = true, "timeout.go:20 returns the error"
			if points.Settled() == tc.partial {
				t.Fatalf("settled = %v for partial = %v", points.Settled(), tc.partial)
			}
			if tc.endlessComments && commentPages != maxPRCommitPages {
				t.Fatalf("read %d comment pages, want %d", commentPages, maxPRCommitPages)
			}
		})
	}
}
