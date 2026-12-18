package github

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// gqlThread is a mock server's notion of one review thread. The mock renders
// it into both the per-PR reviewThreads query and the node(id:) re-fetch.
type gqlThread struct {
	ID         string
	Resolved   bool
	Outdated   bool
	Path       string
	Line       int
	Comments   []gqlComment
	PRNumber   int
	RepoOwner  string
	RepoName   string
	HeadRef    string
	DatabaseID int64
	// PRAuthor is the login GitHub shows as the PR's author. Rendered in the
	// node re-fetch so a fixture can state that a PR is human-authored (a
	// relay PR, #7638); the guard must not read it — the thread's FIRST
	// comment author is what decides. The per-PR reviewThreads query
	// renders it too, with PRAuthorType, as the pull request's author: the
	// hive's own threads read it there (review_own_threads.go).
	PRAuthor string
	// PRAuthorType, when set, is the PR author's __typename (User, Bot).
	PRAuthorType string
	// HeadSHA, when set, is rendered as the PR's headRefOid.
	HeadSHA string
	// TotalComments, when set, is rendered as the comments connection's
	// totalCount: a thread with more comments than the query's page read.
	TotalComments int
}

type gqlComment struct {
	Author string
	Body   string
	// AuthorType, when set, is rendered as the author's __typename (Bot,
	// User), the way GraphQL reports an App's bot without "[bot]".
	AuthorType string
	// CreatedAt, when set, is rendered as the comment's createdAt.
	CreatedAt time.Time
	// PublishedAt, when set, is rendered as the comment's publishedAt.
	PublishedAt time.Time
	// Commit, when set, is rendered as the comment's originalCommit oid.
	Commit string
}

// gqlMock serves POST /graphql for the review-thread code paths and records
// every mutation it receives. Queries are recognised by a substring of the
// operation text — good enough for a fixture, and it keeps the mock honest
// about which operation the code actually sent.
type gqlMock struct {
	mu       sync.Mutex
	threads  map[string]*gqlThread // by thread id
	prs      map[string][]string   // "owner/name#number" → thread ids in order
	queries  int
	resolved []string
	replies  map[string][]string // thread id → bodies
	// failWith, when non-empty, is returned as a GraphQL error for every call.
	failWith string
	// failStatus, when non-zero, is the HTTP status every call is answered
	// with (a revoked token's 401, a throttled 403, ...).
	failStatus int
}

func newGQLMock() *gqlMock {
	return &gqlMock{threads: map[string]*gqlThread{}, prs: map[string][]string{}, replies: map[string][]string{}}
}

func (m *gqlMock) add(t *gqlThread) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.threads[t.ID] = t
	key := t.RepoOwner + "/" + t.RepoName + "#" + strconv.Itoa(t.PRNumber)
	m.prs[key] = append(m.prs[key], t.ID)
}

func (m *gqlMock) renderThread(t *gqlThread) map[string]any {
	comments := make([]map[string]any, 0, len(t.Comments))
	for i, c := range t.Comments {
		author := map[string]any{"login": c.Author}
		if c.AuthorType != "" {
			author["__typename"] = c.AuthorType
		}
		cmt := map[string]any{
			"author":     author,
			"body":       c.Body,
			"databaseId": t.DatabaseID + int64(i),
		}
		if !c.CreatedAt.IsZero() {
			cmt["createdAt"] = c.CreatedAt.UTC().Format(time.RFC3339)
		}
		if !c.PublishedAt.IsZero() {
			cmt["publishedAt"] = c.PublishedAt.UTC().Format(time.RFC3339)
		}
		if c.Commit != "" {
			cmt["originalCommit"] = map[string]any{"oid": c.Commit}
		}
		comments = append(comments, cmt)
	}
	var line any
	if t.Line > 0 {
		line = t.Line
	}
	commentsConn := map[string]any{"nodes": comments}
	if t.TotalComments > 0 {
		commentsConn["totalCount"] = t.TotalComments
	}
	return map[string]any{
		"id": t.ID, "isResolved": t.Resolved, "isOutdated": t.Outdated,
		"path": t.Path, "line": line,
		"comments": commentsConn,
		"pullRequest": map[string]any{
			"number":     t.PRNumber,
			"author":     map[string]any{"login": t.PRAuthor},
			"repository": map[string]any{"nameWithOwner": t.RepoOwner + "/" + t.RepoName},
		},
	}
}

