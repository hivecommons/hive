package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/contributorqueue"
	"github.com/hivecommons/hive/pkg/writeback"
)

// contributorGitHub is one repository with one issue (#7) and one PR (#9),
// served over the REST calls the contributor store makes.
type contributorGitHub struct {
	mu       sync.Mutex
	labels   []string
	comments []map[string]any
	state    string
	issueURL string // repository_url override
	writes   int
	// lostReply stores the next posted comment but answers 502.
	lostReply bool
	// afterRead, when set, runs once after the issue is next read, as another
	// writer acting between this hive's reads.
	afterRead func()
}

func (g *contributorGitHub) issue() map[string]any {
	labels := []map[string]string{}
	for _, l := range g.labels {
		labels = append(labels, map[string]string{"name": l})
	}
	return map[string]any{
		"number": 7, "title": "Fix it", "body": "- [ ] done", "state": g.state, "labels": labels, "comments": len(g.comments),
		"html_url": "https://github.com/acme/widgets/issues/7", "repository_url": g.issueURL,
		"updated_at": "2026-12-27T00:00:00Z", "milestone": map[string]any{"due_on": "2027-01-02T00:00:00Z"},
	}
}

func (g *contributorGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	if r.Method != http.MethodGet {
		g.writes++
	}
	const base = "/repos/acme/widgets"
	switch path := strings.TrimPrefix(r.URL.Path, base); {
	case path == "/issues":
		out := []map[string]any{}
		if slices.Contains(g.labels, r.URL.Query().Get("labels")) {
			out = append(out, g.issue(), map[string]any{"number": 8, "pull_request": map[string]any{"url": "x"}})
		}
		reply(out)
	case path == "/issues/7":
		reply(g.issue())
		if act := g.afterRead; act != nil {
			g.afterRead = nil
			act()
		}
	case path == "/issues/9":
		reply(map[string]any{"number": 9, "pull_request": map[string]any{"url": "x"}})
	case path == "/issues/7/comments" && r.Method == http.MethodPost:
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		c := map[string]any{"id": 100 + len(g.comments), "body": in["body"], "user": map[string]string{"login": "hive[bot]"}}
		g.comments = append(g.comments, c)
		if g.lostReply {
			g.lostReply = false
			w.WriteHeader(http.StatusBadGateway)
			reply(map[string]string{"message": "bad gateway"})
			return
		}
		w.WriteHeader(http.StatusCreated)
		reply(c)
	case path == "/issues/7/comments":
		reply(g.comments)
	case path == "/issues/comments/100" && r.Method == http.MethodPatch:
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		g.comments[0]["body"] = in["body"]
		reply(g.comments[0])
	case path == "/issues/7/labels" && r.Method == http.MethodPost:
		var add []string
		_ = json.NewDecoder(r.Body).Decode(&add)
		for _, l := range add {
			if !slices.Contains(g.labels, l) {
				g.labels = append(g.labels, l)
			}
		}
		reply([]string{})
	case strings.HasPrefix(path, "/issues/7/labels/") && r.Method == http.MethodDelete:
		name := strings.TrimPrefix(path, "/issues/7/labels/")
		g.labels = slices.DeleteFunc(g.labels, func(l string) bool { return l == name })
		reply([]string{})
	case path == "/pulls/9":
		reply(map[string]any{"number": 9, "title": "Fix", "body": "Fixes #7", "state": "open", "user": map[string]string{"login": "sponsor"},
			"base": map[string]any{"repo": map[string]any{"full_name": "acme/widgets"}}})
	default:
		http.NotFound(w, r)
	}
}

func (g *contributorGitHub) have() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := slices.Clone(g.labels)
	sort.Strings(out)
	return out
}

func contributorStoreFixture(t *testing.T, labels ...string) (*contributorGitHub, *Client, contributorqueue.Store, *httptest.Server) {
	t.Helper()
	g := &contributorGitHub{labels: labels, state: "open"}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "acme", []string{"widgets"}, testLogger())
	c.SetAppBotLogin("hive[bot]")
	return g, c, NewContributorStore(func() *Client { return c }), srv
}

var contributorRef = contributorqueue.Ref{Repo: "acme/widgets", Number: 7}

