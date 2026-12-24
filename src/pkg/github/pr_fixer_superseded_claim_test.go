package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/writeback"
)

// fixerSupersededBot is the hive's own posting identity in these tests.
const fixerSupersededBot = "hive-bot[bot]"

// fixerSupersededServer is a GitHub stand-in for a fixer's superseded report
// (hivecommons/hive#25979): open PR 25820 on base v6, and PR 25857, which the
// report names as carrying its change.
type fixerSupersededServer struct {
	mu sync.Mutex
	// The reported pull request.
	author string
	state  string
	draft  bool
	labels []string
	// The named pull request: missing answers 404.
	namedMissing bool
	namedMerged  bool
	namedBase    string
	// headBlob is the blob the branch has for its one changed file; baseBlob
	// is what the base tip has. Equal means the change is on the base.
	headBlob, baseBlob string
	// existing are the comments already on the pull request.
	existing []map[string]any

	namedReads  int
	comments    []string
	addedLabels []string
	closed      bool
}

func newFixerSupersededServer() *fixerSupersededServer {
	return &fixerSupersededServer{
		author: fixerSupersededBot, state: "open",
		namedMerged: true, namedBase: "v6",
		headBlob: "blob-1", baseBlob: "blob-1",
	}
}

func (s *fixerSupersededServer) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/25820":
		labels := []map[string]any{}
		for _, l := range s.labels {
			labels = append(labels, map[string]any{"name": l})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 25820, "state": s.state, "draft": s.draft, "title": "fix: sentinel pill", "body": "No closing refs.",
			"user": map[string]any{"login": s.author}, "labels": labels, "changed_files": 1,
			"head": map[string]any{"sha": "h1h1h1h1h1"}, "base": map[string]any{"ref": "v6"},
			"created_at": "2026-12-20T12:00:00Z",
		})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/25857":
		s.namedReads++
		if s.namedMissing {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		pr := map[string]any{"number": 25857, "state": "closed", "base": map[string]any{"ref": s.namedBase}}
		if s.namedMerged {
			pr["merged"] = true
			pr["merged_at"] = "2026-12-21T01:00:00Z"
		}
		_ = json.NewEncoder(w).Encode(pr)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/compare/"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"files":   []map[string]any{{"filename": "pkg/a.go", "status": "modified", "sha": s.headBlob}},
			"commits": []map[string]any{{"sha": "h1h1h1h1h1"}},
		})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/contents/"):
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": s.baseBlob, "type": "file"})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/25820":
		// The park reads the item back before it records the Parked fact.
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 25820, "state": s.state, "pull_request": map[string]any{},
			"user": map[string]any{"login": s.author}, "labels": []map[string]any{}})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/25820/comments":
		existing := s.existing
		if existing == nil {
			existing = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(existing)
	case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/25820/comments":
		var c struct{ Body string }
		_ = json.NewDecoder(r.Body).Decode(&c)
		s.comments = append(s.comments, c.Body)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
	case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/25820/labels":
		var names []string
		_ = json.NewDecoder(r.Body).Decode(&names)
		s.addedLabels = append(s.addedLabels, names...)
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	case r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/issues/25820":
		s.closed = true
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 25820, "state": "closed"})
	case strings.HasPrefix(r.URL.Path, "/repos/o/r/labels"):
		_ = json.NewEncoder(w).Encode(map[string]any{"name": SupersededLabel})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func fixerSupersededClient(t *testing.T, api *fixerSupersededServer) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(api.handler))
	t.Cleanup(srv.Close)
	c := testClient(t, srv.URL)
	c.SetAppBotLogin(fixerSupersededBot)
	return c
}

// wroteNothing fails when the hive commented on, labelled or closed the pull
// request.
func (s *fixerSupersededServer) wroteNothing(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.comments) != 0 || len(s.addedLabels) != 0 {
		t.Fatalf("the hive wrote on the pull request: closed=%v comments=%q labels=%v", s.closed, s.comments, s.addedLabels)
	}
}

