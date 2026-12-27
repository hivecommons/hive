package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/issueclaim"
)

// breakdownServer is a relay mock whose parent o/r#1482 reports subIssues
// from GET .../sub_issues, and which counts issue creates and sub-issue
// links (hivecommons/hive#21062).
type breakdownServer struct {
	mu        sync.Mutex
	subIssues []subIssueRef
	creates   int
	links     int
}

func newBreakdownServer(t *testing.T, subIssues []subIssueRef) (*breakdownServer, *httptest.Server) {
	t.Helper()
	s := &breakdownServer{subIssues: subIssues}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/1482":
			_, _ = io.WriteString(w, `{"number":1482,"state":"open","labels":[],"assignees":[],"comments":0}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/1482/comments":
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/1482/sub_issues":
			_ = json.NewEncoder(w).Encode(s.subIssues)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sub_issues"):
			s.links++
			_, _ = io.WriteString(w, `{"id":1}`)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/labels/"):
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues"):
			s.creates++
			_, _ = io.WriteString(w, `{"id":990099,"number":1502,"html_url":"https://github.example/o/r/issues/1502"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return s, srv
}

// fileBreakdownChild runs one child request for parent o/r#1482 through the
// relay and returns the result.
func fileBreakdownChild(t *testing.T, srvURL string) (string, IssueResponse) {
	t.Helper()
	return fileBreakdownChildAs(t, issueTestClient(t, srvURL), "scanner")
}

// fileBreakdownChildAs runs one child request from agent for parent
// o/r#1482 through c and returns the result.
func fileBreakdownChildAs(t *testing.T, c *Client, agent string) (string, IssueResponse) {
	t.Helper()
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[" + agent + "] Local HTTPS quote fixtures with a test CA", Agent: agent, Parent: 1482,
		Body: "Part of #1482\n\nServe the quote fixtures over HTTPS with a throwaway CA.",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())
	return reqPath, readIssueResult(t, reqPath)
}

// relayChild is a sub-issue the relay filed under o/r#1482 at created.
func relayChild(n int, state string, created time.Time) subIssueRef {
	return subIssueRef{Number: n, State: state, CreatedAt: created, Body: "Part of #1482\n\n" + ParentMarker(1482)}
}

// The reported case: four children from a breakdown seven hours ago are
// still open (two with PRs), and a later session files a second breakdown
// of the same parent. The relay must refuse it and name the open children.
func TestIssueRequestWatcher_RepeatBreakdownRefused(t *testing.T) {
	earlier := time.Now().Add(-7 * time.Hour)
	fake, srv := newBreakdownServer(t, []subIssueRef{
		relayChild(1495, "open", earlier),
		relayChild(1496, "open", earlier.Add(time.Minute)),
		relayChild(1497, "open", earlier.Add(2*time.Minute)),
		relayChild(1498, "open", earlier.Add(3*time.Minute)),
	})

	reqPath, resp := fileBreakdownChild(t, srv.URL)

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.creates != 0 || fake.links != 0 {
		t.Fatalf("a second breakdown was filed: creates=%d links=%d", fake.creates, fake.links)
	}
	if resp.OK || !strings.Contains(resp.Error, "#1495, #1496, #1497, #1498") || !strings.Contains(resp.Error, "o/r#1482") {
		t.Fatalf("result must refuse and name the open children: %+v", resp)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Fatalf("a refused repeat breakdown is terminal; request file should be consumed: %v", err)
	}
}

// Children of the breakdown in progress are filed minutes apart by one
// session: the next child of that same breakdown must still go through.
func TestIssueRequestWatcher_SameBreakdownContinues(t *testing.T) {
	recent := time.Now().Add(-5 * time.Minute)
	fake, srv := newBreakdownServer(t, []subIssueRef{
		relayChild(1495, "open", recent),
		relayChild(1496, "open", recent.Add(time.Minute)),
	})

	c := issueTestClient(t, srv.URL)
	c.SetIssueClaimLedger(claimedByAgent("scanner"))
	_, resp := fileBreakdownChildAs(t, c, "scanner")

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !resp.OK || fake.creates != 1 || fake.links != 1 {
		t.Fatalf("next child of the current breakdown must be filed and linked: resp=%+v creates=%d links=%d", resp, fake.creates, fake.links)
	}
}

// Only an earlier breakdown with OPEN relay-filed children blocks: a parent
// whose earlier children all closed, or whose only open sub-issue a person
// linked by hand, may be broken down.
func TestIssueRequestWatcher_BreakdownAllowedWithoutOpenRelayChildren(t *testing.T) {
	earlier := time.Now().Add(-7 * time.Hour)
	for name, subs := range map[string][]subIssueRef{
		"earlier children closed": {relayChild(1495, "closed", earlier), relayChild(1496, "closed", earlier)},
		"person-linked sub-issue": {{Number: 1400, State: "open", CreatedAt: earlier, Body: "tracked by hand"}},
		"no sub-issues":           {},
	} {
		t.Run(name, func(t *testing.T) {
			fake, srv := newBreakdownServer(t, subs)
			c := issueTestClient(t, srv.URL)
			c.SetIssueClaimLedger(claimedByAgent("scanner"))
			_, resp := fileBreakdownChildAs(t, c, "scanner")
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if !resp.OK || fake.creates != 1 {
				t.Fatalf("child must be filed: resp=%+v creates=%d", resp, fake.creates)
			}
		})
	}
}

func TestEarlierBreakdownChildren(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 30, 0, 0, time.UTC)
	earlier := now.Add(-7 * time.Hour)
	tests := []struct {
		name   string
		refs   []subIssueRef
		ledger map[string]SplitParent
		want   []ChildRef
	}{
		{
			// The marker can be edited out of a body; the ledger the relay
			// wrote after linking still names the child.
			name:   "ledger-recorded child without marker",
			refs:   []subIssueRef{{Number: 1495, State: "open", CreatedAt: earlier}},
			ledger: map[string]SplitParent{"o/r#1495": {Parent: 1482}},
			want:   []ChildRef{{Number: 1495}},
		},
		{
			name:   "ledger entry for another parent does not count",
			refs:   []subIssueRef{{Number: 1495, State: "open", CreatedAt: earlier}},
			ledger: map[string]SplitParent{"o/r#1495": {Parent: 1}},
		},
		{
			// A cross-repo child (hivecommons/hive#18680) carries the full
			// marker form and is named in full.
			name: "cross-repo child",
			refs: []subIssueRef{{Number: 7, State: "open", CreatedAt: earlier, RepositoryURL: "https://api.github.com/repos/o/companion", Body: ParentMarkerFor("o/r", 1482)}},
			want: []ChildRef{{Repo: "o/companion", Number: 7}},
		},
		{
			// A bare marker in another repo names that repo's #1482.
			name: "bare marker in another repo",
			refs: []subIssueRef{{Number: 7, State: "open", CreatedAt: earlier, RepositoryURL: "https://api.github.com/repos/o/companion", Body: ParentMarker(1482)}},
		},
		{
			// The newest open child decides: one filed a minute ago means
			// the breakdown is still being filed.
			name: "newest open child inside the window",
			refs: []subIssueRef{relayChild(1495, "open", earlier), relayChild(1496, "open", now.Add(-time.Minute))},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := earlierBreakdownChildren(tt.refs, tt.ledger, "o/r", 1482, "scanner", now).Open
			if len(got) != len(tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("got %+v, want %+v", got, tt.want)
				}
			}
		})
	}
}