func (m *gqlMock) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/graphql") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &req); err != nil {
			t.Errorf("mock: bad graphql body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.queries++
		w.Header().Set("Content-Type", "application/json")
		if m.failStatus != 0 {
			w.WriteHeader(m.failStatus)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": http.StatusText(m.failStatus)})
			return
		}
		if m.failWith != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "errors": []map[string]any{{"message": m.failWith}}})
			return
		}
		var data any
		switch {
		case strings.Contains(req.Query, "resolveReviewThread("):
			id, _ := req.Variables["id"].(string)
			th := m.threads[id]
			if th == nil {
				_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{"type": "NOT_FOUND", "message": "Could not resolve to a node with the global id of '" + id + "'"}}})
				return
			}
			th.Resolved = true
			m.resolved = append(m.resolved, id)
			data = map[string]any{"resolveReviewThread": map[string]any{"thread": map[string]any{"id": id, "isResolved": true}}}
		case strings.Contains(req.Query, "addPullRequestReviewThreadReply("):
			id, _ := req.Variables["id"].(string)
			body, _ := req.Variables["body"].(string)
			th := m.threads[id]
			if th == nil {
				_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{"type": "NOT_FOUND", "message": "Could not resolve to a node"}}})
				return
			}
			th.Comments = append(th.Comments, gqlComment{Author: "hive[bot]", Body: body})
			m.replies[id] = append(m.replies[id], body)
			data = map[string]any{"addPullRequestReviewThreadReply": map[string]any{"comment": map[string]any{"id": "PRRC_new"}}}
		case strings.Contains(req.Query, "node(id:"):
			id, _ := req.Variables["id"].(string)
			th := m.threads[id]
			if th == nil {
				data = map[string]any{"node": nil}
				break
			}
			data = map[string]any{"node": m.renderThread(th)}
		case strings.Contains(req.Query, "reviewThreads("):
			owner, _ := req.Variables["owner"].(string)
			repo, _ := req.Variables["repo"].(string)
			num, _ := req.Variables["number"].(float64)
			key := owner + "/" + repo + "#" + strconv.Itoa(int(num))
			ids, ok := m.prs[key]
			if !ok {
				data = map[string]any{"repository": map[string]any{"pullRequest": nil}}
				break
			}
			nodes := make([]map[string]any, 0, len(ids))
			head, headSHA := "", ""
			prAuthor := map[string]any{}
			for _, id := range ids {
				th := m.threads[id]
				nodes = append(nodes, m.renderThread(th))
				head = th.HeadRef
				if th.HeadSHA != "" {
					headSHA = th.HeadSHA
				}
				if th.PRAuthor != "" {
					prAuthor["login"] = th.PRAuthor
				}
				if th.PRAuthorType != "" {
					prAuthor["__typename"] = th.PRAuthorType
				}
			}
			data = map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
				"headRefName": head,
				"headRefOid":  headSHA,
				"author":      prAuthor,
				"reviewThreads": map[string]any{
					"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
					"nodes":    nodes,
				},
			}}}
		default:
			t.Errorf("mock: unrecognised graphql operation: %s", req.Query)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
}

func (m *gqlMock) queryCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.queries
}

var testBots = config.ReviewBotsConfig{Logins: []string{"chatgpt-codex-connector[bot]", "Copilot"}}

func isHiveTest(login string) bool { return strings.EqualFold(login, "hive[bot]") }

