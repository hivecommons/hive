package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// takenPR is one pull request the fake serves, as a timeline
// cross-reference source and as the live PR read.
type takenPR struct {
	number int
	state  string
	draft  bool
	merged bool
	author string
	body   string
}

// takenServer answers the two reads FiledForHelpTakenBy makes: the issue
// timeline (cross-referenced events) and each referencing pull request.
// timelineStatus non-zero fails the timeline read.
func takenServer(t *testing.T, events []map[string]any, prs []takenPR, timelineStatus int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/7/timeline":
			if timelineStatus != 0 {
				w.WriteHeader(timelineStatus)
				json.NewEncoder(w).Encode(map[string]string{"message": "timeline error"})
				return
			}
			json.NewEncoder(w).Encode(events)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/9", r.URL.Path == "/repos/o/r/pulls/10":
			n := 0
			if r.URL.Path == "/repos/o/r/pulls/10" {
				n = 1
			}
			if n >= len(prs) {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(map[string]string{"message": "not found"})
				return
			}
			p := prs[n]
			out := map[string]any{"number": p.number, "state": p.state, "draft": p.draft, "merged": p.merged,
				"user": map[string]string{"login": p.author}, "body": p.body}
			json.NewEncoder(w).Encode(out)
		default:
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"message": "not found"})
		}
	}))
}

// takenCrossRef is one cross-referenced timeline event whose source is the
// pull request numbered n in repo ("" meaning the issue's own o/r).
func takenCrossRef(n int, repo string) map[string]any {
	if repo == "" {
		repo = "o/r"
	}
	return map[string]any{"event": "cross-referenced", "source": map[string]any{
		"issue": map[string]any{"number": n, "pull_request": map[string]any{"url": "https://api.example"},
			"repository": map[string]string{"full_name": repo}}}}
}

// takenCrossRefNoRepo is takenCrossRef without the repository object, the
// shape GitHub can return for a same-repository reference. repoURL, when
// set, is the source's repository_url.
func takenCrossRefNoRepo(n int, repoURL string) map[string]any {
	issue := map[string]any{"number": n, "pull_request": map[string]any{"url": "https://api.example"}}
	if repoURL != "" {
		issue["repository_url"] = repoURL
	}
	return map[string]any{"event": "cross-referenced", "source": map[string]any{"issue": issue}}
}

func takenIssue(labels, assignees []string) *gh.Issue {
	issue := &gh.Issue{Number: gh.Ptr(7)}
	for _, l := range labels {
		issue.Labels = append(issue.Labels, &gh.Label{Name: gh.Ptr(l)})
	}
	for _, a := range assignees {
		issue.Assignees = append(issue.Assignees, &gh.User{Login: gh.Ptr(a)})
	}
	return issue
}

func takenClient(t *testing.T, srv *httptest.Server) *gh.Client {
	t.Helper()
	client := gh.NewClient(nil)
	base, err := url.Parse(srv.URL + "/")
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	client.BaseURL = base
	return client
}