// agentChild is a sub-issue agent filed through the relay under o/r#1482 at
// created: the parent marker and the agent's attribution trailer, as the
// relay writes them.
func agentChild(n int, agent string, created time.Time) subIssueRef {
	body := AppendTrailer("Part of #1482\n\n"+ParentMarker(1482), InvocationMeta{Agent: agent, Backend: "claude"})
	return subIssueRef{Number: n, State: "open", CreatedAt: created, Body: body}
}

// The reported case (hivecommons/hive#22614): scanner-2 is breaking o/r#1482
// down and has filed its first child a minute ago. scanner's first child for
// the same parent falls inside the batch window, but it is not part of
// scanner-2's breakdown: it is refused, naming scanner-2 and its open child,
// and audited naming both agents. scanner-2's next child still goes through.
func TestIssueRequestWatcher_ConcurrentBreakdownBySecondAgentRefused(t *testing.T) {
	first := time.Now().Add(-time.Minute)
	fake, srv := newBreakdownServer(t, []subIssueRef{agentChild(1495, "scanner-2", first)})

	c := issueTestClient(t, srv.URL)
	recs := captureAudit(c)
	_, resp := fileBreakdownChildAs(t, c, "scanner")

	fake.mu.Lock()
	creates := fake.creates
	fake.mu.Unlock()
	if creates != 0 {
		t.Fatalf("a second agent's concurrent breakdown was filed: creates=%d", creates)
	}
	if resp.OK || !strings.Contains(resp.Error, "scanner-2") || !strings.Contains(resp.Error, "#1495") {
		t.Fatalf("result must refuse and name the other agent and its open child: %+v", resp)
	}
	rec, ok := findAudit(*recs, AuditActionAgentIssueRepeatBreakdownRefused)
	if !ok {
		t.Fatalf("refusal not audited: %+v", *recs)
	}
	if !strings.Contains(rec.Detail, "holder=scanner-2") || !strings.Contains(rec.Detail, "requesting_agent=scanner") {
		t.Fatalf("audit must name both agents: %q", rec.Detail)
	}

	_, resp = fileBreakdownChildAs(t, issueTestClient(t, srv.URL), "scanner-2")
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !resp.OK || fake.creates != 1 {
		t.Fatalf("the first agent's next child must be filed: resp=%+v creates=%d", resp, fake.creates)
	}
}