func rawThread(id string, resolved, outdated bool, comments ...gqlComment) rawReviewThread {
	t := rawReviewThread{ID: id, IsResolved: resolved, IsOutdated: outdated, Path: "src/x.go"}
	line := 42
	t.Line = &line
	for i, c := range comments {
		var rc rawReviewComment
		rc.Author.Login = c.Author
		rc.Body = c.Body
		rc.DatabaseID = int64(1000 + i)
		t.Comments.Nodes = append(t.Comments.Nodes, rc)
	}
	return t
}

// The #7360 thread filter: resolved, outdated, human-first-comment, and
// attempt-limit-reached threads are all excluded; an open bot thread with
// fewer hive replies than the cap passes with its location and body.
func TestFilterReviewThreads(t *testing.T) {
	bot := gqlComment{Author: "chatgpt-codex-connector", Body: "x may be nil"}
	hive := gqlComment{Author: "hive[bot]", Body: "fixed"}
	human := gqlComment{Author: "alice", Body: "please rename"}
	threads := []rawReviewThread{
		rawThread("PRRT_open", false, false, bot),
		rawThread("PRRT_resolved", true, false, bot),
		rawThread("PRRT_outdated", false, true, bot),
		rawThread("PRRT_human", false, false, human, bot),       // human opened it; a bot replying does not make it a bot thread
		rawThread("PRRT_attempted", false, false, bot, hive),    // 1 hive reply == default cap
		rawThread("PRRT_human_reply", false, false, bot, human), // a HUMAN reply is not an attempt
		rawThread("PRRT_copilot", false, false, gqlComment{Author: "COPILOT", Body: strings.Repeat("long ", 400)}),
		rawThread("PRRT_empty", false, false),
	}
	got := filterReviewThreads(threads, testBots, isHiveTest)
	ids := map[string]ReviewThread{}
	for _, th := range got {
		ids[th.ThreadID] = th
	}
	for _, want := range []string{"PRRT_open", "PRRT_human_reply", "PRRT_copilot"} {
		if _, ok := ids[want]; !ok {
			t.Errorf("%s should pass the filter; got %v", want, threadIDs(ids))
		}
	}
	for _, reject := range []string{"PRRT_resolved", "PRRT_outdated", "PRRT_human", "PRRT_attempted", "PRRT_empty"} {
		if _, ok := ids[reject]; ok {
			t.Errorf("%s must be excluded", reject)
		}
	}
	if open := ids["PRRT_open"]; open.Path != "src/x.go" || open.Line != 42 || open.Author != "chatgpt-codex-connector" || open.Body != "x may be nil" || open.CommentID != 1000 || open.HiveReplies != 0 {
		t.Errorf("unexpected projection: %+v", open)
	}
	if long := ids["PRRT_copilot"]; len([]rune(long.Body)) > reviewThreadBodyRunes+1 || !strings.HasSuffix(long.Body, "…") {
		t.Errorf("body must be truncated to %d runes, got %d", reviewThreadBodyRunes, len([]rune(long.Body)))
	}

	// A higher cap admits an already-attempted thread once more, and a nil
	// isHive counts nothing as an attempt.
	two := testBots
	two.MaxAttemptsPerThread = 2
	if got := filterReviewThreads(threads[4:5], two, isHiveTest); len(got) != 1 || got[0].HiveReplies != 1 {
		t.Errorf("cap=2 should admit a once-attempted thread: %+v", got)
	}
	if got := filterReviewThreads(threads[4:5], testBots, nil); len(got) != 1 {
		t.Errorf("nil isHive must not count attempts: %+v", got)
	}

	// Feature off: nothing passes, whatever the threads look like.
	if got := filterReviewThreads(threads, config.ReviewBotsConfig{}, isHiveTest); got != nil {
		t.Errorf("disabled config must filter everything, got %v", got)
	}
}