// TestFixerSupersededClaimClosesVerifiedReport: the named pull request is
// merged into the same base and the branch's one file is byte-identical on the
// base tip, so the hive closes its own pull request with a comment naming the
// superseding one. This is hive#25820 against merged #25857.
func TestFixerSupersededClaimClosesVerifiedReport(t *testing.T) {
	api := newFixerSupersededServer()
	c := fixerSupersededClient(t, api)
	res, err := c.ResolveFixerSupersededClaim(context.Background(), "o/r", 25820, "o/r", 25857)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != FixerSupersededActionClosed || !res.Verified || res.HeadSHA != "h1h1h1h1h1" || res.SupersededBy != 25857 {
		t.Fatalf("res = %+v, want closed and verified at head h1h1h1h1h1", res)
	}
	if !api.closed || !slices.Contains(api.addedLabels, SupersededLabel) {
		t.Fatalf("closed=%v labels=%v, want a hive/superseded close", api.closed, api.addedLabels)
	}
	if len(api.comments) != 1 || !strings.Contains(api.comments[0], "superseded by #25857") {
		t.Fatalf("close comment = %q, want it to name #25857", api.comments)
	}
	if slices.Contains(api.addedLabels, issueNeedsHumanLabel) {
		t.Fatalf("a closed pull request was also parked: labels=%v", api.addedLabels)
	}
}

// TestFixerSupersededClaimFalseReportDoesNotClose covers every way a report
// can be false or beyond the hive's authority. None closes the pull request;
// each is surfaced to the owner once, with the reason.
func TestFixerSupersededClaimFalseReportDoesNotClose(t *testing.T) {
	cases := []struct {
		name     string
		setup    func(*fixerSupersededServer, *Client)
		byRepo   string
		by       int
		reason   string
		verified bool
		says     string
		// namedRead is whether the named pull request may be fetched.
		namedRead bool
	}{
		{name: "named PR not merged", setup: func(s *fixerSupersededServer, _ *Client) { s.namedMerged = false },
			by: 25857, reason: fixerSupersededReasonNotMerged, says: "#25857 is not merged", namedRead: true},
		{name: "named PR merged into another base", setup: func(s *fixerSupersededServer, _ *Client) { s.namedBase = "main" },
			by: 25857, reason: fixerSupersededReasonOtherBase, says: "different base branch", namedRead: true},
		{name: "named PR does not exist", setup: func(s *fixerSupersededServer, _ *Client) { s.namedMissing = true },
			by: 25857, reason: fixerSupersededReasonNotFound, says: "#25857 is not a pull request", namedRead: true},
		{name: "named PR in another repository", byRepo: "other/repo",
			by: 25857, reason: fixerSupersededReasonOtherRepo, says: "another repository"},
		{name: "no PR named", by: 0, reason: fixerSupersededReasonNoPR, says: "names no other pull request"},
		{name: "the PR names itself", by: 25820, reason: fixerSupersededReasonNoPR, says: "names no other pull request"},
		{name: "branch has a change not on base", setup: func(s *fixerSupersededServer, _ *Client) { s.baseBlob = "blob-2" },
			by: 25857, reason: hiveEmptyDiffReasonHasDiff, says: "still carries a change that is not on `v6`", namedRead: true},
		{name: "a person authored it", setup: func(s *fixerSupersededServer, _ *Client) { s.author = "karibhou" },
			by: 25857, reason: hiveSupersededReasonNotHive, verified: true, says: "a person authored this pull request", namedRead: true},
		{name: "a person authored it and one change is not on base", setup: func(s *fixerSupersededServer, _ *Client) { s.author, s.baseBlob = "karibhou", "blob-2" },
			by: 25857, reason: hiveSupersededReasonNotHive, says: "could not confirm that every change on this branch is on `v6`", namedRead: true},
		{name: "below the autonomy level", setup: func(_ *fixerSupersededServer, c *Client) {
			c.SetSupersededAutoClosePolicy(func(string) (bool, int) { return true, acmmLevelAutonomous - 1 })
		}, by: 25857, reason: hiveSupersededReasonLevel, verified: true, says: "below the autonomy level", namedRead: true},
		{name: "auto-close switched off", setup: func(_ *fixerSupersededServer, c *Client) {
			c.SetSupersededAutoClosePolicy(func(string) (bool, int) { return false, acmmLevelAutonomous })
		}, by: 25857, reason: hiveSupersededReasonDisabled, says: "governor.auto_close_superseded", namedRead: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFixerSupersededServer()
			c := fixerSupersededClient(t, api)
			if tc.setup != nil {
				tc.setup(api, c)
			}
			res, err := c.ResolveFixerSupersededClaim(context.Background(), "o/r", 25820, tc.byRepo, tc.by)
			if err != nil {
				t.Fatal(err)
			}
			if api.closed || slices.Contains(api.addedLabels, SupersededLabel) {
				t.Fatalf("a report that does not hold closed the pull request: %+v labels=%v", res, api.addedLabels)
			}
			if res.Action != FixerSupersededActionParked || res.Reason != tc.reason || res.Verified != tc.verified {
				t.Fatalf("res = %+v, want parked with reason %q verified=%v", res, tc.reason, tc.verified)
			}
			if len(api.comments) != 1 || !strings.Contains(api.comments[0], fixerSupersededMarker) ||
				!strings.Contains(api.comments[0], "**Decision needed (maintainers):**") || !strings.Contains(api.comments[0], tc.says) {
				t.Fatalf("owner question = %q, want one marked question saying %q", api.comments, tc.says)
			}
			if strings.Contains(api.comments[0], "@") {
				t.Fatalf("owner question mentions an account: %q", api.comments[0])
			}
			if !slices.Contains(api.addedLabels, issueNeedsHumanLabel) {
				t.Fatalf("labels = %v, want the needs-human park", api.addedLabels)
			}
			if (api.namedReads > 0) != tc.namedRead {
				t.Fatalf("named pull request reads = %d, want read=%v", api.namedReads, tc.namedRead)
			}
		})
	}
}