// A parent another agent has claimed is not broken down by an agent with no
// children of its own under it; the claim holder itself may break it down.
func TestIssueRequestWatcher_BreakdownOfParentClaimedByAnotherAgentRefused(t *testing.T) {
	now := time.Now()
	ledger := func(repo string, number int) (issueclaim.Claim, bool) {
		if number != 1482 {
			return issueclaim.Claim{}, false
		}
		return issueclaim.Claim{Identity: "scanner", Kind: "agent", StartedAt: now, ExpiresAt: now.Add(time.Hour)}, true
	}
	fake, srv := newBreakdownServer(t, nil)

	c := issueTestClient(t, srv.URL)
	c.SetIssueClaimLedger(ledger)
	recs := captureAudit(c)
	_, resp := fileBreakdownChildAs(t, c, "scanner-2")
	if resp.OK || !strings.Contains(resp.Error, "claimed by scanner") {
		t.Fatalf("a child for a parent another agent claimed must be refused: %+v", resp)
	}
	rec, ok := findAudit(*recs, AuditActionAgentIssueRepeatBreakdownRefused)
	if !ok || !strings.Contains(rec.Detail, "reason=parent_claimed") || !strings.Contains(rec.Detail, "holder=scanner") {
		t.Fatalf("claim refusal must be audited naming the holder: %+v", *recs)
	}

	c = issueTestClient(t, srv.URL)
	c.SetIssueClaimLedger(ledger)
	_, resp = fileBreakdownChildAs(t, c, "scanner")
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !resp.OK || fake.creates != 1 {
		t.Fatalf("the claim holder's own child must be filed: resp=%+v creates=%d", resp, fake.creates)
	}
}

func TestEarlierBreakdownChildren_PerAgentBatch(t *testing.T) {
	now := time.Date(2026, 12, 9, 16, 13, 0, 0, time.UTC)
	tests := []struct {
		name       string
		refs       []subIssueRef
		ledger     map[string]SplitParent
		agent      string
		wantOpen   int
		wantHolder string
		wantOwn    bool
	}{
		{
			name:       "other agent's breakdown in progress",
			refs:       []subIssueRef{agentChild(1495, "scanner-2", now.Add(-2*time.Minute))},
			agent:      "scanner",
			wantOpen:   1,
			wantHolder: "scanner-2",
		},
		{
			name:    "own breakdown in progress",
			refs:    []subIssueRef{agentChild(1495, "scanner-2", now.Add(-2*time.Minute))},
			agent:   "scanner-2",
			wantOwn: true,
		},
		{
			// Both slipped a first child in: the breakdown that began first
			// keeps going, the later one stops.
			name: "both filed, other began first",
			refs: []subIssueRef{
				agentChild(1495, "scanner-2", now.Add(-2*time.Minute)),
				agentChild(1496, "scanner", now.Add(-time.Minute)),
			},
			agent:      "scanner",
			wantOpen:   2,
			wantHolder: "scanner-2",
		},
		{
			name: "both filed, own began first",
			refs: []subIssueRef{
				agentChild(1495, "scanner-2", now.Add(-2*time.Minute)),
				agentChild(1496, "scanner", now.Add(-time.Minute)),
			},
			agent:   "scanner-2",
			wantOwn: true,
		},
		{
			// The ledger's agent counts when the trailer is missing.
			name:       "ledger agent without trailer",
			refs:       []subIssueRef{relayChild(1495, "open", now.Add(-time.Minute))},
			ledger:     map[string]SplitParent{"o/r#1495": {Parent: 1482, Agent: "scanner-2"}},
			agent:      "scanner",
			wantOpen:   1,
			wantHolder: "scanner-2",
		},
		{
			// A child with no recorded filer keeps the #21062 time-only rule.
			name:  "unknown filer inside the window",
			refs:  []subIssueRef{relayChild(1495, "open", now.Add(-time.Minute))},
			agent: "scanner",
		},
		{
			// Sequential repeat by the same agent is still refused (#21062).
			name:     "own children from an earlier breakdown",
			refs:     []subIssueRef{agentChild(1495, "scanner", now.Add(-7*time.Hour))},
			agent:    "scanner",
			wantOpen: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := earlierBreakdownChildren(tt.refs, tt.ledger, "o/r", 1482, tt.agent, now)
			if len(got.Open) != tt.wantOpen || got.Holder != tt.wantHolder || got.Own != tt.wantOwn {
				t.Fatalf("got %+v, want open=%d holder=%q own=%v", got, tt.wantOpen, tt.wantHolder, tt.wantOwn)
			}
		})
	}
}

