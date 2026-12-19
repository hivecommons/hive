package github

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

func commitBy(login string, id int64, userType, email, message string) *gh.RepositoryCommit {
	return &gh.RepositoryCommit{
		Author:  &gh.User{Login: gh.Ptr(login), ID: gh.Ptr(id), Type: gh.Ptr(userType)},
		Commit:  &gh.Commit{Message: gh.Ptr(message), Author: &gh.CommitAuthor{Name: gh.Ptr(login), Email: gh.Ptr(email)}},
		Parents: []*gh.Commit{{SHA: gh.Ptr("p")}},
	}
}

func TestWithCommitAuthors(t *testing.T) {
	const kay = "5+kay@users.noreply.github.com"
	signed := "Fix\n\nSigned-off-by: kay <" + kay + ">"
	byKay := commitBy("kay", 5, "User", kay, signed)
	const body = "Signed-off-by: kay <" + kay + ">"
	const trailer = "Co-authored-by: kay <" + kay + ">"
	merge := commitBy("kay", 5, "User", kay, "Merge v6")
	merge.Parents = append(merge.Parents, &gh.Commit{SHA: gh.Ptr("p2")})
	unlinked := commitBy("kay", 5, "User", "kay@example.com", signed)
	unlinked.Author = nil
	for _, tc := range []struct {
		name     string
		commits  []*gh.RepositoryCommit
		prAuthor string
		message  string
		want     string
	}{
		{"another person's commits are credited once", []*gh.RepositoryCommit{byKay, byKay}, "owner", body, body + "\n\n" + trailer},
		{"the PR author is not their own co-author", []*gh.RepositoryCommit{byKay}, "Kay", body, body},
		{"an existing trailer is not repeated", []*gh.RepositoryCommit{byKay}, "owner", body + "\n\n" + trailer, body + "\n\n" + trailer},
		{"an existing trailer under the commit address is not repeated", []*gh.RepositoryCommit{commitBy("kay", 5, "User", "kay@example.com", signed)}, "owner", "Co-authored-by: Kay <kay@example.com>", "Co-authored-by: Kay <kay@example.com>"},
		{"an existing trailer under a personal address is not repeated for the noreply commit", []*gh.RepositoryCommit{byKay}, "owner", "Co-authored-by: Kay <kay@example.com>", "Co-authored-by: Kay <kay@example.com>"},
		{"an existing trailer matched by display name is not repeated", []*gh.RepositoryCommit{byKay}, "owner", "Co-authored-by: Kay <ksmith@corp.example>", "Co-authored-by: Kay <ksmith@corp.example>"},
		{"the trailer joins an existing co-author block", []*gh.RepositoryCommit{byKay}, "owner", body + "\n\nCo-authored-by: dana <4+dana@users.noreply.github.com>", body + "\n\nCo-authored-by: dana <4+dana@users.noreply.github.com>\n" + trailer},
		{"bots, AI tools, merges and unlinked authors are skipped", []*gh.RepositoryCommit{
			commitBy("hivecommons-hive[bot]", 9, "Bot", "9+hivecommons-hive[bot]@users.noreply.github.com", signed),
			commitBy("claude", 81847, "User", "noreply@anthropic.com", signed), merge, unlinked,
		}, "owner", body, body},
		{"an empty message stays GitHub's to write", []*gh.RepositoryCommit{byKay}, "owner", "", ""},
		{"an unknown PR author credits nobody", []*gh.RepositoryCommit{byKay}, "", body, body},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := withCommitAuthors(tc.commits, tc.prAuthor, tc.message); got != tc.want {
				t.Fatalf("message =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// The incident: a person opened a PR carrying only another person's two signed
// commits, and the squash landed with no Co-authored-by for them. Both message
// paths (with and without issue-author credit) must credit the commit author,
// and each reads the commits once.
func TestSquashCreditsAdoptedCommitAuthor(t *testing.T) {
	const kay = "5+kay@users.noreply.github.com"
	var lists atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widget/issues/10":
			_ = json.NewEncoder(w).Encode(issueBy("dana", 4, "User"))
		case "/repos/acme/widget/pulls/7/commits":
			lists.Add(1)
			var out []map[string]any
			for _, subject := range []string{"Fix the widget", "Explain the widget"} {
				out = append(out, map[string]any{
					"sha": "c", "parents": []map[string]any{{"sha": "p"}},
					"author": map[string]any{"login": "kay", "id": 5, "type": "User"},
					"commit": map[string]any{"message": subject + "\n\nSigned-off-by: kay <" + kay + ">", "author": map[string]any{"name": "kay", "email": kay}},
				})
			}
			_ = json.NewEncoder(w).Encode(out)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	c := NewClientForTest(srv.URL, "acme", []string{"widget"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const branch = "* Fix the widget\n\nSigned-off-by: kay <" + kay + ">\n\n* Explain the widget\n\nSigned-off-by: kay <" + kay + ">\n\n"
	for _, tc := range []struct{ name, body, want string }{
		{"no issue to credit", "", branch + "Co-authored-by: kay <" + kay + ">"},
		{"with issue-author credit", "Fixes #10", branch + "Co-authored-by: dana <4+dana@users.noreply.github.com>\nCo-authored-by: kay <" + kay + ">"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lists.Store(0)
			m := NewMergeCreditor(c.client, nil, c.logger)
			credit := m.Prepare(context.Background(), "acme", "widget", creditPR(tc.body, "owner"), "squash")
			got, err := m.SquashSignoffFor(context.Background(), "acme", "widget", 7, "owner", "", "", "squash", credit.CommitMessage)
			if err != nil || got != tc.want {
				t.Fatalf("err=%v message =\n%s\nwant\n%s", err, got, tc.want)
			}
			if lists.Load() != 1 || strings.Count(got, "Signed-off-by:") != 2 {
				t.Fatalf("commit lists = %d, want 1; message =\n%s", lists.Load(), got)
			}
		})
	}
}

// An unsigned branch allowed by the repo's DCO policy must still credit its
// commit authors when the hive supplies a squash body. With an empty body,
// GitHub retains responsibility for the default message and credit.
func TestSquashCreditsUnsignedCommitAuthor(t *testing.T) {
	const kay = "5+kay@users.noreply.github.com"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widget/pulls/7/commits" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		_ = json.NewEncoder(w).Encode([]*gh.RepositoryCommit{commitBy("kay", 5, "User", kay, "Fix the widget")})
	}))
	defer srv.Close()
	c := NewClientForTest(srv.URL, "acme", []string{"widget"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m := NewMergeCreditor(c.client, nil, c.logger)
	m.dcoRequired = func(string) (bool, bool) { return false, true }
	for _, tc := range []struct{ name, message, want string }{
		{"custom message", "Fix the widget", "Fix the widget\n\nCo-authored-by: kay <" + kay + ">"},
		{"GitHub's default message", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := m.SquashSignoffFor(context.Background(), "acme", "widget", 7, "owner", "", "", "squash", tc.message)
			if err != nil || got != tc.want {
				t.Fatalf("err=%v message =\n%s\nwant\n%s", err, got, tc.want)
			}
		})
	}
}