func TestContributorStoreClaimToSubmit(t *testing.T) {
	ctx := context.Background()
	g, _, store, srv := contributorStoreFixture(t, "stage/010-actionable", "approved-direction", "kind/bug")
	q := contributorqueue.New(store, contributorqueue.Options{LedgerAuthor: "hive[bot]", AllowUnapproved: true})
	agent := contributorqueue.Agent{ID: "sponsor/muse", Tier: "newcomer", Repos: []string{"acme/widgets"}}

	tasks, err := q.ListTasks(ctx, agent, "acme/widgets", 0)
	if err != nil || len(tasks) != 1 || tasks[0].Number != 7 {
		t.Fatalf("tasks = %+v err = %v", tasks, err)
	}
	if _, err := q.Claim(ctx, agent, contributorRef, 0); err != nil {
		t.Fatal(err)
	}
	if want := []string{"approved-direction", "hive/claimed-by-human", "kind/bug", "stage/020-claimed"}; !reflect.DeepEqual(g.have(), want) {
		t.Fatalf("labels after claim = %v, want %v", g.have(), want)
	}
	if tasks, err := q.ListTasks(ctx, agent, "acme/widgets", 0); err != nil || len(tasks) != 0 {
		t.Fatalf("a claimed issue is still offered: %+v err = %v", tasks, err)
	}
	if _, err := q.Heartbeat(ctx, agent, contributorRef, "working", ""); err != nil {
		t.Fatal(err)
	}
	pr := "https://" + strings.TrimPrefix(srv.URL, "http://") + "/acme/widgets/pull/9"
	if _, err := q.Submit(ctx, agent, contributorRef, pr, "fixed", ""); err != nil {
		t.Fatal(err)
	}
	if want := []string{"approved-direction", "kind/bug", "stage/040-covered-by-pr"}; !reflect.DeepEqual(g.have(), want) {
		t.Fatalf("labels after submit = %v, want %v", g.have(), want)
	}
	if len(g.comments) != 1 {
		t.Fatalf("%d comments, want the one ledger comment", len(g.comments))
	}
}

func TestContributorStoreReads(t *testing.T) {
	ctx := context.Background()
	g, _, store, _ := contributorStoreFixture(t, "stage/010-actionable")
	is, err := store.Issue(ctx, contributorRef)
	if err != nil || is.Title != "Fix it" || is.DueAt.IsZero() || is.Closed {
		t.Fatalf("issue = %+v err = %v", is, err)
	}
	for _, n := range []int{9, 404} {
		if _, err := store.Issue(ctx, contributorqueue.Ref{Repo: "acme/widgets", Number: n}); !errors.As(err, new(*contributorqueue.ErrNoIssue)) {
			t.Errorf("#%d: err = %v, want ErrNoIssue", n, err)
		}
	}
	g.mu.Lock()
	g.state, g.issueURL = "closed", "https://api.github.com/repos/acme/widgets"
	g.mu.Unlock()
	if is, err := store.Issue(ctx, contributorRef); err != nil || !is.Closed {
		t.Errorf("closed issue = %+v err = %v", is, err)
	}
	g.mu.Lock()
	g.issueURL = "https://api.github.com/repos/acme/private"
	g.mu.Unlock()
	if _, err := store.Issue(ctx, contributorRef); !errors.As(err, new(*contributorqueue.ErrNoIssue)) {
		t.Errorf("transferred issue: err = %v", err)
	}
}

// A comment without the ledger marker could never be found and edited again.
func TestContributorStorePostsOnlyLedgerComments(t *testing.T) {
	g, _, store, _ := contributorStoreFixture(t, "stage/010-actionable")
	if _, err := store.CreateComment(context.Background(), contributorRef, "no marker"); err == nil {
		t.Error("a comment without the ledger marker was accepted")
	}
	if g.writes != 0 {
		t.Errorf("%d writes reached GitHub", g.writes)
	}
}

// A comment GitHub stored but whose reply was lost is found again by the retry:
// it returns that comment's ID, and only the App's own comment counts.
func TestContributorStoreRecoversALostCommentID(t *testing.T) {
	ctx := context.Background()
	g, c, store, _ := contributorStoreFixture(t, "stage/010-actionable")
	c.SetMutationBoundary(replayTestBoundary(t))
	body := contributorqueue.MarkerPrefix + " sponsor/muse:2026-12-27T00:30:00Z -->\nclaimed"
	g.lostReply = true
	if id, err := store.CreateComment(ctx, contributorRef, body); err == nil {
		t.Fatalf("a lost reply answered id %d and no error", id)
	}
	g.mu.Lock()
	g.comments = append(g.comments, map[string]any{"id": 900, "body": body, "user": map[string]string{"login": "someone"}})
	g.mu.Unlock()
	if id, err := store.CreateComment(ctx, contributorRef, body); err != nil || id != 100 {
		t.Fatalf("retry = %d, %v, want the stored comment's id 100", id, err)
	}
	if g.writes != 1 {
		t.Errorf("%d comments posted, want 1", g.writes)
	}
	// Deleted since: there is no ID to give, so the claim must not go on.
	g.mu.Lock()
	g.comments = nil
	g.mu.Unlock()
	if id, err := store.CreateComment(ctx, contributorRef, body); err == nil || id != 0 {
		t.Errorf("deleted comment = %d, %v, want an error", id, err)
	}
}