// claimedByAgent stands in for the ledger entry a claim writes: every parent
// this client asks about is held by agent.
func claimedByAgent(agent string) func(string, int) (issueclaim.Claim, bool) {
	return func(_ string, _ int) (issueclaim.Claim, bool) {
		now := time.Now()
		return issueclaim.Claim{Identity: agent, Kind: "agent", StartedAt: now, ExpiresAt: now.Add(time.Hour)}, true
	}
}

// An automatic decomposition of an unheld root succeeds: the same request
// claims the root for the requesting agent, so it still needs no human and
// no second call (hivecommons/hive#23961).
func TestIssueRequestWatcher_DecomposeUnclaimedRootClaimsItInTheSameStep(t *testing.T) {
	fake, srv := newBreakdownServer(t, nil)
	c := issueTestClient(t, srv.URL)
	c.SetIssueClaims(func() (bool, time.Duration) { return true, time.Hour })
	var mu sync.Mutex
	var committed []int
	var committers []string
	c.SetIssueClaimCommit(func(_ context.Context, _ string, number int, agent string) (bool, string, error) {
		mu.Lock()
		defer mu.Unlock()
		committed = append(committed, number)
		committers = append(committers, agent)
		return true, "", nil
	})

	_, resp := fileBreakdownChildAs(t, c, "scanner")

	fake.mu.Lock()
	creates := fake.creates
	fake.mu.Unlock()
	if !resp.OK || creates != 1 {
		t.Fatalf("the child of an unheld root must be filed after the request claims the root: resp=%+v creates=%d", resp, creates)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(committed) != 1 || committed[0] != 1482 || committers[0] != "scanner" {
		t.Fatalf("the decomposition request must claim the root for its agent: numbers=%v agents=%v", committed, committers)
	}
}

// A claim write that reports no holder must not invent an earlier breakdown
// of a fresh root. A named holder or explicit admission refusal still blocks.
func TestIssueRequestWatcher_DecomposeFreshRootClaimRefusal(t *testing.T) {
	for _, tc := range []struct {
		name       string
		holder     string
		claimErr   error
		wantReason string
		wantError  string
	}{
		{name: "no holder or admission reason"},
		{name: "concurrent holder", holder: "scanner-2", wantReason: "parent_claimed", wantError: "claimed by scanner-2"},
		{name: "admission denied", claimErr: &IssueClaimRefusalError{Reason: "hold"}, wantReason: "parent_claim_refused", wantError: "claim on o/r#1482 refused: hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, srv := newBreakdownServer(t, nil)
			c := issueTestClient(t, srv.URL)
			c.SetIssueClaims(func() (bool, time.Duration) { return true, time.Hour })
			attempted := false
			c.SetIssueClaimCommit(func(context.Context, string, int, string) (bool, string, error) {
				attempted = true
				return false, tc.holder, tc.claimErr
			})
			recs := captureAudit(c)
			_, resp := fileBreakdownChildAs(t, c, "scanner")
			if !attempted {
				t.Fatal("fresh root must reach the atomic claim gate")
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			rec, refused := findAudit(*recs, AuditActionAgentIssueRepeatBreakdownRefused)
			if tc.wantReason == "" {
				if !resp.OK || fake.creates != 1 || fake.links != 1 || refused {
					t.Fatalf("fresh root must accept its first child: resp=%+v creates=%d links=%d audit=%+v", resp, fake.creates, fake.links, *recs)
				}
				return
			}
			if resp.OK || fake.creates != 0 || !strings.Contains(resp.Error, tc.wantError) || strings.Contains(resp.Error, "sub-issues") {
				t.Fatalf("must refuse with the actual claim conflict and no children: resp=%+v creates=%d", resp, fake.creates)
			}
			if !refused || !strings.Contains(rec.Detail, "reason="+tc.wantReason) || !strings.Contains(rec.Detail, "open_children=0") {
				t.Fatalf("claim refusal audit = %+v, want %s", *recs, tc.wantReason)
			}
		})
	}
}

// Once the caller holds the root, decomposition proceeds.
func TestIssueRequestWatcher_DecomposeClaimedRootProceeds(t *testing.T) {
	fake, srv := newBreakdownServer(t, nil)
	c := issueTestClient(t, srv.URL)
	c.SetIssueClaimLedger(claimedByAgent("scanner"))

	_, resp := fileBreakdownChildAs(t, c, "scanner")

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !resp.OK || fake.creates != 1 || fake.links != 1 {
		t.Fatalf("the root holder's first child must be filed and linked: resp=%+v creates=%d links=%d", resp, fake.creates, fake.links)
	}
}

// A second child of the same root that normalizes to the same title as an
// open sibling is refused and pointed at that sibling, even when the same
// agent is continuing its own breakdown (hivecommons/hive#23961).
func TestIssueRequestWatcher_DuplicateChildOfSameRootRefused(t *testing.T) {
	recent := time.Now().Add(-2 * time.Minute)
	sibling := agentChild(1495, "scanner", recent)
	// The role prefix and a free-text qualifier differ; the normalized
	// subject is the same, which is how the second write of one feature
	// arrives looking like new work.
	sibling.Title = "[scanner] Local HTTPS quote fixtures with a test CA -- HTTPS variant"
	fake, srv := newBreakdownServer(t, []subIssueRef{sibling})

	_, resp := fileBreakdownChildAs(t, issueTestClient(t, srv.URL), "scanner")

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.creates != 0 {
		t.Fatalf("a duplicate child of the same root was filed: creates=%d", fake.creates)
	}
	if resp.OK || !strings.Contains(resp.Error, "#1495") || !strings.Contains(resp.Error, "duplicates") {
		t.Fatalf("result must refuse and name the existing item: %+v", resp)
	}
}

// A child that overlaps no open sibling is unaffected by the duplicate-work
// rule: unrelated work under the same root still gets filed.
func TestIssueRequestWatcher_UnrelatedChildOfSameRootUnaffected(t *testing.T) {
	recent := time.Now().Add(-2 * time.Minute)
	sibling := agentChild(1495, "scanner", recent)
	sibling.Title = "[scanner] Rewrite the dashboard navbar layout"
	fake, srv := newBreakdownServer(t, []subIssueRef{sibling})

	_, resp := fileBreakdownChildAs(t, issueTestClient(t, srv.URL), "scanner")

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !resp.OK || fake.creates != 1 {
		t.Fatalf("an unrelated child must be filed: resp=%+v creates=%d", resp, fake.creates)
	}
}

func TestDuplicateSibling(t *testing.T) {
	created := time.Now().Add(-time.Minute)
	relayBody := func(text string) string { return text + "\n\n" + ParentMarker(1482) }
	request := IssueRequest{
		Repo:  "o/r",
		Title: "[scanner] Local HTTPS quote fixtures with a test CA",
		Body:  relayBody("Serve the quote fixtures over HTTPS.\n\nTouches src/pkg/quotes/server.go and src/pkg/quotes/ca.go."),
	}
	tests := []struct {
		name    string
		refs    []subIssueRef
		wantNum int
		wantWhy string
	}{
		{
			name: "normalized title match",
			refs: []subIssueRef{{Number: 1495, State: "open", CreatedAt: created,
				Title: "[scanner] Local HTTPS quote fixtures with a test CA -- HTTPS variant", Body: relayBody("Part of #1482")}},
			wantNum: 1495, wantWhy: "title",
		},
		{
			name: "multi-file overlap",
			refs: []subIssueRef{{Number: 1496, State: "open", CreatedAt: created,
				Title: "[scanner] Quote fixture provenance",
				Body:  relayBody("Edits src/pkg/quotes/server.go and src/pkg/quotes/ca.go.")}},
			wantNum: 1496, wantWhy: "files",
		},
		{
			// One shared file is the bundler's signal, not a duplicate.
			name: "single shared file is not a duplicate",
			refs: []subIssueRef{{Number: 1497, State: "open", CreatedAt: created,
				Title: "[scanner] Quote fixture provenance", Body: relayBody("Edits src/pkg/quotes/server.go.")}},
		},
		{
			name: "unrelated sibling",
			refs: []subIssueRef{{Number: 1498, State: "open", CreatedAt: created,
				Title: "[scanner] Rewrite the dashboard navbar layout", Body: relayBody("Part of #1482")}},
		},
		{
			name: "closed sibling",
			refs: []subIssueRef{{Number: 1499, State: "closed", CreatedAt: created,
				Title: "[scanner] Local HTTPS quote fixtures with a test CA", Body: relayBody("Part of #1482")}},
		},
		{
			// A sub-issue a person linked by hand is not a breakdown child.
			name: "person-linked sub-issue",
			refs: []subIssueRef{{Number: 1500, State: "open", CreatedAt: created,
				Title: "[scanner] Local HTTPS quote fixtures with a test CA", Body: "tracked by hand"}},
		},
		{
			name: "earliest match is named",
			refs: []subIssueRef{
				{Number: 1502, State: "open", CreatedAt: created.Add(time.Minute), Title: request.Title, Body: relayBody("Part of #1482")},
				{Number: 1501, State: "open", CreatedAt: created, Title: request.Title, Body: relayBody("Part of #1482")},
			},
			wantNum: 1501, wantWhy: "title",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, why := duplicateSibling(tt.refs, nil, "o/r", 1482, request)
			if got.Number != tt.wantNum || why != tt.wantWhy {
				t.Fatalf("got #%d (%q), want #%d (%q)", got.Number, why, tt.wantNum, tt.wantWhy)
			}
		})
	}
}

