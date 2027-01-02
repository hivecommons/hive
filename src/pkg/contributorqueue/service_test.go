package contributorqueue

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/issueclaim"
)

var t0 = time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)

// fakeStore is GitHub reduced to the labels and comments the service touches.
type fakeStore struct {
	mu       sync.Mutex
	issues   map[Ref]*Issue
	prs      map[string]PullRequest
	nextID   int64
	comments int
	// beforeReread runs between the ledger write and the compare-after-set
	// read, so a test can land a rival claim in the race window.
	beforeReread func(ref Ref)
	fail         map[string]error
	// failAt lets op succeed failAt[op] more times, then fail once.
	failAt map[string]int
}

// failAfter makes op succeed n more times and then fail exactly once.
func (s *fakeStore) failAfter(op string, n int) {
	if s.failAt == nil {
		s.failAt = map[string]int{}
	}
	s.failAt[op] = n
}

func (s *fakeStore) failNow(op string) error {
	if err := s.fail[op]; err != nil {
		return err
	}
	n, ok := s.failAt[op]
	if !ok {
		return nil
	}
	if n == 0 {
		delete(s.failAt, op)
		return errors.New(op + " failed once")
	}
	s.failAt[op] = n - 1
	return nil
}

func newStore(issues ...Issue) *fakeStore {
	s := &fakeStore{issues: map[Ref]*Issue{}, prs: map[string]PullRequest{}, nextID: 100, fail: map[string]error{}}
	for i := range issues {
		is := issues[i]
		s.issues[is.Ref] = &is
	}
	return s
}

func (s *fakeStore) ListIssues(_ context.Context, repo, label string) ([]Issue, error) {
	if err := s.fail["list"]; err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Issue
	for _, is := range s.issues {
		if is.Repo == repo && hasLabel(is.Labels, label) {
			out = append(out, *is)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

func (s *fakeStore) Issue(_ context.Context, ref Ref) (Issue, error) {
	if err := s.fail["issue"]; err != nil {
		return Issue{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	is, ok := s.issues[ref]
	if !ok {
		return Issue{}, fmt.Errorf("%s: not found", ref)
	}
	cp := *is
	cp.Labels = append([]string(nil), is.Labels...)
	cp.Comments = append([]Comment(nil), is.Comments...)
	return cp, nil
}

func (s *fakeStore) AddIssueLabels(_ context.Context, ref Ref, labels ...string) error {
	if err := s.fail["add"]; err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range labels {
		if !hasLabel(s.issues[ref].Labels, l) {
			s.issues[ref].Labels = append(s.issues[ref].Labels, l)
		}
	}
	return nil
}

func (s *fakeStore) RemoveIssueLabel(_ context.Context, ref Ref, label string) error {
	if err := s.failNow("remove"); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var kept []string
	for _, l := range s.issues[ref].Labels {
		if !strings.EqualFold(l, label) {
			kept = append(kept, l)
		}
	}
	s.issues[ref].Labels = kept
	return nil
}

func (s *fakeStore) CreateComment(_ context.Context, ref Ref, body string) (int64, error) {
	if err := s.fail["create"]; err != nil {
		return 0, err
	}
	s.mu.Lock()
	s.nextID++
	id := s.nextID
	s.comments++
	s.issues[ref].Comments = append(s.issues[ref].Comments, Comment{ID: id, Author: relayLogin, Body: body})
	hook := s.beforeReread
	s.beforeReread = nil
	s.mu.Unlock()
	if hook != nil {
		hook(ref)
	}
	return id, nil
}

func (s *fakeStore) UpdateComment(_ context.Context, ref Ref, id int64, body string) error {
	if err := s.fail["update"]; err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.issues[ref].Comments {
		if s.issues[ref].Comments[i].ID == id {
			s.issues[ref].Comments[i].Body = body
			return nil
		}
	}
	return fmt.Errorf("comment %d not found", id)
}

func (s *fakeStore) PullRequest(_ context.Context, url string) (PullRequest, error) {
	pr, ok := s.prs[url]
	if !ok {
		return PullRequest{}, fmt.Errorf("%s: not found", url)
	}
	return pr, nil
}

func (s *fakeStore) labels(ref Ref) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]string(nil), s.issues[ref].Labels...)
	sort.Strings(out)
	return out
}

func (s *fakeStore) ledger(ref Ref) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	cs := s.issues[ref].Comments
	if len(cs) == 0 {
		return ""
	}
	return cs[len(cs)-1].Body
}

func (s *fakeStore) commentCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.comments
}

const repo = "hivecommons/forager"

// granted is the enrollment every test agent carries unless it tests the
// repository gate: an enrollment with no repositories grants none.
var granted = []string{repo}

func actionable(n int, extra ...string) Issue {
	return Issue{Ref: Ref{repo, n}, Title: fmt.Sprintf("issue %d", n), URL: fmt.Sprintf("https://github.com/%s/issues/%d", repo, n),
		Labels: append([]string{StageActionable, ApprovedDirectionLabel, HiveLiteActionableLabel}, extra...), UpdatedAt: t0.Add(-time.Hour)}
}

// clock is a settable time source shared by a Service and its test.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// relayLogin is the GitHub login the fake relay posts contributor ledger
// comments as; Options.LedgerAuthor must name it, or no marker is trusted.
const relayLogin = "hive-relay[bot]"

func newService(st *fakeStore, opts Options) (*Service, *clock) {
	ck := &clock{t: t0}
	opts.Now = ck.now
	if opts.LedgerAuthor == "" {
		opts.LedgerAuthor = relayLogin
	}
	return New(st, opts), ck
}

var muse = Agent{ID: "hanthor/muse", Tier: "contributor", Repos: granted}
var codex = Agent{ID: "kellyaa/codex", Tier: "newcomer", ClaimCap: 1, Repos: granted}

func mustClaim(t *testing.T, s *Service, a Agent, ref Ref) *Claim {
	t.Helper()
	c, err := s.Claim(context.Background(), a, ref, 0)
	if err != nil {
		t.Fatalf("claim %s for %s: %v", ref, a.ID, err)
	}
	return c
}

func TestStageMachine(t *testing.T) {
	edges := []struct {
		from, to string
		ok       bool
	}{
		{StageActionable, StageClaimed, true},
		{StageActionable, StageCoveredByPR, false},
		{StageClaimed, StagePRInProgress, true},
		{StageClaimed, StageCoveredByPR, true},
		{StageClaimed, StageActionable, true},
		{StageClaimed, StageNeedsDecision, true},
		{StageClaimed, StageReviewPending, false},
		{StagePRInProgress, StageCoveredByPR, true},
		{StagePRInProgress, StageActionable, true},
		// Past 040 the PR takes over; the issue never moves through here.
		{StageCoveredByPR, StageReviewPending, false},
		{StageCoveredByPR, StageNeedsDecision, false},
		{StageReviewPending, StageFixing, false},
		{StageAwaitingMergeAdmission, StageMergeQueue, false},
		{StageMergeQueue, StageActionable, false},
		{StageNeedsDecision, StageActionable, true},
		{StageNeedsDecision, StageClaimed, false},
		// stage/090 is a PR-only stage since #12528; the issue park is 045.
		{"stage/090-needs-human", StageActionable, false},
		{StageClaimed, "stage/090-needs-human", false},
		{"", StageClaimed, false},
	}
	for _, e := range edges {
		var labels []string
		if e.from != "" {
			labels = []string{"kind/bug", e.from}
		}
		if got := Legal(labels, e.to); got != e.ok {
			t.Errorf("Legal(%q -> %q) = %v, want %v", e.from, e.to, got, e.ok)
		}
	}
	if got := Stage([]string{StageActionable, StageClaimed, "size/M"}); got != StageClaimed {
		t.Errorf("Stage picks %q, want the highest", got)
	}
	if StageNeedsDecision != "stage/045-needs-decision" || StageActionable != "stage/010-actionable" || StageMergeQueue != "stage/100-merge-queue" {
		t.Errorf("stage labels = %q %q %q", StageNeedsDecision, StageActionable, StageMergeQueue)
	}
	_, err := transition(Ref{repo, 1}, []string{StageMergeQueue}, StageActionable)
	var illegal *ErrIllegalTransition
	if !errors.As(err, &illegal) || illegal.Current != StageMergeQueue || !strings.Contains(err.Error(), "current stage stage/100-merge-queue") {
		t.Fatalf("transition err = %v", err)
	}
	if err := (&ErrIllegalTransition{Ref: Ref{repo, 2}, To: StageClaimed}).Error(); !strings.Contains(err, "no stage label") {
		t.Errorf("unlabelled error = %q", err)
	}
	// stage/017-possible-existing is the prior-art park: a hard suppress no
	// agent may claim through, even when a stale 010 label sits beside it.
	_, err = transition(Ref{repo, 1}, []string{StageActionable, "stage/017-possible-existing"}, StageClaimed)
	if !errors.As(err, &illegal) || illegal.Current != "stage/017-possible-existing" {
		t.Fatalf("parked transition err = %v", err)
	}
	remove, err := transition(Ref{repo, 1}, []string{StageActionable, StageClaimed}, StagePRInProgress)
	if err != nil || len(remove) != 2 {
		t.Fatalf("transition remove = %v err = %v", remove, err)
	}
}