// TestFixerSupersededQuestionNamesTheClose: the question carries the one
// comment that closes the pull request, and falls back to the plain reject
// when the report named nothing.
func TestFixerSupersededQuestionNamesTheClose(t *testing.T) {
	api := newFixerSupersededServer()
	api.namedMerged = false
	c := fixerSupersededClient(t, api)
	if _, err := c.ResolveFixerSupersededClaim(context.Background(), "o/r", 25820, "", 25857); err != nil {
		t.Fatal(err)
	}
	if len(api.comments) != 1 || !strings.Contains(api.comments[0], "`/hive decision close superseded by #25857`") || !strings.Contains(api.comments[0], "h1h1h1h") {
		t.Fatalf("question = %q, want the close command for #25857 and the head", api.comments)
	}
	api2 := newFixerSupersededServer()
	c2 := fixerSupersededClient(t, api2)
	if _, err := c2.ResolveFixerSupersededClaim(context.Background(), "o/r", 25820, "", 0); err != nil {
		t.Fatal(err)
	}
	if len(api2.comments) != 1 || !strings.Contains(api2.comments[0], "`/hive decision reject`") || strings.Contains(api2.comments[0], "superseded by #0") {
		t.Fatalf("question = %q, want the plain reject when no pull request was named", api2.comments)
	}
}

// TestFixerSupersededClaimParksOnce: the owner question from an earlier report
// stands, so a second report writes nothing: no second comment, no label put
// back over a person's removal.
func TestFixerSupersededClaimParksOnce(t *testing.T) {
	api := newFixerSupersededServer()
	api.namedMerged = false
	api.existing = []map[string]any{{"id": 7, "body": fixerSupersededMarker + "\nasked before", "user": map[string]any{"login": fixerSupersededBot}}}
	c := fixerSupersededClient(t, api)
	res, err := c.ResolveFixerSupersededClaim(context.Background(), "o/r", 25820, "", 25857)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != FixerSupersededActionAlreadyParked || res.Reason != fixerSupersededReasonNotMerged {
		t.Fatalf("res = %+v, want already-parked", res)
	}
	api.wroteNothing(t)

	// The marker typed by someone else is not the hive's question: the hive
	// still asks.
	api.mu.Lock()
	api.existing = []map[string]any{{"id": 8, "body": fixerSupersededMarker, "user": map[string]any{"login": "stranger"}}}
	api.mu.Unlock()
	res, err = c.ResolveFixerSupersededClaim(context.Background(), "o/r", 25820, "", 25857)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != FixerSupersededActionParked || len(api.comments) != 1 {
		t.Fatalf("res = %+v comments=%q, want the hive's own question posted", res, api.comments)
	}
}