func threadIDs(m map[string]ReviewThread) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestGraphQLEndpointReviewThreads(t *testing.T) {
	cases := map[string]string{
		"https://api.github.com/":         "https://api.github.com/graphql",
		"https://ghe.example.com/api/v3/": "https://ghe.example.com/api/graphql",
		"http://127.0.0.1:1234/":          "http://127.0.0.1:1234/graphql",
	}
	for in, want := range cases {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := graphQLEndpoint(u); got != want {
			t.Errorf("graphQLEndpoint(%s) = %s, want %s", in, got, want)
		}
	}
	if got := graphQLEndpoint(nil); got != "https://api.github.com/graphql" {
		t.Errorf("nil base = %s", got)
	}
}

func reviewThreadTestClient(t *testing.T, srvURL string, bots config.ReviewBotsConfig) *Client {
	t.Helper()
	c := testClient(t, srvURL)
	c.SetAppBotLogin("hive[bot]")
	c.SetReviewBots(bots)
	return c
}

// CollectReviewThreads lists only hive-authored, non-held PRs; a PR with no
// bot thread at all is not listed; a PR whose bot threads are all resolved is
// listed with zero threads; a human's thread never appears anywhere.
func TestCollectReviewThreads(t *testing.T) {
	mock := newGQLMock()
	bot := gqlComment{Author: "chatgpt-codex-connector", Body: "nil deref"}
	mock.add(&gqlThread{ID: "PRRT_1", Path: "a.go", Line: 3, Comments: []gqlComment{bot}, PRNumber: 1, RepoOwner: "o", RepoName: "r", HeadRef: "hive/fix-1", DatabaseID: 10})
	mock.add(&gqlThread{ID: "PRRT_1h", Path: "a.go", Line: 9, Comments: []gqlComment{{Author: "alice", Body: "rename"}}, PRNumber: 1, RepoOwner: "o", RepoName: "r", HeadRef: "hive/fix-1", DatabaseID: 20})
	mock.add(&gqlThread{ID: "PRRT_2", Resolved: true, Comments: []gqlComment{bot, {Author: "hive[bot]", Body: "done"}}, PRNumber: 2, RepoOwner: "o", RepoName: "r", HeadRef: "hive/fix-2", DatabaseID: 30})
	mock.add(&gqlThread{ID: "PRRT_3", Comments: []gqlComment{{Author: "bob", Body: "human only"}}, PRNumber: 3, RepoOwner: "o", RepoName: "r", HeadRef: "hive/fix-3", DatabaseID: 40})
	mock.add(&gqlThread{ID: "PRRT_4", Comments: []gqlComment{bot}, PRNumber: 4, RepoOwner: "o", RepoName: "r", HeadRef: "human/branch", DatabaseID: 50})
	mock.add(&gqlThread{ID: "PRRT_5", Comments: []gqlComment{bot}, PRNumber: 5, RepoOwner: "o", RepoName: "r", HeadRef: "hive/held", DatabaseID: 60})
	mock.add(&gqlThread{ID: "PRRT_7", Comments: []gqlComment{bot}, PRNumber: 7, RepoOwner: "o", RepoName: "r", HeadRef: "hive/blocked", DatabaseID: 70})
	// PR 8 is the hivecommons/hive#7638 case: a hive agent opened it on the
	// operator's own credentials, so GitHub shows a human author, but the body
	// carries the `-- hive:` trailer. Its bot thread must be listed; the human
	// thread beside it must not. PR 4 (same author, no trailer) stays dropped.
	mock.add(&gqlThread{ID: "PRRT_8", Path: "docs/perm.md", Line: 12, Comments: []gqlComment{{Author: "chatgpt-codex-connector", Body: "Update the permission note"}}, PRNumber: 8, RepoOwner: "o", RepoName: "r", HeadRef: "relay/fix-8", DatabaseID: 80})
	mock.add(&gqlThread{ID: "PRRT_8h", Path: "docs/perm.md", Line: 30, Comments: []gqlComment{{Author: "dave", Body: "typo"}}, PRNumber: 8, RepoOwner: "o", RepoName: "r", HeadRef: "relay/fix-8", DatabaseID: 90})
	srv := httptest.NewServer(mock.handler(t))
	defer srv.Close()
	c := reviewThreadTestClient(t, srv.URL, testBots)

	prs := []PullRequest{
		{Repo: "r", Number: 1, Title: "fix one", Author: "hive[bot]"},
		{Repo: "r", Number: 2, Title: "fix two", Author: "hive[bot]"},
		{Repo: "r", Number: 3, Title: "fix three", Author: "hive[bot]"},
		{Repo: "r", Number: 4, Title: "human PR", Author: "carol"},
		{Repo: "r", Number: 5, Title: "held", Author: "hive[bot]", Labels: []string{"hold"}},
		{Repo: "r", Number: 6, Title: "draft", Author: "hive[bot]", Draft: true},
		{Repo: "r", Number: 7, Title: "blocked", Author: "hive[bot]", Labels: []string{"Blocked"}},
		{Repo: "r", Number: 8, Title: "relay PR", Author: "carol", HiveAttributed: true},
	}
	now := time.Date(2026, 9, 17, 12, 0, 0, 0, time.UTC)
	report := c.CollectReviewThreads(context.Background(), prs, now)
	if !report.Enabled || report.GeneratedAt != "2026-09-17T12:00:00Z" {
		t.Errorf("header wrong: %+v", report)
	}
	if report.TotalThreads != 2 || len(report.PRs) != 3 {
		t.Fatalf("expected 3 listed PRs / 2 threads, got %d PRs / %d threads: %+v", len(report.PRs), report.TotalThreads, report.PRs)
	}
	one, two, eight := report.PRs[0], report.PRs[1], report.PRs[2]
	if one.Repo != "o/r" || one.Number != 1 || one.HeadRef != "hive/fix-1" || len(one.Threads) != 1 || one.Threads[0].ThreadID != "PRRT_1" || one.Title != "fix one" {
		t.Errorf("PR 1 wrong: %+v", one)
	}
	if two.Number != 2 || len(two.Threads) != 0 || two.HeadRef != "hive/fix-2" {
		t.Errorf("PR 2 (all resolved) must be listed with zero threads: %+v", two)
	}
	if eight.Number != 8 || eight.HeadRef != "relay/fix-8" || len(eight.Threads) != 1 || eight.Threads[0].ThreadID != "PRRT_8" || eight.Agent != "" {
		t.Errorf("PR 8 (human author, hive trailer) must be listed with its bot thread and no agent: %+v", eight)
	}
	raw, _ := json.Marshal(report)
	for _, human := range []string{"PRRT_1h", "PRRT_3", "alice", "bob", "PRRT_4", "PRRT_5", "PRRT_7", "PRRT_8h", "dave"} {
		if strings.Contains(string(raw), human) {
			t.Errorf("report leaks %q (human thread / non-hive PR / held or blocked PR):\n%s", human, raw)
		}
	}
	// Only the hive-mediated, non-held, non-draft PRs (1, 2, 3, 8) cost a
	// query; the trailer-less human PR (4) never reaches GraphQL.
	if got := mock.queryCount(); got != 4 {
		t.Errorf("expected 4 GraphQL queries, got %d", got)
	}
}