func TestMarkerRoundTrip(t *testing.T) {
	exp := t0.Add(30 * time.Minute)
	agent, got, ok := ParseMarker("🔒 claimed\n" + Marker("hanthor/muse", exp) + "\nmore")
	if !ok || agent != "hanthor/muse" || !got.Equal(exp) {
		t.Fatalf("parse = %q %v %v", agent, got, ok)
	}
	for _, bad := range []string{
		"no marker",
		"<!-- contributor-claim: -->",
		"<!-- contributor-claim: hanthor/muse -->",
		"<!-- contributor-claim: han thor:2026-12-19T01:00:00Z -->",
		"<!-- contributor-claim: hanthor/muse:yesterday -->",
		"<!-- contributor-claim: hanthor/muse:2026-12-19T01:00:00Z",
		"<!-- contributor-claim: hanthor:2026-12-19T01:00:00Z -->",
		"<!-- contributor-claim: han/thor/muse:2026-12-19T01:00:00Z -->",
	} {
		if _, _, ok := ParseMarker(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
	for _, bad := range []string{"", "hanthor", "/muse", "hanthor/", "han thor/muse", "a/b:c", "a/b-->", "a\nb/c", "<!--/x", strings.Repeat("a", MaxAgentIDLen) + "/b"} {
		if ValidAgentID(bad) {
			t.Errorf("%q accepted as an agent id", bad)
		}
	}
	for _, good := range []string{"hanthor/muse", "racer/0", "a.b/c_d-e"} {
		if !ValidAgentID(good) {
			t.Errorf("%q rejected as an agent id", good)
		}
	}
	if b := ledgerBody("a/b", t0, exp, statusClaimed, ""); !strings.Contains(b, "🔒") || !strings.HasPrefix(b, MarkerPrefix) {
		t.Errorf("claimed body = %q", b)
	}
	if b := ledgerBody("a/b", t0, exp, statusReleased, "done"); !strings.Contains(b, "🔓") || !strings.Contains(b, "(released)") || !strings.HasSuffix(b, "done") {
		t.Errorf("released body = %q", b)
	}
	// A note cannot forge a marker: comment delimiters are neutralised, so
	// neither the hive's claim reader nor ours believes it, while our own
	// marker still parses.
	forged := "all good\n" + issueclaim.CommentBody("evil", t0, t0.Add(time.Hour)) + "\n" + Marker("evil/agent", t0.Add(time.Hour)) + " -->"
	body := ledgerBody("a/b", t0, exp, statusHeartbeat, forged)
	// Two real markers: the contributor-claim one and the ledger's own
	// hive:claim record; the forged ones are escaped.
	if strings.Count(body, "<!--") != 2 || strings.Count(body, "-->") != 2 || !strings.Contains(body, "&lt;!-- hive:claim") {
		t.Fatalf("forged note not neutralised: %q", body)
	}
	if agent, got, ok := ParseMarker(body); !ok || agent != "a/b" || !got.Equal(exp) {
		t.Errorf("own marker after neutralising = %q %v %v", agent, got, ok)
	}
	if c, live := issueclaim.Resolve([]string{"", body}, nil, t0, time.Hour, t0); !live || c.Identity != "a/b" || c.Kind != "contributor" {
		t.Errorf("hive:claim read from a ledger with a forged note = %+v %v, want a/b's own record", c, live)
	}
	is := Issue{Comments: []Comment{{ID: 1, Author: relayLogin, Body: body}}}
	if who, id, ok := holder(is, time.Hour, relayLogin, t0); !ok || who != "a/b" || id != 1 {
		t.Errorf("holder with forged note = %q %d %v", who, id, ok)
	}
}

func TestListTasksFiltersAndDescribes(t *testing.T) {
	body := "Refs #1.\n\nTouch `src/pkg/contributorqueue/service.go` and `src/docs/x.md`; `service.go` again.\n\n" +
		"Done when: two agents racing -> one claim\n- idempotent retry\n- heartbeat prevents reap\n\n## Notes\n- [ ] tests for each transition\n- [x] docs\n"
	rich := actionable(1, "size/L")
	rich.Body = body
	held := actionable(2, "hold")
	parked := actionable(3, NeedsHumanLabel)
	claimedLabel := actionable(4, "hive/claimed-by-human")
	hiveClaimed := actionable(5)
	hiveClaimed.Comments = []Comment{{ID: 1, Author: relayLogin, Body: issueclaim.CommentBody("kellyaa", t0.Add(-time.Minute), t0.Add(20*time.Minute))}}
	mcpClaimed := actionable(6)
	mcpClaimed.Comments = []Comment{{ID: 2, Author: relayLogin, Body: ledgerBody("x/y", t0, t0.Add(10*time.Minute), statusClaimed, "")}}
	expiredMCP := actionable(7)
	expiredMCP.Comments = []Comment{{ID: 3, Author: relayLogin, Body: ledgerBody("x/y", t0, t0.Add(-10*time.Minute), statusReleased, "")}}
	unapproved := Issue{Ref: Ref{repo, 8}, Labels: []string{StageActionable}}
	security := actionable(9, "security")
	assigned := actionable(10)
	assigned.Assignees = []string{"hanthor"}
	moved := actionable(11, StageClaimed)
	other := actionable(12)
	other.Repo = "hivecommons/other"

	st := newStore(rich, held, parked, claimedLabel, hiveClaimed, mcpClaimed, expiredMCP, unapproved, security, assigned, moved, other)
	s, _ := newService(st, Options{})
	sponsored := Agent{ID: "hanthor/muse", Tier: TierMaintainerSponsored, Repos: granted}
	tasks, err := s.ListTasks(context.Background(), sponsored, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	var nums []int
	for _, task := range tasks {
		nums = append(nums, task.Number)
	}
	if want := []int{1, 7, 9}; !reflect.DeepEqual(nums, want) {
		t.Fatalf("tasks = %v, want %v", nums, want)
	}
	got := tasks[0]
	if got.Scope != "L" || got.TrustTierRequired != "newcomer" || got.URL == "" || got.Title != "issue 1" {
		t.Errorf("task = %+v", got)
	}
	wantAcc := []string{"two agents racing -> one claim", "idempotent retry", "heartbeat prevents reap", "tests for each transition", "docs"}
	if !reflect.DeepEqual(got.Acceptance, wantAcc) {
		t.Errorf("acceptance = %q, want %q", got.Acceptance, wantAcc)
	}
	if want := []string{"src/pkg/contributorqueue/service.go", "src/docs/x.md"}; !reflect.DeepEqual(got.Files, want) {
		t.Errorf("files = %q, want %q", got.Files, want)
	}
	if tasks[2].TrustTierRequired != "maintainer-sponsored" || tasks[1].Scope != "unknown" {
		t.Errorf("tiers/scope: %+v %+v", tasks[1], tasks[2])
	}

	// A newcomer is not offered what its tier may not claim.
	if tasks, _ := s.ListTasks(context.Background(), codex, repo, 0); len(tasks) != 2 || tasks[0].Number != 1 || tasks[1].Number != 7 {
		t.Errorf("newcomer tasks = %+v, want #1 and #7", tasks)
	}
	if _, err := s.ListTasks(context.Background(), Agent{ID: "x/y", Repos: []string{"hivecommons/other"}}, repo, 0); !errors.As(err, new(*ErrRepoNotGranted)) {
		t.Errorf("list outside the enrolled repos err = %v", err)
	}
	if limited, _ := s.ListTasks(context.Background(), sponsored, repo, 1); len(limited) != 1 {
		t.Errorf("limit 1 returned %d", len(limited))
	}
	loose, _ := newService(st, Options{AllowUnapproved: true})
	if tasks, _ = loose.ListTasks(context.Background(), sponsored, repo, 0); len(tasks) != 4 {
		t.Errorf("AllowUnapproved returned %d tasks, want 4", len(tasks))
	}
	st.fail["list"] = errors.New("rate limited")
	if _, err := s.ListTasks(context.Background(), sponsored, repo, 0); err == nil {
		t.Error("list error swallowed")
	}
}

func TestListTasksAcceptanceAfterBlankLine(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{
			name: "plain bullets",
			body: "## Done when\n\n- First result\n- Second result\n\nLater paragraph",
			want: []string{"First result", "Second result"},
		},
		{
			name: "paragraph before next heading",
			body: "Background\n\n## Acceptance criteria\n\nThe task shows both results.\n## Notes\nExtra context",
			want: []string{"The task shows both results."},
		},
		{
			name: "checkboxes before and inside the section",
			body: "- [x] Setup\n## Done when\n\n- [ ] Tests pass\n\nLater paragraph",
			want: []string{"Setup", "Tests pass"},
		},
		{
			name: "inline criterion ends at blank line",
			body: "Done when: Tests pass\n\nLater paragraph",
			want: []string{"Tests pass"},
		},
		{
			name: "wrapped line starting with an issue number",
			body: "## Done when\n- The row for\n  #27847 is right\n- Second result\n## Notes\nExtra context",
			want: []string{"The row for", "#27847 is right", "Second result"},
		},
		{
			name: "empty section",
			body: "## Acceptance criteria\n\n## Notes\nExtra context",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := actionable(1)
			issue.Body = tc.body
			s, _ := newService(newStore(issue), Options{})
			tasks, err := s.ListTasks(context.Background(), codex, repo, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(tasks) != 1 {
				t.Fatalf("got %d tasks, want 1", len(tasks))
			}
			if got := tasks[0].Acceptance; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("acceptance = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClaimIsAtomicAndIdempotent(t *testing.T) {
	st := newStore(actionable(1), actionable(2))
	s, ck := newService(st, Options{})
	ctx := context.Background()
	ref := Ref{repo, 1}

	c, err := s.Claim(ctx, muse, ref, 0)
	if err != nil {
		t.Fatal(err)
	}
	if c.Agent != muse.ID || !c.ExpiresAt.Equal(t0.Add(DefaultTTL)) || c.LedgerID == 0 || !c.restoreHiveLite {
		t.Fatalf("claim = %+v", c)
	}
	if want := []string{ApprovedDirectionLabel, ClaimedByLabel, StageClaimed}; !reflect.DeepEqual(st.labels(ref), want) {
		t.Fatalf("labels after claim = %v, want %v", st.labels(ref), want)
	}
	if agent, exp, ok := ParseMarker(st.ledger(ref)); !ok || agent != muse.ID || !exp.Equal(c.ExpiresAt) {
		t.Fatalf("ledger = %q", st.ledger(ref))
	}

	// The loser of a race is told who holds it, and nothing is written.
	_, err = s.Claim(ctx, codex, ref, 0)
	var claimed *ErrClaimed
	if !errors.As(err, &claimed) || claimed.Holder != muse.ID {
		t.Fatalf("second agent err = %v", err)
	}
	// A retry by the holder returns the same claim without a new comment.
	again, err := s.Claim(ctx, muse, ref, 0)
	if err != nil || again.LedgerID != c.LedgerID || st.commentCount() != 1 {
		t.Fatalf("retry = %+v err=%v comments=%d", again, err, st.commentCount())
	}
	// Both are copies: a caller cannot reach into the service's record.
	c.ExpiresAt, again.ExpiresAt = time.Time{}, time.Time{}
	if id := s.WhoAmI(muse); len(id.Claims) != 1 || !id.Claims[0].ExpiresAt.Equal(t0.Add(DefaultTTL)) {
		t.Fatalf("returned claim aliases the stored one: %+v", id.Claims)
	}
	ck.advance(time.Minute)
	// Many agents racing one issue through the same writer: one claim.
	ref2 := Ref{repo, 2}
	var wg sync.WaitGroup
	var wins int
	var winsMu sync.Mutex
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := s.Claim(ctx, Agent{ID: fmt.Sprintf("racer/%d", i), Repos: granted}, ref2, 0); err == nil {
				winsMu.Lock()
				wins++
				winsMu.Unlock()
			} else if !errors.As(err, new(*ErrClaimed)) {
				t.Errorf("racer %d err = %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 || st.commentCount() != 2 {
		t.Fatalf("wins = %d comments = %d, want 1 and 2", wins, st.commentCount())
	}
	if ev := s.Events(); len(ev) != 2 || ev[0].Action != "claim" || ev[0].Agent != muse.ID {
		t.Errorf("events = %+v", ev)
	}
}

func TestClaimLosesRaceToAnotherWriter(t *testing.T) {
	st := newStore(actionable(1))
	s, _ := newService(st, Options{})
	ref := Ref{repo, 1}
	// Another writer's ledger comment lands right after ours is written but
	// GitHub ordered it first: the compare-after-set read sees it and ours
	// stands down.
	st.beforeReread = func(ref Ref) {
		st.mu.Lock()
		defer st.mu.Unlock()
		is := st.issues[ref]
		rival := Comment{ID: 50, Author: relayLogin, Body: ledgerBody("rival/agent", t0, t0.Add(20*time.Minute), statusClaimed, "")}
		is.Comments = append([]Comment{rival}, is.Comments...)
	}
	_, err := s.Claim(context.Background(), muse, ref, 0)
	var claimed *ErrClaimed
	if !errors.As(err, &claimed) || claimed.Holder != "rival/agent" {
		t.Fatalf("err = %v", err)
	}
	if _, exp, ok := ParseMarker(st.ledger(ref)); !ok || exp.After(t0) || !strings.Contains(st.ledger(ref), "lost the claim race") {
		t.Fatalf("our ledger after losing = %q", st.ledger(ref))
	}
	if len(s.WhoAmI(muse).Claims) != 0 {
		t.Error("lost claim still remembered")
	}
	// Our withdrawn comment is newer than the winner's live one and must
	// not shadow it: the winner is still the holder, for this writer and
	// for one that starts fresh over the same ledger.
	is, _ := st.Issue(context.Background(), ref)
	if who, id, ok := holder(is, DefaultTTL, relayLogin, t0); !ok || who != "rival/agent" || id != 50 {
		t.Fatalf("holder after a withdrawn loser = %q %d %v", who, id, ok)
	}
	if _, err := s.Claim(context.Background(), codex, ref, 0); !errors.As(err, &claimed) || claimed.Holder != "rival/agent" {
		t.Errorf("third agent err = %v, want claimed by rival", err)
	}
	fresh := New(st, Options{LedgerAuthor: relayLogin, Now: func() time.Time { return t0.Add(time.Minute) }})
	rival := Agent{ID: "rival/agent", Repos: granted}
	if c, err := fresh.Claim(context.Background(), rival, ref, 0); err != nil || c.LedgerID != 50 || st.commentCount() != 1 {
		t.Fatalf("winner's retry after restart = %+v err=%v comments=%d", c, err, st.commentCount())
	}
	if _, err := fresh.Heartbeat(context.Background(), rival, ref, "", ""); err != nil {
		t.Errorf("winner's heartbeat after restart: %v", err)
	}

	// When the withdrawal itself fails the loss is reported together with
	// the write error, and the audit log does not pretend it landed.
	st2 := newStore(actionable(1))
	s2, _ := newService(st2, Options{})
	st2.beforeReread = func(ref Ref) {
		st2.mu.Lock()
		defer st2.mu.Unlock()
		is := st2.issues[ref]
		is.Comments = append([]Comment{{ID: 50, Author: relayLogin, Body: ledgerBody("rival/agent", t0, t0.Add(20*time.Minute), statusClaimed, "")}}, is.Comments...)
		st2.fail["update"] = errors.New("update failed")
	}
	_, err = s2.Claim(context.Background(), muse, ref, 0)
	if !errors.As(err, &claimed) || claimed.Holder != "rival/agent" || !strings.Contains(err.Error(), "withdrawing ledger comment") {
		t.Fatalf("err with failed withdrawal = %v", err)
	}
	if ev := s2.Events(); len(ev) != 1 || ev[0].Action != "claim-lost-withdraw-failed" {
		t.Errorf("events = %+v", ev)
	}
}

func TestClaimRefusals(t *testing.T) {
	st := newStore(actionable(1, "hold/review"), actionable(2, NeedsHumanLabel), actionable(3, "hive/claimed-by-hive"),
		Issue{Ref: Ref{repo, 4}, Labels: []string{StageActionable}}, actionable(5, StagePRInProgress), actionable(6), actionable(7), actionable(8))
	s, _ := newService(st, Options{ClaimCap: 2})
	ctx := context.Background()

	cases := []struct {
		n    int
		want any
	}{
		{1, new(*ErrHeld)}, {2, new(*ErrHeld)}, {3, new(*ErrClaimed)}, {4, new(*ErrNotApproved)}, {5, new(*ErrIllegalTransition)},
	}
	for _, c := range cases {
		_, err := s.Claim(ctx, muse, Ref{repo, c.n}, 0)
		if err == nil || !errors.As(err, c.want) {
			t.Errorf("#%d err = %v, want %T", c.n, err, c.want)
		}
		if l := st.labels(Ref{repo, c.n}); hasLabel(l, ClaimedByLabel) {
			t.Errorf("#%d refused but labelled: %v", c.n, l)
		}
	}
	for _, id := range []string{"", "hanthor", "a/b:c", "a/b -->", "x\ny/z"} {
		if _, err := s.Claim(ctx, Agent{ID: id, Repos: granted}, Ref{repo, 6}, 0); !errors.Is(err, ErrBadAgentID) {
			t.Errorf("agent id %q err = %v, want ErrBadAgentID", id, err)
		}
	}
	if _, err := s.Heartbeat(ctx, Agent{ID: "a/b -->", Repos: granted}, Ref{repo, 6}, "", ""); !errors.Is(err, ErrBadAgentID) {
		t.Errorf("heartbeat with a bad id err = %v", err)
	}
	// The enrollment's repositories gate the claim; an empty list grants
	// none rather than every repository the App can write.
	var notGranted *ErrRepoNotGranted
	if _, err := s.Claim(ctx, Agent{ID: "bare/agent"}, Ref{repo, 6}, 0); !errors.As(err, &notGranted) {
		t.Errorf("claim with no enrolled repos err = %v", err)
	}
	scoped := Agent{ID: "scoped/agent", Repos: []string{"hivecommons/other"}}
	if _, err := s.Claim(ctx, scoped, Ref{repo, 6}, 0); !errors.As(err, &notGranted) || notGranted.Repo != repo {
		t.Errorf("claim outside the enrolled repos err = %v", err)
	}
	if l := st.labels(Ref{repo, 6}); hasLabel(l, ClaimedByLabel) {
		t.Errorf("refused claim labelled: %v", l)
	}
	scoped.Repos = append(scoped.Repos, strings.ToUpper(repo))
	if _, err := s.Claim(ctx, scoped, Ref{repo, 6}, 0); err != nil {
		t.Fatalf("claim inside the enrolled repos: %v", err)
	}
	if err := s.Release(ctx, scoped, Ref{repo, 6}, ""); err != nil {
		t.Fatal(err)
	}
	// The hive's own claim marker holds the issue too.
	st.issues[Ref{repo, 6}].Comments = []Comment{{ID: 1, Author: relayLogin, Body: issueclaim.CommentBody(muse.ID, t0.Add(-time.Minute), t0.Add(time.Hour))}}
	if _, err := s.Claim(ctx, muse, Ref{repo, 6}, 0); !errors.As(err, new(*ErrClaimed)) {
		t.Errorf("hive:claim with the same identity err = %v", err)
	}
	st.issues[Ref{repo, 6}].Comments = nil

	// The TTL is clamped, and the cap counts live claims.
	c, err := s.Claim(ctx, muse, Ref{repo, 6}, 10*time.Hour)
	if err != nil || !c.ExpiresAt.Equal(t0.Add(s.opts.TTL)) {
		t.Fatalf("clamped claim = %+v err=%v", c, err)
	}
	mustClaim(t, s, muse, Ref{repo, 7})
	var capErr *ErrClaimCap
	if _, err := s.Claim(ctx, muse, Ref{repo, 8}, 0); !errors.As(err, &capErr) || capErr.Cap != 2 {
		t.Fatalf("over cap err = %v", err)
	}
	// An agent's own cap outranks the service default.
	st2 := newStore(actionable(1), actionable(2))
	s2, _ := newService(st2, Options{})
	mustClaim(t, s2, codex, Ref{repo, 1})
	if _, err := s2.Claim(ctx, codex, Ref{repo, 2}, 0); !errors.As(err, &capErr) || capErr.Cap != 1 {
		t.Fatalf("newcomer cap err = %v", err)
	}
	// The trust tier the task advertises is enforced, not advisory.
	st3 := newStore(actionable(1, "security"), Issue{Ref: Ref{repo, 2}, Labels: []string{StageActionable}})
	s3, _ := newService(st3, Options{AllowUnapproved: true})
	var tierErr *ErrTier
	if _, err := s3.Claim(ctx, muse, Ref{repo, 1}, 0); !errors.As(err, &tierErr) || tierErr.Required != TierMaintainerSponsored {
		t.Errorf("contributor claim on a security issue err = %v", err)
	}
	if _, err := s3.Claim(ctx, Agent{ID: "no/tier", Repos: granted}, Ref{repo, 2}, 0); !errors.As(err, &tierErr) || tierErr.Required != TierContributor {
		t.Errorf("tierless claim on an unapproved issue err = %v", err)
	}
	if l := st3.labels(Ref{repo, 1}); hasLabel(l, ClaimedByLabel) {
		t.Errorf("tier-refused claim labelled: %v", l)
	}
	mustClaim(t, s3, Agent{ID: "kellyaa/sponsored", Tier: TierMaintainerSponsored, Repos: granted}, Ref{repo, 1})
	mustClaim(t, s3, muse, Ref{repo, 2})
	for _, e := range []error{capErr, tierErr, &ErrHeld{Ref{repo, 1}, "hold"}, &ErrNotApproved{Ref{repo, 1}}, &ErrNoClaim{Ref{repo, 1}, "a/b"}, &ErrPR{"u", "r"}} {
		if e.Error() == "" {
			t.Errorf("%T renders empty", e)
		}
	}
}

func TestHeartbeatKeepsTheClaimAndReapReturnsIt(t *testing.T) {
	st := newStore(actionable(1), actionable(2))
	s, ck := newService(st, Options{TTL: 30 * time.Minute})
	ctx := context.Background()
	a, b := Ref{repo, 1}, Ref{repo, 2}
	mustClaim(t, s, muse, a)
	mustClaim(t, s, muse, b)

	ck.advance(25 * time.Minute)
	exp, err := s.Heartbeat(ctx, muse, a, "working", "tests written")
	if err != nil || !exp.Equal(ck.now().Add(30*time.Minute)) {
		t.Fatalf("heartbeat = %v err=%v", exp, err)
	}
	if st.commentCount() != 2 || !strings.Contains(st.ledger(a), "working: tests written") {
		t.Fatalf("heartbeat posted a comment or lost the note: %d %q", st.commentCount(), st.ledger(a))
	}
	if _, err := s.Heartbeat(ctx, codex, a, "", ""); !errors.As(err, new(*ErrNoClaim)) {
		t.Errorf("heartbeat by non-holder err = %v", err)
	}
	// A heartbeat whose ledger write fails leaves the in-memory expiry
	// where the ledger has it.
	ck.advance(time.Minute)
	st.fail["update"] = errors.New("update failed")
	if _, err := s.Heartbeat(ctx, muse, a, "", ""); err == nil {
		t.Fatal("failed heartbeat reported success")
	}
	delete(st.fail, "update")
	if id := s.WhoAmI(muse); len(id.Claims) != 2 || !id.Claims[0].ExpiresAt.Equal(exp) {
		t.Errorf("expiry moved on a failed heartbeat: %+v", id.Claims)
	}
	ck.advance(-time.Minute)

	ck.advance(10 * time.Minute) // a: 25m into a renewed 30m; b: 35m, expired
	reaped, err := s.Reap(ctx)
	if err != nil || !reflect.DeepEqual(reaped, []Ref{b}) {
		t.Fatalf("reap = %v err=%v", reaped, err)
	}
	if want := []string{ApprovedDirectionLabel, HiveLiteActionableLabel, StageActionable}; !reflect.DeepEqual(st.labels(b), want) {
		t.Errorf("reaped labels = %v, want %v", st.labels(b), want)
	}
	if !strings.Contains(st.ledger(b), "(expired)") {
		t.Errorf("reaped ledger = %q", st.ledger(b))
	}
	if !hasLabel(st.labels(a), StageClaimed) || len(s.WhoAmI(muse).Claims) != 1 {
		t.Errorf("heartbeated claim reaped: labels=%v claims=%d", st.labels(a), len(s.WhoAmI(muse).Claims))
	}
	// The reaped issue can be claimed again; a late heartbeat on it is refused.
	if _, err := s.Heartbeat(ctx, muse, b, "", ""); !errors.As(err, new(*ErrNoClaim)) {
		t.Errorf("heartbeat on reaped claim err = %v", err)
	}
	mustClaim(t, s, codex, b)

	// A claim whose issue moved on through another path is just forgotten.
	ck.advance(time.Hour)
	st.issues[a].Labels = []string{StageCoveredByPR}
	if reaped, err := s.Reap(ctx); err != nil || len(reaped) != 1 || reaped[0] != b {
		t.Fatalf("second reap = %v err=%v", reaped, err)
	}
	if len(s.WhoAmI(muse).Claims) != 0 || len(s.WhoAmI(codex).Claims) != 0 {
		t.Error("claims survive their issue moving on")
	}
}

func TestSubmitLinksThePRAndHandsOff(t *testing.T) {
	st := newStore(actionable(1), actionable(2))
	s, _ := newService(st, Options{})
	ctx := context.Background()
	ref := Ref{repo, 1}
	url := "https://github.com/" + repo + "/pull/9"
	st.prs[url] = PullRequest{Repo: repo, Number: 9, URL: url, Title: "fix", Body: "Fixes #1", State: "open", Author: "hanthor"}
	st.prs["https://x/closed"] = PullRequest{Repo: repo, Body: "#1", State: "closed"}
	st.prs["https://x/draft"] = PullRequest{Repo: repo, Body: "#1", State: "open", Draft: true}
	st.prs["https://x/other"] = PullRequest{Repo: "hivecommons/other", Body: "#1", State: "open"}
	st.prs["https://x/noref"] = PullRequest{Repo: repo, Title: "see #10 and PR-1", Body: "https://github.com/x/y/issues/11", State: "open"}

	if _, err := s.Submit(ctx, muse, ref, url, "", ""); !errors.As(err, new(*ErrNoClaim)) {
		t.Fatalf("submit without claim err = %v", err)
	}
	mustClaim(t, s, muse, ref)
	for _, bad := range []string{"git@github.com:o/r", "https://x/closed", "https://x/draft", "https://x/other", "https://x/noref", "https://x/missing"} {
		_, err := s.Submit(ctx, muse, ref, bad, "", "")
		if err == nil {
			t.Errorf("%s accepted", bad)
		}
		if bad != "https://x/missing" && !errors.As(err, new(*ErrPR)) {
			t.Errorf("%s err = %v, want *ErrPR", bad, err)
		}
	}
	if !hasLabel(st.labels(ref), StageClaimed) {
		t.Fatal("a refused submit changed the stage")
	}
	sub, err := s.Submit(ctx, muse, ref, url, "adds the thing", "go test ./pkg/x")
	if err != nil || sub.Stage != StageCoveredByPR || sub.PRURL != url {
		t.Fatalf("submit = %+v err=%v", sub, err)
	}
	if want := []string{ApprovedDirectionLabel, StageCoveredByPR}; !reflect.DeepEqual(st.labels(ref), want) {
		t.Errorf("labels after submit = %v, want %v", st.labels(ref), want)
	}
	ledger := st.ledger(ref)
	if !strings.Contains(ledger, "(submitted)") || !strings.Contains(ledger, url) || !strings.Contains(ledger, "Tests: go test ./pkg/x") {
		t.Errorf("ledger = %q", ledger)
	}
	if _, exp, _ := ParseMarker(ledger); exp.After(t0) {
		t.Error("submitted claim still reads as live")
	}
	if st.commentCount() != 1 || len(s.WhoAmI(muse).Claims) != 0 {
		t.Errorf("comments=%d claims=%d", st.commentCount(), len(s.WhoAmI(muse).Claims))
	}
	if _, err := s.Heartbeat(ctx, muse, ref, "", ""); !errors.As(err, new(*ErrNoClaim)) {
		t.Errorf("heartbeat after submit err = %v", err)
	}
	// Submitting from stage/030 (Hive staged it on seeing the branch) is legal too.
	ref2 := Ref{repo, 2}
	mustClaim(t, s, muse, ref2)
	st.issues[ref2].Labels = append(st.issues[ref2].Labels, StagePRInProgress)
	pr := st.prs[url]
	pr.Body = "Fixes #2"
	st.prs[url] = pr
	if _, err := s.Submit(ctx, muse, ref2, url, "", ""); err != nil {
		t.Fatalf("submit from 030: %v", err)
	}
	if Stage(st.labels(ref2)) != StageCoveredByPR || hasLabel(st.labels(ref2), StagePRInProgress) {
		t.Errorf("labels = %v", st.labels(ref2))
	}
}

func TestBlockedLabelWithholdsTheIssue(t *testing.T) {
	// A blocked verdict's relay parks the issue with the `blocked` label
	// while it stays stage/010-actionable (the block parks the item, not
	// the stage), and the blocked sweep lifts the label only when what the
	// issue waits on settles (hivecommons/hive#29523). The queue must read
	// the label itself, or keep offering — and granting claims on — work
	// no agent can do.
	st := newStore(actionable(1, BlockedLabel), actionable(2))
	s, _ := newService(st, Options{})
	ctx := context.Background()

	if tasks, err := s.ListTasks(ctx, muse, repo, 0); err != nil {
		t.Fatal(err)
	} else if len(tasks) != 1 || tasks[0].Number != 2 {
		t.Fatalf("tasks = %+v, want only #2", tasks)
	}
	var blocked *ErrBlocked
	if _, err := s.Claim(ctx, muse, Ref{repo, 1}, 0); !errors.As(err, &blocked) || blocked.Label != BlockedLabel {
		t.Fatalf("claim on a blocked issue err = %v, want ErrBlocked", err)
	}
	if !IsRefusal(blocked) || blocked.Error() == "" {
		t.Errorf("ErrBlocked is not a readable refusal: %v", blocked)
	}
	if l := st.labels(Ref{repo, 1}); hasLabel(l, ClaimedByLabel) {
		t.Errorf("refused claim labelled: %v", l)
	}
	// The label lifted — the wait settled or a person cleared it — so the
	// issue is claimable again.
	st.issues[Ref{repo, 1}].Labels = []string{StageActionable, ApprovedDirectionLabel, HiveLiteActionableLabel}
	if _, err := s.Claim(ctx, muse, Ref{repo, 1}, 0); err != nil {
		t.Fatalf("claim after the block lifted: %v", err)
	}
}

func TestReleaseAndBlockedRestoreTheQueue(t *testing.T) {
	st := newStore(actionable(1), actionable(2), actionable(3))
	s, _ := newService(st, Options{})
	ctx := context.Background()
	a, b, c := Ref{repo, 1}, Ref{repo, 2}, Ref{repo, 3}
	mustClaim(t, s, muse, a)
	mustClaim(t, s, muse, b)
	mustClaim(t, s, muse, c)

	if err := s.Release(ctx, codex, a, "not mine"); !errors.As(err, new(*ErrNoClaim)) {
		t.Fatalf("release by non-holder err = %v", err)
	}
	if err := s.Release(ctx, muse, a, "picked the wrong one"); err != nil {
		t.Fatal(err)
	}
	if want := []string{ApprovedDirectionLabel, HiveLiteActionableLabel, StageActionable}; !reflect.DeepEqual(st.labels(a), want) {
		t.Errorf("released labels = %v, want %v", st.labels(a), want)
	}
	if !strings.Contains(st.ledger(a), "(released)") || !strings.Contains(st.ledger(a), "picked the wrong one") {
		t.Errorf("released ledger = %q", st.ledger(a))
	}
	// Released work can be claimed by the next agent.
	mustClaim(t, s, codex, a)

	if err := s.ReportBlocked(ctx, muse, b, "tired", false, ""); !errors.Is(err, ErrBadReason) {
		t.Fatalf("bad reason err = %v", err)
	}
	if err := s.ReportBlocked(ctx, muse, b, ReasonNeedsDecision, true, "two designs fit"); err != nil {
		t.Fatal(err)
	}
	if want := []string{ApprovedDirectionLabel, NeedsHumanLabel, StageNeedsDecision}; !reflect.DeepEqual(st.labels(b), want) {
		t.Errorf("parked labels = %v, want %v", st.labels(b), want)
	}
	if hasLabel(st.labels(b), "stage/090-needs-human") {
		t.Errorf("parked on the retired PR stage: %v", st.labels(b))
	}
	if !strings.Contains(st.ledger(b), "needs-decision: two designs fit") {
		t.Errorf("parked ledger = %q", st.ledger(b))
	}
	if _, err := s.Claim(ctx, codex, b, 0); !errors.As(err, new(*ErrHeld)) {
		t.Errorf("parked issue claim err = %v", err)
	}

	if err := s.ReportBlocked(ctx, muse, c, ReasonInfra, false, "runner lost"); err != nil {
		t.Fatal(err)
	}
	if Stage(st.labels(c)) != StageActionable || !hasLabel(st.labels(c), HiveLiteActionableLabel) {
		t.Errorf("blocked-not-human labels = %v", st.labels(c))
	}
	id := s.WhoAmI(codex)
	if id.EffectiveClaimCap != 1 || len(id.Claims) != 1 || id.Claims[0].Ref != a || id.TTL != "30m0s" {
		t.Errorf("whoami = %+v", id)
	}
	// Hive staged the issue to 030 on seeing a branch; a release from there
	// is the documented "PR request failed / start mark lapsed" edge.
	st.issues[a].Labels = append(st.issues[a].Labels, StagePRInProgress)
	if err := s.Release(ctx, codex, a, "branch abandoned"); err != nil {
		t.Fatalf("release from 030: %v", err)
	}
	if Stage(st.labels(a)) != StageActionable || hasLabel(st.labels(a), ClaimedByLabel) {
		t.Errorf("labels after release from 030 = %v", st.labels(a))
	}
}

func TestClaimSurvivesAWriterRestart(t *testing.T) {
	st := newStore(actionable(1))
	s1, ck := newService(st, Options{})
	ref := Ref{repo, 1}
	c1 := mustClaim(t, s1, muse, ref)
	// A racer that lost and withdrew left a newer, ended marker beside ours.
	st.issues[ref].Comments = append(st.issues[ref].Comments, Comment{ID: 900, Author: relayLogin, Body: ledgerBody("loser/agent", t0, t0, statusReleased, "lost the claim race to `hanthor/muse`")})

	// A new writer over the same GitHub state: the ledger is the memory.
	s2 := New(st, Options{Now: ck.now, LedgerAuthor: relayLogin})
	ck.advance(5 * time.Minute)
	c2, err := s2.Claim(context.Background(), muse, ref, 0)
	if err != nil || c2.LedgerID != c1.LedgerID || !c2.ExpiresAt.Equal(c1.ExpiresAt) || st.commentCount() != 1 {
		t.Fatalf("rebuilt claim = %+v err=%v comments=%d", c2, err, st.commentCount())
	}
	if _, err := s2.Claim(context.Background(), codex, ref, 0); !errors.As(err, new(*ErrClaimed)) {
		t.Errorf("claim against a live marker after restart err = %v", err)
	}
	if exp, err := s2.Heartbeat(context.Background(), muse, ref, "", ""); err != nil || !exp.After(c1.ExpiresAt) {
		t.Fatalf("heartbeat after restart = %v err=%v", exp, err)
	}
	s3 := New(st, Options{Now: ck.now, LedgerAuthor: relayLogin})
	if err := s3.Release(context.Background(), muse, ref, "done elsewhere"); err != nil {
		t.Fatal(err)
	}
	// A rebuilt claim does not know it removed hive-lite/actionable, so it
	// leaves that label alone.
	if hasLabel(st.labels(ref), HiveLiteActionableLabel) || Stage(st.labels(ref)) != StageActionable {
		t.Errorf("labels after restart release = %v", st.labels(ref))
	}
}

func TestExpiredClaimIsReclaimableAfterRestart(t *testing.T) {
	st := newStore(actionable(1), actionable(2), actionable(3))
	s1, ck := newService(st, Options{})
	ctx := context.Background()
	a, b := Ref{repo, 1}, Ref{repo, 2}
	mustClaim(t, s1, muse, a)
	mustClaim(t, s1, muse, b)

	// The writer that held the claims is gone; a new one knows nothing.
	s2 := New(st, Options{Now: ck.now, LedgerAuthor: relayLogin})
	ck.advance(5 * time.Minute)
	tasks, err := s2.ListTasks(ctx, codex, repo, 0)
	if err != nil || len(tasks) != 1 || tasks[0].Number != 3 {
		t.Fatalf("tasks while the claims are live = %+v err=%v", tasks, err)
	}
	if _, err := s2.Claim(ctx, codex, a, 0); !errors.As(err, new(*ErrClaimed)) {
		t.Fatalf("claim on a live claim after restart err = %v", err)
	}

	ck.advance(DefaultTTL) // both claims lapsed with nobody to reap them
	tasks, err = s2.ListTasks(ctx, codex, repo, 0)
	var nums []int
	for _, task := range tasks {
		nums = append(nums, task.Number)
	}
	if err != nil || !reflect.DeepEqual(nums, []int{3, 1, 2}) {
		t.Fatalf("tasks after expiry = %v err=%v", nums, err)
	}
	// Claiming one expires the old claim on the ledger and takes it.
	claim, err := s2.Claim(ctx, codex, a, 0)
	if err != nil || claim.Agent != codex.ID || claim.LedgerID == 0 {
		t.Fatalf("claim of an expired claim = %+v err=%v", claim, err)
	}
	if want := []string{ApprovedDirectionLabel, ClaimedByLabel, StageClaimed}; !reflect.DeepEqual(st.labels(a), want) {
		t.Errorf("labels after reclaim = %v, want %v", st.labels(a), want)
	}
	is, _ := st.Issue(ctx, a)
	if len(is.Comments) != 2 || !strings.Contains(is.Comments[0].Body, "(expired)") || !strings.Contains(is.Comments[0].Body, muse.ID) {
		t.Errorf("old ledger after reclaim = %q", is.Comments[0].Body)
	}
	if who, id, ok := holder(is, DefaultTTL, relayLogin, ck.now()); !ok || who != codex.ID || id != claim.LedgerID {
		t.Errorf("holder after reclaim = %q %d %v", who, id, ok)
	}
	if ev := s2.Events(); len(ev) != 2 || ev[0].Action != "expired" || ev[0].Agent != muse.ID || ev[1].Action != "claim" {
		t.Errorf("events = %+v", ev)
	}
	// ReapRepo sweeps the rest back to the queue without a claim.
	reaped, err := s2.ReapRepo(ctx, repo)
	if err != nil || !reflect.DeepEqual(reaped, []Ref{b}) {
		t.Fatalf("reap repo = %v err=%v", reaped, err)
	}
	if want := []string{ApprovedDirectionLabel, StageActionable}; !reflect.DeepEqual(st.labels(b), want) {
		t.Errorf("labels after repo reap = %v, want %v", st.labels(b), want)
	}
	if !strings.Contains(st.ledger(b), "(expired)") {
		t.Errorf("ledger after repo reap = %q", st.ledger(b))
	}
	if reaped, err := s2.ReapRepo(ctx, repo); err != nil || len(reaped) != 0 {
		t.Errorf("second repo reap = %v err=%v", reaped, err)
	}
	// A hive claim on a 020 issue is not stale, whatever the external label says.
	hive := actionable(4, StageClaimed, ClaimedByLabel)
	hive.Comments = []Comment{{ID: 1, Author: relayLogin, Body: issueclaim.CommentBody("kellyaa", ck.now(), ck.now().Add(time.Hour))}}
	st.issues[hive.Ref] = &hive
	if _, err := s2.Claim(ctx, codex, hive.Ref, 0); !errors.As(err, new(*ErrClaimed)) {
		t.Errorf("claim over a hive claim err = %v", err)
	}
}

func TestStoreErrorsSurface(t *testing.T) {
	ctx := context.Background()
	ref := Ref{repo, 1}
	for _, step := range []string{"issue", "add", "remove", "create"} {
		st := newStore(actionable(1))
		s, _ := newService(st, Options{})
		st.fail[step] = errors.New(step + " failed")
		if _, err := s.Claim(ctx, muse, ref, 0); err == nil || !strings.Contains(err.Error(), step+" failed") {
			t.Errorf("claim with %s failing: err = %v", step, err)
		}
	}
	for _, step := range []string{"issue", "add", "update"} {
		st := newStore(actionable(1))
		s, _ := newService(st, Options{})
		mustClaim(t, s, muse, ref)
		st.fail[step] = errors.New(step + " failed")
		if err := s.Release(ctx, muse, ref, ""); err == nil || !strings.Contains(err.Error(), step+" failed") {
			t.Errorf("release with %s failing: err = %v", step, err)
		}
		if _, err := s.Heartbeat(ctx, muse, ref, "", ""); step != "add" && err == nil {
			t.Errorf("heartbeat with %s failing succeeded", step)
		}
	}
	for _, step := range []string{"issue", "remove", "update"} {
		st := newStore(actionable(1))
		s, ck := newService(st, Options{})
		mustClaim(t, s, muse, ref)
		ck.advance(time.Hour)
		st.fail[step] = errors.New(step + " failed")
		reaped, err := s.Reap(ctx)
		if err == nil || !strings.Contains(err.Error(), step+" failed") {
			t.Errorf("reap with %s failing: err = %v", step, err)
		}
		// A ledger write failure still reopens the issue; a label failure
		// keeps the claim for the next sweep.
		if (step == "update") != (len(reaped) == 1) {
			t.Errorf("reap with %s failing reopened %v", step, reaped)
		}
	}
	// A release whose labels landed but whose ledger write failed is
	// retryable: the issue is already at 010, which is not an illegal edge.
	{
		st := newStore(actionable(1))
		s, _ := newService(st, Options{})
		mustClaim(t, s, muse, ref)
		st.fail["update"] = errors.New("update failed")
		if err := s.Release(ctx, muse, ref, ""); err == nil {
			t.Fatal("release with a failing ledger write succeeded")
		}
		delete(st.fail, "update")
		if Stage(st.labels(ref)) != StageActionable {
			t.Fatalf("labels after the partial release = %v", st.labels(ref))
		}
		if err := s.Release(ctx, muse, ref, "retry"); err != nil {
			t.Fatalf("release retry: %v", err)
		}
		if !strings.Contains(st.ledger(ref), "(released)") || len(s.WhoAmI(muse).Claims) != 0 {
			t.Errorf("retry left ledger %q claims %+v", st.ledger(ref), s.WhoAmI(muse).Claims)
		}
	}
	// An illegal move surfaces through end as the state machine's error.
	st := newStore(actionable(2))
	s, _ := newService(st, Options{})
	mustClaim(t, s, muse, Ref{repo, 2})
	st.issues[Ref{repo, 2}].Labels = []string{StageMergeQueue, ClaimedByLabel}
	if err := s.Release(ctx, muse, Ref{repo, 2}, ""); !errors.As(err, new(*ErrIllegalTransition)) {
		t.Errorf("release from 100 err = %v", err)
	}
}

func TestReapLeavesAReclaimedIssueAlone(t *testing.T) {
	st := newStore(actionable(1), actionable(2))
	s1, ck := newService(st, Options{})
	ctx := context.Background()
	a, b := Ref{repo, 1}, Ref{repo, 2}
	mustClaim(t, s1, muse, a)
	mustClaim(t, s1, muse, b)
	ck.advance(DefaultTTL + time.Minute)

	// A second writer re-claims the lapsed issue a for another agent, and
	// renews muse's claim on b; s1 still remembers both claims as its own.
	s2 := New(st, Options{Now: ck.now, LedgerAuthor: relayLogin})
	won, err := s2.Claim(ctx, codex, a, 0)
	if err != nil {
		t.Fatalf("re-claim through another writer: %v", err)
	}
	st.issues[b].Comments[0].Body = ledgerBody(muse.ID, ck.now(), ck.now().Add(DefaultTTL), statusHeartbeat, "")

	reaped, err := s1.Reap(ctx)
	if err != nil || len(reaped) != 0 {
		t.Fatalf("reap = %v err=%v, want nothing reopened", reaped, err)
	}
	if Stage(st.labels(a)) != StageClaimed || !hasLabel(st.labels(a), ClaimedByLabel) {
		t.Errorf("re-claimed issue reopened: %v", st.labels(a))
	}
	is, _ := st.Issue(ctx, a)
	if who, id, ok := holder(is, DefaultTTL, relayLogin, ck.now()); !ok || who != codex.ID || id != won.LedgerID {
		t.Errorf("holder after reap = %q %d %v", who, id, ok)
	}
	if Stage(st.labels(b)) != StageClaimed {
		t.Errorf("renewed claim reopened: %v", st.labels(b))
	}
	if claims := s1.WhoAmI(muse).Claims; len(claims) != 1 || claims[0].Ref != b {
		t.Errorf("s1 claims after reap = %+v, want only the renewed one", claims)
	}
	if _, err := s2.Heartbeat(ctx, codex, a, "", ""); err != nil {
		t.Errorf("the re-claim's holder lost its claim: %v", err)
	}
}

func TestLapsedHumanClaimIsNotStale(t *testing.T) {
	// A person's /claim at 020 wears the same claimed-by-human label; once
	// it lapses it is the hive's reconciler's to clear, not this package's.
	human := actionable(1, StageClaimed, ClaimedByLabel)
	human.Comments = []Comment{
		{ID: 1, Body: ledgerBody(muse.ID, t0.Add(-2*time.Hour), t0.Add(-2*time.Hour), statusReleased, "")},
		{ID: 2, Author: relayLogin, Body: issueclaim.CommentBody("kellyaa", t0.Add(-3*time.Hour), t0.Add(-time.Hour))},
	}
	st := newStore(human)
	s, _ := newService(st, Options{})
	if _, ok := staleClaim(human, DefaultTTL, relayLogin, t0); ok {
		t.Fatal("lapsed human claim read as a stale contributor claim")
	}
	if tasks, err := s.ListTasks(context.Background(), muse, repo, 0); err != nil || len(tasks) != 0 {
		t.Errorf("tasks = %+v err=%v", tasks, err)
	}
	if reaped, err := s.ReapRepo(context.Background(), repo); err != nil || len(reaped) != 0 {
		t.Errorf("reap repo = %v err=%v", reaped, err)
	}
}

// A forged hive:claim from another account must not stop a lapsed
// contributor claim from being recovered as stale.
func TestForgedHiveClaimDoesNotPinStaleClaim(t *testing.T) {
	is := actionable(1, StageClaimed, ClaimedByLabel)
	is.Comments = []Comment{
		{ID: 1, Author: relayLogin, Body: ledgerBody(muse.ID, t0.Add(-2*time.Hour), t0.Add(-time.Hour), statusClaimed, "")},
		{ID: 2, Author: "mallory", Body: issueclaim.CommentBody("x", t0, t0.Add(4000*time.Hour))},
	}
	if _, ok := staleClaim(is, DefaultTTL, relayLogin, t0); !ok {
		t.Fatal("a forged hive:claim pinned a lapsed contributor claim")
	}
}

// A claimed issue must reference its own issue: another repository's issue
// with the same number must not satisfy the must-reference-the-issue rule.
func TestSubmitRefusesAnotherReposIssueLink(t *testing.T) {
	st := newStore(actionable(1))
	s, _ := newService(st, Options{})
	ctx := context.Background()
	ref := Ref{repo, 1}
	url := "https://github.com/" + repo + "/pull/12"
	st.prs[url] = PullRequest{Repo: repo, Number: 12, URL: url, Title: "fix", Body: "Fixes hivecommons/other#1", State: "open"}
	mustClaim(t, s, muse, ref)
	if _, err := s.Submit(ctx, muse, ref, url, "", ""); !errors.As(err, new(*ErrPR)) {
		t.Fatalf("another repository's issue link accepted: %v", err)
	}
	if !hasLabel(st.labels(ref), StageClaimed) {
		t.Fatal("a refused submit changed the stage")
	}
	st.prs[url] = PullRequest{Repo: repo, Number: 12, URL: url, Title: "fix", Body: "Fixes https://github.com/" + repo + "/issues/1", State: "open"}
	if _, err := s.Submit(ctx, muse, ref, url, "", ""); err != nil {
		t.Fatalf("own issue URL refused: %v", err)
	}
}

// The PR URL in everything the hive writes back is the canonical URL GitHub
// served, not the agent's raw string: ParsePullRequestURL checks scheme, user,
// host and path only, so a query or fragment in the raw URL could otherwise
// carry an @mention into the ledger comment the hive's App posts.
func TestSubmitWritesTheCanonicalPRURL(t *testing.T) {
	st := newStore(actionable(1))
	s, _ := newService(st, Options{})
	ctx := context.Background()
	ref := Ref{repo, 1}
	canonical := "https://github.com/" + repo + "/pull/9"
	raw := canonical + "?x= @myorg/oncall#mention"
	st.prs[raw] = PullRequest{Repo: repo, Number: 9, URL: canonical, Title: "fix", Body: "Fixes #1", State: "open", Author: "hanthor"}
	mustClaim(t, s, muse, ref)
	sub, err := s.Submit(ctx, muse, ref, raw, "", "")
	if err != nil {
		t.Fatalf("submit err = %v", err)
	}
	if sub.PRURL != canonical {
		t.Errorf("submission PR URL = %q, want the canonical %q", sub.PRURL, canonical)
	}
	ledger := st.ledger(ref)
	if !strings.Contains(ledger, canonical) {
		t.Errorf("ledger = %q, want the canonical PR URL in it", ledger)
	}
	if strings.Contains(ledger, "@myorg") || strings.Contains(ledger, "?x=") || strings.Contains(ledger, "#mention") {
		t.Errorf("ledger = %q carries the agent's raw PR URL", ledger)
	}
}

// The hive's App posts the ledger comment, so no text an agent supplies may
// notify anyone from it: not a claim note, and not a submit's summary or tests.
func TestLedgerDefusesAgentMentions(t *testing.T) {
	for _, status := range []ledgerStatus{statusClaimed, statusHeartbeat, statusBlocked, statusReleased} {
		body := ledgerBody("a/b", t0, t0.Add(time.Hour), status, "ask @myorg/oncall, or `@kellyaa`")
		if strings.Contains(body, "@") || !strings.Contains(body, "myorg") || !strings.Contains(body, "kellyaa") {
			t.Errorf("%s ledger = %q, want the names kept and no mention", status, body)
		}
	}

	// Three backticks closed on the same line are an inline span, not a
	// fence, so the mention after them is live.
	if body := ledgerBody("a/b", t0, t0.Add(time.Hour), statusBlocked, "``` x ``` @myorg/oncall"); strings.Contains(body, "@") || !strings.Contains(body, "myorg") {
		t.Errorf("ledger = %q, want no mention after an inline span", body)
	}
	// Defusing the first mention of a chain must not expose the next.
	if body := ledgerBody("a/b", t0, t0.Add(time.Hour), statusBlocked, "ask @a@b@victim"); strings.Contains(body, "@") || !strings.Contains(body, "victim") {
		t.Errorf("ledger = %q, want no mention left of a chain", body)
	}

	st := newStore(actionable(1))
	s, _ := newService(st, Options{})
	ref := Ref{repo, 1}
	prURL := "https://github.com/" + repo + "/pull/9"
	st.prs[prURL] = PullRequest{Repo: repo, Number: 9, URL: prURL, Title: "fix", Body: "Fixes #1", State: "open", Author: "hanthor"}
	mustClaim(t, s, muse, ref)
	if _, err := s.Submit(context.Background(), muse, ref, prURL, "cc @myorg/oncall", "run by @kellyaa"); err != nil {
		t.Fatalf("submit err = %v", err)
	}
	ledger := st.ledger(ref)
	if strings.Contains(ledger, "@") || !strings.Contains(ledger, "myorg") || !strings.Contains(ledger, "kellyaa") {
		t.Errorf("ledger = %q, want the names kept and no mention", ledger)
	}
}

// A claim is ordered against a person's by the marker's own start instant, not
// by comment position: the hive edits one long-lived ledger comment in place,
// so a person claiming mid-hold keeps an older index than the agent's ledger.
func TestHolderRanksClaimsByStartNotCommentPosition(t *testing.T) {
	person := issueclaim.CommentBody("kellyaa", t0.Add(time.Minute), t0.Add(time.Hour))
	is := Issue{Comments: []Comment{
		{ID: 1, Author: relayLogin, Body: person},
		{ID: 2, Author: relayLogin, Body: ledgerBody("x/y", t0, t0.Add(10*time.Minute), statusClaimed, "")},
	}}
	if who, _, ok := holder(is, time.Hour, relayLogin, t0.Add(2*time.Minute)); !ok || who != "kellyaa" {
		t.Fatalf("holder = %q %v, want the person's newer claim", who, ok)
	}
}

// A contributor marker is honoured only in the relay's own comment: anyone
// who can comment must not be able to hold an issue or move its stage labels.
func TestContributorMarkerIsBoundToTheRelayAuthor(t *testing.T) {
	body := ledgerBody("x/y", t0, t0.Add(time.Hour), statusClaimed, "")
	forged := Issue{Comments: []Comment{{ID: 1, Author: "mallory", Body: body}}}
	if who, _, ok := holder(forged, DefaultTTL, relayLogin, t0.Add(time.Minute)); ok {
		t.Fatalf("holder read a marker from mallory as %q", who)
	}
	owned := Issue{Comments: []Comment{{ID: 1, Author: relayLogin, Body: body}}}
	if who, _, ok := holder(owned, DefaultTTL, relayLogin, t0.Add(time.Minute)); !ok || who != "x/y" {
		t.Fatalf("holder ignored the relay's own marker: %q %v", who, ok)
	}
}

// A far-future expiry on the marker is clamped to the record's own start plus
// the TTL, so a single marker cannot park an issue past the claim lifetime.
func TestContributorExpiryIsClampedToTheRecordTTL(t *testing.T) {
	is := Issue{Comments: []Comment{{ID: 1, Author: relayLogin, Body: ledgerBody("x/y", t0, t0.Add(100*time.Hour), statusClaimed, "")}}}
	if who, _, ok := holder(is, DefaultTTL, relayLogin, t0.Add(DefaultTTL-time.Minute)); !ok || who != "x/y" {
		t.Fatalf("claim not live inside the TTL: %q %v", who, ok)
	}
	if who, _, ok := holder(is, DefaultTTL, relayLogin, t0.Add(DefaultTTL+time.Minute)); ok {
		t.Fatalf("a far-future expiry still held after the TTL as %q", who)
	}
}

// A forged contributor marker must not mask a real claim: only the relay's
// own ledger comment is excluded from the hive's claim bodies.
func TestForgedMarkerDoesNotMaskAHiveClaim(t *testing.T) {
	forged := Comment{ID: 2, Author: "mallory", Body: ledgerBody("mallory/x", t0, t0.Add(time.Hour), statusClaimed, "")}
	is := Issue{Comments: []Comment{
		{ID: 1, Author: relayLogin, Body: issueclaim.CommentBody("kellyaa", t0, t0.Add(time.Hour))},
		forged,
	}}
	if who, _, ok := holder(is, time.Hour, relayLogin, t0.Add(time.Minute)); !ok || who != "kellyaa" {
		t.Fatalf("holder = %q %v, want the person's claim", who, ok)
	}
}

// A contributor marker forged by another account must not make a claim lose
// its race: only the relay's own ledger comments count.
func TestClaimIgnoresForgedMarkerInRaceCheck(t *testing.T) {
	st := newStore(actionable(1))
	s, _ := newService(st, Options{})
	ref := Ref{repo, 1}
	st.beforeReread = func(ref Ref) {
		st.mu.Lock()
		defer st.mu.Unlock()
		is := st.issues[ref]
		forged := Comment{ID: 51, Author: "mallory", Body: ledgerBody("evil/agent", t0, t0.Add(20*time.Minute), statusClaimed, "")}
		is.Comments = append([]Comment{forged}, is.Comments...)
	}
	if _, err := s.Claim(context.Background(), muse, ref, 0); err != nil {
		t.Fatalf("claim blocked by a forged marker: %v", err)
	}
}

// A bare hive:claim marker from any other account is a forgery: it must
// neither hold an issue nor displace the relay's live claim.
func TestForgedBareHiveClaimIsIgnored(t *testing.T) {
	forgedBody := issueclaim.CommentBody("evil/x", t0.Add(time.Hour), t0.Add(4000*time.Hour))
	forged := Comment{ID: 5, Author: "mallory", Body: forgedBody}
	free := Issue{Body: forgedBody, Comments: []Comment{forged}}
	if who, _, ok := holder(free, DefaultTTL, relayLogin, t0.Add(2*time.Hour)); ok {
		t.Fatalf("forged hive:claim held an issue as %q", who)
	}
	held := Issue{Comments: []Comment{
		{ID: 1, Author: relayLogin, Body: ledgerBody("x/y", t0, t0.Add(10*time.Minute), statusClaimed, "")},
		forged,
	}}
	if who, id, ok := holder(held, DefaultTTL, relayLogin, t0.Add(time.Minute)); !ok || who != "x/y" || id != 1 {
		t.Fatalf("forged hive:claim displaced the relay's claim: %q %d %v", who, id, ok)
	}
}

// A long claim request is clamped to the service TTL, so the returned expiry
// and the marker's liveness agree.
func TestClaimTTLAgreesWithHolderClamp(t *testing.T) {
	st := newStore(actionable(1))
	s, _ := newService(st, Options{})
	ref := Ref{repo, 1}
	c, err := s.Claim(context.Background(), muse, ref, MaxTTL)
	if err != nil {
		t.Fatal(err)
	}
	is, _ := st.Issue(context.Background(), ref)
	if who, _, ok := holder(is, s.opts.TTL, relayLogin, c.ExpiresAt.Add(-time.Second)); !ok || who != muse.ID {
		t.Fatalf("claim dead before its returned expiry %v: %q %v", c.ExpiresAt, who, ok)
	}
}