// The reported case (hivecommons/hive#27224): one finding in one repo is
// split into one child per repo, because each repo has its own copy of the
// file to fix. The children share a title and their cited paths, but they are
// different work, so a child never duplicates a sibling in another repo.
func TestDuplicateSibling_OtherRepoIsNotADuplicate(t *testing.T) {
	created := time.Now().Add(-time.Minute)
	body := func(text string) string { return text + "\n\n" + ParentMarkerFor("o/r", 1482) }
	request := IssueRequest{
		Repo: "o/second", Parent: 1482, ParentRepo: "o/r",
		Title: "[scanner] The safety filter misses commands fed to a shell",
		Body:  body("Fix hooks/guard.py and tests/guard_test.py."),
	}
	child := func(n int, repo, title, text string) subIssueRef {
		return subIssueRef{Number: n, State: "open", CreatedAt: created, Title: title, Body: body(text),
			RepositoryURL: "https://api.github.com/repos/" + repo}
	}
	tests := []struct {
		name    string
		ref     subIssueRef
		wantNum int
		wantWhy string
	}{
		{"same title in another repo", child(491, "o/first", request.Title, "Part of o/r#1482"), 0, ""},
		{"same files in another repo", child(492, "o/first", "[scanner] Teach the gate about piped text", "Fix hooks/guard.py and tests/guard_test.py."), 0, ""},
		{"same title in the same repo", child(493, "O/Second", request.Title, "Part of o/r#1482"), 493, "title"},
		{"same files in the same repo", child(494, "o/second", "[scanner] Teach the gate about piped text", "Fix hooks/guard.py and tests/guard_test.py."), 494, "files"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, why := duplicateSibling([]subIssueRef{tt.ref}, nil, "o/r", 1482, request)
			if got.Number != tt.wantNum || why != tt.wantWhy {
				t.Fatalf("got #%d (%q), want #%d (%q)", got.Number, why, tt.wantNum, tt.wantWhy)
			}
		})
	}
}

// A request may name its repo without the owner. The sibling comparison uses
// the full name, so a duplicate in that repo is still found.
func TestPriorBreakdownChildren_BareRepoNameFindsTheDuplicate(t *testing.T) {
	sibling := agentChild(1495, "scanner", time.Now().Add(-2*time.Minute))
	sibling.Title = "[scanner] Local HTTPS quote fixtures with a test CA"
	_, srv := newBreakdownServer(t, []subIssueRef{sibling})

	block, err := issueTestClient(t, srv.URL).priorBreakdownChildren(context.Background(), IssueRequest{
		Repo: "r", Title: sibling.Title, Agent: "scanner", Parent: 1482, Body: "Part of #1482",
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if block.Sibling.Number != 1495 || block.SiblingWhy != "title" {
		t.Fatalf("sibling = #%d (%q), want #1495 (\"title\")", block.Sibling.Number, block.SiblingWhy)
	}
}