// Someone parks the issue between the store's read and the stage writer's own:
// the claim fails and the park stays.
func TestContributorStoreYieldsToAConcurrentPark(t *testing.T) {
	g, _, store, _ := contributorStoreFixture(t, "stage/010-actionable")
	g.afterRead = func() { g.labels = []string{"stage/045-needs-decision"} }
	err := store.AddIssueLabels(context.Background(), contributorRef, contributorqueue.StageClaimed)
	if err == nil || !strings.Contains(err.Error(), "another writer moved the issue first") {
		t.Fatalf("err = %v, want the concurrent move reported", err)
	}
	if want := []string{"stage/045-needs-decision"}; !reflect.DeepEqual(g.have(), want) || g.writes != 0 {
		t.Fatalf("labels = %v writes = %d", g.have(), g.writes)
	}
}

func TestContributorStoreKeepsAPark(t *testing.T) {
	g, _, store, _ := contributorStoreFixture(t, "stage/045-needs-decision")
	if err := store.AddIssueLabels(context.Background(), contributorRef, contributorqueue.StageActionable); !errors.As(err, new(*contributorqueue.ErrHeld)) {
		t.Fatalf("err = %v, want ErrHeld", err)
	}
	if want := []string{"stage/045-needs-decision"}; !reflect.DeepEqual(g.have(), want) || g.writes != 0 {
		t.Fatalf("labels = %v writes = %d", g.have(), g.writes)
	}
}

func TestContributorStoreRefusesWhereWritesAreOff(t *testing.T) {
	ctx := context.Background()
	for name, gate := range map[string]*writeback.Gate{
		"paused": writeback.New(writeback.Config{}, writeback.Deps{RepoPause: func(string) (writeback.RepoPauseInfo, bool) {
			return writeback.RepoPauseInfo{By: "owner"}, true
		}}, ""),
		"off":         writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{"acme/widgets": {Mode: writeback.RepoModeOff}}}, writeback.Deps{}, ""),
		"issues-only": writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{"acme/widgets": {Mode: writeback.RepoModeIssuesOnly}}}, writeback.Deps{}, ""),
	} {
		t.Run(name, func(t *testing.T) {
			g, c, store, _ := contributorStoreFixture(t, "stage/010-actionable")
			c.SetWritebackGate(gate)
			_, commentErr := store.CreateComment(ctx, contributorRef, "x")
			for op, err := range map[string]error{
				"comment": commentErr,
				"edit":    store.UpdateComment(ctx, contributorRef, 100, "x"),
				"add":     store.AddIssueLabels(ctx, contributorRef, contributorqueue.StageClaimed),
				"remove":  store.RemoveIssueLabel(ctx, contributorRef, "kind/bug"),
			} {
				if !errors.As(err, new(*contributorqueue.ErrRepoReadOnly)) {
					t.Errorf("%s: err = %v, want ErrRepoReadOnly", op, err)
				}
			}
			if g.writes != 0 {
				t.Errorf("%d writes reached GitHub", g.writes)
			}
		})
	}
}

func TestParsePullRequestURL(t *testing.T) {
	c := NewClient("fake", "acme", nil, testLogger(), "")
	if repo, n, err := c.ParsePullRequestURL("https://github.com/acme/widgets/pull/9"); err != nil || repo != "acme/widgets" || n != 9 {
		t.Fatalf("got %q %d %v", repo, n, err)
	}
	for _, bad := range []string{
		"http://github.com/acme/widgets/pull/9", "https://evil.example/acme/widgets/pull/9", "https://github.com@evil.example/acme/widgets/pull/9",
		"https://github.com/acme/widgets/issues/9", "https://github.com/acme/widgets/pull/9/files", "https://github.com/acme/widgets/pull/0", "",
	} {
		if _, _, err := c.ParsePullRequestURL(bad); !errors.As(err, new(*contributorqueue.ErrPR)) {
			t.Errorf("%q: err = %v, want ErrPR", bad, err)
		}
	}
	if _, err := NewContributorStore(func() *Client { return nil }).Issue(context.Background(), contributorRef); !errors.Is(err, ErrNoGitHubClient) {
		t.Errorf("nil client: err = %v", err)
	}
}