// TestFiledForHelpTakenBy covers who counts as a taker of a filed-for-help
// issue (hivecommons/hive#26992): a claim label, an assignee, or another
// open pull request, drafts included. The filer's own lane — its label, its
// replicas' App-authored pull requests named by their attribution trailer,
// and the pull request being gated itself — never counts, and the gated
// pull request is skipped only in its own repository: a same-numbered pull
// request on a marked issue in another repository is a taker
// (hivecommons/hive#27005). A timeline read that fails is an error, never
// "nobody" (hivecommons/hive#27005).
func TestFiledForHelpTakenBy(t *testing.T) {
	cases := []struct {
		name      string
		labels    []string
		assignees []string
		events    []map[string]any
		prs       []takenPR
		skipRepo  string
		skipPR    int
		filer     string
		tlStatus  int
		want      string
		wantErr   bool
	}{
		{name: "untaken", filer: "guide", want: ""},
		{name: "a person's claim label", labels: []string{"hive/claimed-by-human"}, filer: "guide", want: "a person holds a claim on it"},
		{name: "a person's claim label with a filer lane named human", labels: []string{"hive/claimed-by-human"}, filer: "human", want: "a person holds a claim on it"},
		{name: "another agent's claim label", labels: []string{"hive/claimed-by-scanner"}, filer: "guide", want: "scanner holds a claim on it"},
		{name: "the filer's own claim label is not a taker", labels: []string{"hive/claimed-by-guide"}, filer: "guide", want: ""},
		{name: "the filer replica's claim label is not a taker", labels: []string{"hive/claimed-by-guide-2"}, filer: "guide", want: ""},
		{name: "an assignee", assignees: []string{"alice"}, filer: "guide", want: "it is assigned to @alice"},
		{name: "another open pull request", events: []map[string]any{takenCrossRef(9, "")},
			prs: []takenPR{{number: 9, state: "open", author: "bob"}}, filer: "guide", want: "open pull request #9 by @bob references it"},
		{name: "a reference naming no repository is same-repo and a taker", events: []map[string]any{takenCrossRefNoRepo(9, "")},
			prs: []takenPR{{number: 9, state: "open", author: "bob"}}, filer: "guide", want: "open pull request #9 by @bob references it"},
		{name: "a reference naming this repository only by URL is a taker", events: []map[string]any{takenCrossRefNoRepo(9, "https://api.github.com/repos/O/R")},
			prs: []takenPR{{number: 9, state: "open", author: "bob"}}, filer: "guide", want: "open pull request #9 by @bob references it"},
		{name: "a reference naming another repository only by URL is not a taker", events: []map[string]any{takenCrossRefNoRepo(9, "https://api.github.com/repos/other/repo")},
			prs: []takenPR{{number: 9, state: "open", author: "bob"}}, filer: "guide", want: ""},
		{name: "a closed pull request is not a taker", events: []map[string]any{takenCrossRef(9, "")},
			prs: []takenPR{{number: 9, state: "closed"}}, filer: "guide", want: ""},
		{name: "a merged pull request is not a taker", events: []map[string]any{takenCrossRef(9, "")},
			prs: []takenPR{{number: 9, state: "open", merged: true}}, filer: "guide", want: ""},
		{name: "another author's draft pull request is a taker", events: []map[string]any{takenCrossRef(9, "")},
			prs: []takenPR{{number: 9, state: "open", draft: true, author: "bob"}}, filer: "guide", want: "open pull request #9 by @bob references it"},
		{name: "the gated pull request itself is not a taker", events: []map[string]any{takenCrossRef(9, "")},
			prs: []takenPR{{number: 9, state: "open", author: "app-bot"}}, skipRepo: "o/r", skipPR: 9, filer: "guide", want: ""},
		{name: "a same-numbered pull request on a marked issue in another repository is a taker", events: []map[string]any{takenCrossRef(9, "")},
			prs: []takenPR{{number: 9, state: "open", author: "bob"}}, skipRepo: "other/hive", skipPR: 9, filer: "guide", want: "open pull request #9 by @bob references it"},
		{name: "the filer's own other pull request is not a taker", events: []map[string]any{takenCrossRef(9, "")},
			prs: []takenPR{{number: 9, state: "open", author: "app-bot", body: "-- hive: agent=guide backend=litellm"}}, filer: "guide", want: ""},
		{name: "the filer's own draft is not a taker", events: []map[string]any{takenCrossRef(9, "")},
			prs: []takenPR{{number: 9, state: "open", draft: true, author: "app-bot", body: "-- hive: agent=guide-2 backend=litellm"}}, filer: "guide", want: ""},
		{name: "another author's trailer naming the filer is a taker", events: []map[string]any{takenCrossRef(9, "")},
			prs: []takenPR{{number: 9, state: "open", author: "bob", body: "-- hive: agent=guide backend=litellm"}}, filer: "guide", want: "open pull request #9 by @bob references it"},
		{name: "another lane's pull request is a taker", events: []map[string]any{takenCrossRef(9, "")},
			prs: []takenPR{{number: 9, state: "open", author: "app-bot", body: "-- hive: agent=scanner backend=litellm"}}, filer: "guide", want: "open pull request #9 by @app-bot references it"},
		{name: "a pull request in another repository is not a taker", events: []map[string]any{takenCrossRef(9, "other/repo")},
			prs: []takenPR{{number: 9, state: "open", author: "bob"}}, filer: "guide", want: ""},
		{name: "an unreadable referencing pull request counts as taken", events: []map[string]any{takenCrossRef(10, "")},
			prs: []takenPR{{number: 9, state: "open", author: "bob"}}, filer: "guide", want: "open pull request #10 references it"},
		{name: "a timeline read that fails is an error", events: []map[string]any{takenCrossRef(9, "")},
			prs:   []takenPR{{number: 9, state: "open", author: "bob"}},
			filer: "guide", tlStatus: http.StatusInternalServerError, wantErr: true},
		{name: "a non-cross-referenced event is not a taker", events: []map[string]any{{"event": "commented"}},
			filer: "guide", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := takenServer(t, tc.events, tc.prs, tc.tlStatus)
			defer srv.Close()
			got, err := FiledForHelpTakenBy(context.Background(), takenClient(t, srv), "o", "r", takenIssue(tc.labels, tc.assignees), tc.filer, "app-bot", tc.skipRepo, tc.skipPR, nil)
			if (err != nil) != tc.wantErr {
				t.Fatalf("FiledForHelpTakenBy err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("FiledForHelpTakenBy = %q, want %q", got, tc.want)
			}
		})
	}
}