// TestFixerSupersededClaimLeavesHeldPullRequestsAlone: a pull request a person
// holds, marked keep-open, or still a draft is neither closed nor asked about,
// even when the report is true.
func TestFixerSupersededClaimLeavesHeldPullRequestsAlone(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(*fixerSupersededServer)
		reason string
	}{
		{"hold label", func(s *fixerSupersededServer) { s.labels = []string{"hold"} }, hiveSupersededReasonHeld},
		{"keep-open label", func(s *fixerSupersededServer) { s.labels = []string{SupersessionKeepOpenLabel} }, hiveSupersededReasonKeepOpen},
		{"draft", func(s *fixerSupersededServer) { s.draft = true }, hiveEmptyDiffReasonDraft},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFixerSupersededServer()
			tc.setup(api)
			c := fixerSupersededClient(t, api)
			res, err := c.ResolveFixerSupersededClaim(context.Background(), "o/r", 25820, "", 25857)
			if err != nil {
				t.Fatal(err)
			}
			if res.Action != FixerSupersededActionKept || res.Reason != tc.reason {
				t.Fatalf("res = %+v, want kept (%s)", res, tc.reason)
			}
			api.wroteNothing(t)
		})
	}
}

// TestFixerSupersededClaimNotOpen: a pull request that is already closed needs
// nothing; the named pull request is not even read.
func TestFixerSupersededClaimNotOpen(t *testing.T) {
	api := newFixerSupersededServer()
	api.state = "closed"
	c := fixerSupersededClient(t, api)
	res, err := c.ResolveFixerSupersededClaim(context.Background(), "o/r", 25820, "", 25857)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != FixerSupersededActionNotOpen || res.HeadSHA != "h1h1h1h1h1" || api.namedReads != 0 {
		t.Fatalf("res = %+v namedReads=%d, want not-open with no further read", res, api.namedReads)
	}
	api.wroteNothing(t)
}

// TestFixerSupersededClaimWritebackGate: when the write-back gate refuses the
// owner question (a paused repository), nothing is written and the outcome
// says so, so the caller surfaces it on the dashboard instead.
func TestFixerSupersededClaimWritebackGate(t *testing.T) {
	api := newFixerSupersededServer()
	api.namedMerged = false
	c := fixerSupersededClient(t, api)
	c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{RepoPause: func(string) (writeback.RepoPauseInfo, bool) { return writeback.RepoPauseInfo{}, true }}, ""))
	res, err := c.ResolveFixerSupersededClaim(context.Background(), "o/r", 25820, "", 25857)
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != FixerSupersededActionSuppressed || res.Reason != fixerSupersededReasonNotMerged {
		t.Fatalf("res = %+v, want suppressed", res)
	}
	api.wroteNothing(t)
}

// TestFixerSupersededClaimForgeErrorIsNotAnOutcome: an unreadable pull request
// is an error, never a settled report.
func TestFixerSupersededClaimForgeErrorIsNotAnOutcome(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer srv.Close()
	c := testClient(t, srv.URL)
	res, err := c.ResolveFixerSupersededClaim(context.Background(), "o/r", 25820, "", 25857)
	if err == nil || res.Action != "" {
		t.Fatalf("res = %+v err = %v, want an error and no action", res, err)
	}
	var nilClient *Client
	if _, err := nilClient.ResolveFixerSupersededClaim(context.Background(), "o/r", 1, "", 2); err != ErrNoGitHubClient {
		t.Fatalf("nil client err = %v, want ErrNoGitHubClient", err)
	}
}