// isHiveMediatedPR: a hive login as author OR the attribution trailer in the
// body qualifies; a human author with no trailer does not, and neither does an
// empty author (hivecommons/hive#7638).
func TestIsHiveMediatedPR(t *testing.T) {
	c := reviewThreadTestClient(t, "http://127.0.0.1:0/", testBots)
	cases := []struct {
		name string
		pr   PullRequest
		want bool
	}{
		{"App bot author", PullRequest{Author: "hive[bot]"}, true},
		{"App bot author, different case", PullRequest{Author: "HIVE[BOT]"}, true},
		{"human author, trailer in body", PullRequest{Author: "carol", HiveAttributed: true}, true},
		{"human author, no trailer", PullRequest{Author: "carol"}, false},
		{"no author, no trailer", PullRequest{}, false},
		{"no author, trailer", PullRequest{HiveAttributed: true}, true},
		{"contributor PR adopted in place (074)", PullRequest{Author: "carol", Labels: []string{"stage/074-adopted-by-hive"}}, true},
		{"contributor PR returned to contributor (072)", PullRequest{Author: "carol", Labels: []string{"stage/072-returned-to-contributor"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.isHiveMediatedPR(tc.pr); got != tc.want {
				t.Errorf("isHiveMediatedPR(%+v) = %v, want %v", tc.pr, got, tc.want)
			}
		})
	}
}

// Feature off: the report is empty and marked disabled, with no API traffic.
func TestCollectReviewThreads_Disabled(t *testing.T) {
	mock := newGQLMock()
	mock.add(&gqlThread{ID: "PRRT_1", Comments: []gqlComment{{Author: "Copilot", Body: "x"}}, PRNumber: 1, RepoOwner: "o", RepoName: "r"})
	srv := httptest.NewServer(mock.handler(t))
	defer srv.Close()
	c := reviewThreadTestClient(t, srv.URL, config.ReviewBotsConfig{})
	report := c.CollectReviewThreads(context.Background(), []PullRequest{{Repo: "r", Number: 1, Author: "hive[bot]"}}, time.Now())
	if report.Enabled || len(report.PRs) != 0 || report.TotalThreads != 0 || report.PRs == nil {
		t.Errorf("disabled report wrong: %+v", report)
	}
	if mock.queryCount() != 0 {
		t.Errorf("disabled feature must make no GraphQL calls, got %d", mock.queryCount())
	}
}

// review.fix_human_prs on (hivecommons/hive#9361): a PR the hive did not
// open (human author, no trailer) is now followed up on too, and marked
// HumanOpened so the kick builder knows to withhold resolve_thread for it
// regardless of the global resolve_after_fix setting.
func TestCollectReviewThreads_FixHumanPRs(t *testing.T) {
	mock := newGQLMock()
	bot := gqlComment{Author: "chatgpt-codex-connector", Body: "nil deref"}
	mock.add(&gqlThread{ID: "PRRT_1", Path: "a.go", Line: 3, Comments: []gqlComment{bot}, PRNumber: 1, RepoOwner: "o", RepoName: "r", HeadRef: "hive/fix-1", DatabaseID: 10})
	mock.add(&gqlThread{ID: "PRRT_4", Path: "b.go", Line: 7, Comments: []gqlComment{bot}, PRNumber: 4, RepoOwner: "o", RepoName: "r", HeadRef: "human/branch", DatabaseID: 50})
	srv := httptest.NewServer(mock.handler(t))
	defer srv.Close()
	c := reviewThreadTestClient(t, srv.URL, testBots)
	c.SetFixHumanPRs(true)

	prs := []PullRequest{
		{Repo: "r", Number: 1, Title: "fix one", Author: "hive[bot]"},
		{Repo: "r", Number: 4, Title: "human PR", Author: "carol"},
	}
	report := c.CollectReviewThreads(context.Background(), prs, time.Now())
	if len(report.PRs) != 2 {
		t.Fatalf("expected both PRs listed with fix_human_prs on, got %d: %+v", len(report.PRs), report.PRs)
	}
	one, four := report.PRs[0], report.PRs[1]
	if one.HumanOpened {
		t.Errorf("hive-mediated PR 1 must not be marked HumanOpened: %+v", one)
	}
	if !four.HumanOpened || len(four.Threads) != 1 || four.Threads[0].ThreadID != "PRRT_4" {
		t.Errorf("human-authored PR 4 must be listed and marked HumanOpened with its bot thread: %+v", four)
	}

	// Off (the default): PR 4 disappears again, exactly like before #9361.
	c.SetFixHumanPRs(false)
	report = c.CollectReviewThreads(context.Background(), prs, time.Now())
	if len(report.PRs) != 1 || report.PRs[0].Number != 1 {
		t.Errorf("fix_human_prs off must drop the non-mediated PR: %+v", report.PRs)
	}
}

// A failed thread fetch skips that PR (no attempt this pass) without
// poisoning the rest of the report.
func TestCollectReviewThreads_FetchFailureSkipsPR(t *testing.T) {
	mock := newGQLMock()
	mock.failWith = "Something went wrong"
	srv := httptest.NewServer(mock.handler(t))
	defer srv.Close()
	c := reviewThreadTestClient(t, srv.URL, testBots)
	report := c.CollectReviewThreads(context.Background(), []PullRequest{{Repo: "r", Number: 1, Author: "hive[bot]"}}, time.Now())
	if !report.Enabled || len(report.PRs) != 0 {
		t.Errorf("failed PR must be omitted, report still enabled: %+v", report)
	}
}

// reviewThreadLogClient is reviewThreadTestClient with a captured Debug log,
// for the tests that assert what the monitor does (and does not) warn about.
func reviewThreadLogClient(t *testing.T, srvURL string, bots config.ReviewBotsConfig, buf *bytes.Buffer) *Client {
	t.Helper()
	c := NewClientForTest(srvURL, "o", []string{"r"}, slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	c.SetAppBotLogin("hive[bot]")
	c.SetReviewBots(bots)
	return c
}

// #21087: a PR that left the open list between enumeration and this pass
// (closed/deleted, so GraphQL answers a null pullRequest) is not a fetch
// failure. It is skipped quietly and the rest of the pass continues.
func TestCollectReviewThreads_PRNoLongerVisibleIsBenign(t *testing.T) {
	mock := newGQLMock()
	mock.add(&gqlThread{ID: "PRRT_1", Path: "a.go", Line: 3, Comments: []gqlComment{{Author: "chatgpt-codex-connector", Body: "nil deref"}}, PRNumber: 1, RepoOwner: "o", RepoName: "r", HeadRef: "hive/fix-1", DatabaseID: 10})
	// PR 2 is absent from the mock: pullRequest comes back null.
	srv := httptest.NewServer(mock.handler(t))
	defer srv.Close()
	var log bytes.Buffer
	c := reviewThreadLogClient(t, srv.URL, testBots, &log)

	prs := []PullRequest{
		{Repo: "r", Number: 1, Author: "hive[bot]"},
		{Repo: "r", Number: 2, Author: "hive[bot]"},
		{Repo: "r", Number: 3, Author: "hive[bot]"},
	}
	// PR 3 is also gone; both must be skipped without aborting PR 1.
	report := c.CollectReviewThreads(context.Background(), prs, time.Now())
	if len(report.PRs) != 1 || report.PRs[0].Number != 1 || report.TotalThreads != 1 {
		t.Fatalf("gone PRs must be skipped, PR 1 still listed: %+v", report.PRs)
	}
	if got := mock.queryCount(); got != 3 {
		t.Errorf("a gone PR must not abort the pass: %d queries, want 3", got)
	}
	if strings.Contains(log.String(), "thread fetch failed") {
		t.Errorf("a gone PR is expected, not a fetch failure: %s", log.String())
	}
	if !strings.Contains(log.String(), "no longer visible") {
		t.Errorf("the skip should still be visible at debug: %s", log.String())
	}
}

// #21087: a GraphQL NOT_FOUND (the repository dropped out of the
// installation's visibility) is the same benign "nothing to reconcile" case.
func TestCollectReviewThreads_GraphQLNotFoundIsBenign(t *testing.T) {
	mock := newGQLMock()
	mock.failWith = "Could not resolve to a PullRequest with the number of 9."
	srv := httptest.NewServer(mock.handler(t))
	defer srv.Close()
	var log bytes.Buffer
	c := reviewThreadLogClient(t, srv.URL, testBots, &log)

	report := c.CollectReviewThreads(context.Background(), []PullRequest{
		{Repo: "r", Number: 9, Author: "hive[bot]"},
		{Repo: "r", Number: 10, Author: "hive[bot]"},
	}, time.Now())
	if len(report.PRs) != 0 || !report.Enabled {
		t.Fatalf("not-found PRs must be omitted, report still enabled: %+v", report)
	}
	if got := mock.queryCount(); got != 2 {
		t.Errorf("not-found must not abort the pass: %d queries, want 2", got)
	}
	if strings.Contains(log.String(), "thread fetch failed") {
		t.Errorf("not-found is expected, not a fetch failure: %s", log.String())
	}
}

// #21087: a 401 rejects every PR identically, so the pass stops after the
// first failure instead of stamping one WARN per open PR. The single WARN
// still carries the error for the shared github_credentials_rejected filter.
func TestCollectReviewThreads_CredentialsFailureStopsPass(t *testing.T) {
	mock := newGQLMock()
	mock.failStatus = http.StatusUnauthorized
	srv := httptest.NewServer(mock.handler(t))
	defer srv.Close()
	var log bytes.Buffer
	c := reviewThreadLogClient(t, srv.URL, testBots, &log)

	prs := []PullRequest{
		{Repo: "r", Number: 1, Author: "hive[bot]"},
		{Repo: "r", Number: 2, Author: "hive[bot]"},
		{Repo: "r", Number: 3, Author: "hive[bot]"},
	}
	report := c.CollectReviewThreads(context.Background(), prs, time.Now())
	if len(report.PRs) != 0 || !report.Enabled {
		t.Fatalf("failed PRs must be omitted, report still enabled: %+v", report)
	}
	if got := mock.queryCount(); got != 1 {
		t.Errorf("a 401 must stop the pass after the first PR: %d queries, want 1", got)
	}
	if n := strings.Count(log.String(), "thread fetch failed"); n != 1 {
		t.Errorf("one credential failure must log once, got %d WARNs: %s", n, log.String())
	}
	if !strings.Contains(log.String(), "401") {
		t.Errorf("the WARN must keep the error for the credentials class: %s", log.String())
	}
}

// The report round-trips through the artifact path, and an empty report is
// still written as a well-formed file.
func TestWriteReadReviewThreadsReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics", "review-threads.json")
	in := ReviewThreadsReport{GeneratedAt: "2026-09-17T00:00:00Z", Enabled: true, TotalThreads: 1, PRs: []ReviewThreadPR{{
		Repo: "o/r", Number: 7, HeadRef: "hive/x", Agent: "quality",
		Threads: []ReviewThread{{ThreadID: "PRRT_a", Path: "p.go", Line: 1, Author: "Copilot", Body: "b"}},
	}}}
	if err := WriteReviewThreadsReport(path, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadReviewThreadsReport(path)
	if err != nil {
		t.Fatal(err)
	}
	if out.TotalThreads != 1 || len(out.PRs) != 1 || out.PRs[0].Agent != "quality" || out.PRs[0].Threads[0].ThreadID != "PRRT_a" {
		t.Errorf("round-trip mismatch: %+v", out)
	}
	if err := WriteReviewThreadsReport(path, ReviewThreadsReport{}); err != nil {
		t.Fatal(err)
	}
	out, err = ReadReviewThreadsReport(path)
	if err != nil || out.PRs == nil || len(out.PRs) != 0 {
		t.Errorf("empty report must read back as an empty list: %+v, %v", out, err)
	}
}

func TestSameRepoRef(t *testing.T) {
	cases := []struct {
		nameWithOwner, requested, org string
		want                          bool
	}{
		{"o/r", "o/r", "o", true},
		{"o/r", "r", "o", true},
		{"O/R", "o/r", "", true},
		{"o/r", "r", "", true},
		{"o/r", "x/r", "o", false},
		{"o/r", "r2", "o", false},
		{"", "r", "o", false},
		{"o/r", "", "o", false},
	}
	for _, tc := range cases {
		if got := sameRepoRef(tc.nameWithOwner, tc.requested, tc.org); got != tc.want {
			t.Errorf("sameRepoRef(%q,%q,%q) = %v, want %v", tc.nameWithOwner, tc.requested, tc.org, got, tc.want)
		}
	}
}
