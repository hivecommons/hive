package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/convergence/mutation"
	"github.com/hivecommons/hive/pkg/review"
)

func newReviewMockServer(t *testing.T, reviewed *int, lastEvent *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/reviews") {
			if reviewed != nil {
				*reviewed++
			}
			if lastEvent != nil {
				var body struct {
					Event string `json:"event"`
				}
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &body)
				*lastEvent = body.Event
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":1,"state":"APPROVED"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
}

func reviewTestClient(t *testing.T, srvURL string) *Client {
	t.Helper()
	c := testClient(t, srvURL)
	c.reviewAuthz = func(agent string, uid int) error { return nil }
	return c
}

func withReviewDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := reviewRequestDirForTest
	reviewRequestDirForTest = dir
	t.Cleanup(func() { reviewRequestDirForTest = old })
	return dir
}

func TestReviewRequestWatcherSetsQueueMode(t *testing.T) {
	for _, tt := range []struct {
		name     string
		preexist bool
	}{
		{name: "fresh"},
		{name: "upgrade existing", preexist: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := withReviewDir(t)
			if tt.preexist {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatalf("pre-create review queue: %v", err)
				}
				if err := os.Chmod(dir, 0o755); err != nil {
					t.Fatalf("pre-create chmod: %v", err)
				}
			}

			ctx, cancel := context.WithCancel(context.Background())
			done := reviewTestClient(t, "http://127.0.0.1:0").StartReviewRequestWatcher(ctx, nil, nil)
			cancel()
			<-done

			assertRequestDirMode(t, "review", dir)
		})
	}
}

// End-to-end: an approve review is submitted, consumed, audited as
// agent_pr_reviewed with state=approved.
func TestReviewRequestWatcher_ApprovesAndAudits(t *testing.T) {
	reviewed := 0
	var apiEvent string
	srv := newReviewMockServer(t, &reviewed, &apiEvent)
	defer srv.Close()
	c := reviewTestClient(t, srv.URL)
	dir := withReviewDir(t)

	var gotAction, gotDetail string
	c.SetAttributionAudit(func(action, detail, agent string) { gotAction, gotDetail = action, detail })

	reqPath, err := WriteReviewRequest(dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: "approve", Agent: "reviewer",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessReviewRequestsOnce(context.Background())

	if reviewed != 1 {
		t.Fatalf("expected 1 review submitted, got %d", reviewed)
	}
	if apiEvent != "APPROVE" {
		t.Errorf("api event = %q, want APPROVE", apiEvent)
	}
	if gotAction != AuditActionPRReviewed {
		t.Errorf("audit action = %q, want %q", gotAction, AuditActionPRReviewed)
	}
	if !strings.Contains(gotDetail, "state=approved") || !strings.Contains(gotDetail, "number=5") {
		t.Errorf("audit detail wrong: %q", gotDetail)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("review request should be consumed on success")
	}
}

func TestReviewRequestWatcher_SentinelSuppressesApproval(t *testing.T) {
	reviewed := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/5":
			json.NewEncoder(w).Encode(map[string]any{
				"head":   map[string]string{"sha": "head5"},
				"labels": []map[string]string{{"name": "Sentinel-Alert"}},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reviews"):
			reviewed++
			t.Fatalf("sentinel-labelled PR must not receive an APPROVE review")
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer api.Close()
	c := reviewTestClient(t, api.URL)
	c.SetSentinelAlertLabel("sentinel-alert")
	dir := withReviewDir(t)
	var gotAction, gotDetail string
	c.SetAttributionAudit(func(action, detail, agent string) { gotAction, gotDetail = action, detail })

	reqPath, err := WriteReviewRequest(dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: "approve", Agent: "reviewer",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessReviewRequestsOnce(context.Background())

	if reviewed != 0 {
		t.Fatalf("expected no review submitted, got %d", reviewed)
	}
	if gotAction != AuditActionSentinelBlockedApproval || !strings.Contains(gotDetail, "label=sentinel-alert") {
		t.Fatalf("audit = %q %q, want sentinel-blocked-approval with label", gotAction, gotDetail)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("review request should be consumed when approval is suppressed")
	}
	var resp ReviewResponse
	data, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if !resp.OK || !strings.Contains(resp.Note, "sentinel-alert") {
		t.Fatalf("response = %+v, want ok note naming sentinel-alert", resp)
	}
}

// request_changes and comment map to the right API verb + state.
func TestReviewRequestWatcher_EventMapping(t *testing.T) {
	cases := []struct{ event, apiEvent, state string }{
		{"request_changes", "REQUEST_CHANGES", "changes_requested"},
		{"comment", "COMMENT", "commented"},
	}
	for _, tc := range cases {
		reviewed := 0
		var apiEvent string
		srv := newReviewMockServer(t, &reviewed, &apiEvent)
		c := reviewTestClient(t, srv.URL)
		dir := withReviewDir(t)
		var gotDetail string
		c.SetAttributionAudit(func(action, detail, agent string) { gotDetail = detail })
		if _, err := WriteReviewRequest(dir, ReviewRequest{Repo: "o/r", Number: 9, Event: tc.event, Body: "please fix", Agent: "reviewer"}); err != nil {
			t.Fatal(err)
		}
		c.ProcessReviewRequestsOnce(context.Background())
		srv.Close()
		if apiEvent != tc.apiEvent {
			t.Errorf("%s: api event = %q, want %q", tc.event, apiEvent, tc.apiEvent)
		}
		if !strings.Contains(gotDetail, "state="+tc.state) {
			t.Errorf("%s: detail missing state=%s: %q", tc.event, tc.state, gotDetail)
		}
	}
}

// request_changes/comment without a body is malformed (GitHub rejects it).
func TestReviewRequestWatcher_RequiresBodyForNonApprove(t *testing.T) {
	c := reviewTestClient(t, "http://127.0.0.1:0")
	dir := withReviewDir(t)
	reqPath, err := WriteReviewRequest(dir, ReviewRequest{Repo: "o/r", Number: 9, Event: "comment", Agent: "reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessReviewRequestsOnce(context.Background())
	if _, err := os.Stat(reqPath + ".bad"); err != nil {
		t.Errorf("body-less comment review should be quarantined .bad")
	}
}

// A nil authorizer denies (fail closed).
func TestReviewRequestWatcher_AuthzFailsClosed(t *testing.T) {
	reviewed := 0
	srv := newReviewMockServer(t, &reviewed, nil)
	defer srv.Close()
	c := testClient(t, srv.URL) // testClient sets prAuthz but NOT reviewAuthz → nil
	dir := withReviewDir(t)
	reqPath, err := WriteReviewRequest(dir, ReviewRequest{Repo: "o/r", Number: 5, Event: "approve", Agent: "reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessReviewRequestsOnce(context.Background())
	if reviewed != 0 {
		t.Errorf("nil authorizer must deny; got %d reviews", reviewed)
	}
	if _, err := os.Stat(reqPath + ".denied"); err != nil {
		t.Errorf("denied review should be quarantined .denied")
	}
}

// newReviewFailingMockServer fails the first `fails` review POSTs with a 500,
// then succeeds.
func newReviewFailingMockServer(t *testing.T, reviewed *int, fails *int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/reviews") {
			if *fails > 0 {
				*fails--
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if reviewed != nil {
				*reviewed++
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":1,"state":"APPROVED"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
}

// Transient failure: retries are suppressed inside the backoff window and the
// request succeeds after it elapses — never an every-tick retry loop.
func TestReviewRequestWatcher_RetriesWithBackoff(t *testing.T) {
	reviewed, fails := 0, 1
	srv := newReviewFailingMockServer(t, &reviewed, &fails)
	defer srv.Close()
	c := reviewTestClient(t, srv.URL)
	dir := withReviewDir(t)

	reqPath, err := WriteReviewRequest(dir, ReviewRequest{Repo: "o/r", Number: 7, Event: "approve", Agent: "reviewer"})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	clock := func() time.Time { return now }
	c.processReviewRequests(context.Background(), clock)
	if reviewed != 0 {
		t.Fatalf("first attempt should have failed")
	}
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("request must survive a transient failure: %v", err)
	}
	c.processReviewRequests(context.Background(), clock)
	if reviewed != 0 {
		t.Fatalf("retry must be suppressed inside the backoff window")
	}
	now = now.Add(requestRetryBase + time.Second)
	c.processReviewRequests(context.Background(), clock)
	if reviewed != 1 {
		t.Fatalf("expected review on post-backoff retry, got %d", reviewed)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("request should be consumed after eventual success")
	}
}

// Give-up horizon: a review request still failing past requestRetryMaxAge is
// quarantined as .failed and never retried again.
func TestReviewRequestWatcher_QuarantinesAfterMaxAge(t *testing.T) {
	reviewed, fails := 0, 1000000
	srv := newReviewFailingMockServer(t, &reviewed, &fails)
	defer srv.Close()
	c := reviewTestClient(t, srv.URL)
	dir := withReviewDir(t)

	reqPath, err := WriteReviewRequest(dir, ReviewRequest{Repo: "o/r", Number: 7, Event: "approve", Agent: "reviewer"})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	clock := func() time.Time { return now }
	c.processReviewRequests(context.Background(), clock)
	now = now.Add(requestRetryMaxAge + time.Hour)
	c.processReviewRequests(context.Background(), clock)

	if _, err := os.Stat(reqPath + ".failed"); err != nil {
		t.Fatalf("expected .failed quarantine: %v", err)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("original request should be renamed away")
	}
}

// Two request files with byte-identical bodies for the same PR are two
// reviews (the reviewer's "no findings" text repeats across heads), while a
// retry of one file is a replay. The mutation journal must see the first as
// distinct and the second as already applied — and neither may leave the
// request retrying (hivecommons/hive: chairlift#182 sat in backoff for hours
// behind "operation effect is already applied").
func TestReviewRequestWatcher_IdenticalBodyOnNewRequestIsNotAReplay(t *testing.T) {
	reviewed := 0
	var apiEvent string
	srv := newReviewMockServer(t, &reviewed, &apiEvent)
	defer srv.Close()
	c := reviewTestClient(t, srv.URL)
	dir := withReviewDir(t)

	ledger, err := mutation.OpenLedger(filepath.Join(t.TempDir(), "claims.json"), 1)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := mutation.OpenJournal(filepath.Join(t.TempDir(), "journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	c.SetMutationBoundary(&mutation.Boundary{Executor: mutation.Executor{Ledger: ledger, Journal: journal, Mode: "enforce"}, Holder: "hive"})

	req := ReviewRequest{Repo: "o/r", Number: 5, Event: "comment", Agent: "reviewer", Body: "**Reviewed** — no findings"}
	for i := 0; i < 2; i++ {
		if _, err := WriteReviewRequest(dir, req); err != nil {
			t.Fatal(err)
		}
		c.ProcessReviewRequestsOnce(context.Background())
	}
	if reviewed != 2 {
		t.Fatalf("expected both requests to post, got %d reviews", reviewed)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, f := range left {
		if !strings.HasSuffix(f, ".result.json") {
			t.Fatalf("request left behind (still retrying): %s", filepath.Base(f))
		}
	}
}

// review.confidence_score appends the derived score to the posted comment,
// above the attribution trailer, computed from the verdict file that rides
// with the request (hivecommons/hive#8182). Off, the body is untouched; a
// request with no parseable verdict gets no line rather than a guess.
func TestReviewRequestWatcher_ConfidenceLine(t *testing.T) {
	var posted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/reviews") {
			var body struct {
				Body string `json:"body"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			posted = body.Body
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":1,"state":"COMMENTED"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	c := reviewTestClient(t, srv.URL)
	dir := withReviewDir(t)
	enabled := false
	c.SetConfidenceScore(func() bool { return enabled })

	report := validVerdictJSON(t, "o/r", 5, "correctness", "changes_requested")
	post := func(rep string) string {
		posted = ""
		if _, err := WriteReviewRequest(dir, ReviewRequest{Repo: "o/r", Number: 5, Event: "comment", Agent: "reviewer", Body: "**correctness** — off by one", Report: rep}); err != nil {
			t.Fatal(err)
		}
		c.ProcessReviewRequestsOnce(context.Background())
		return posted
	}

	if got := post(report); strings.Contains(got, "Confidence:") {
		t.Fatalf("disabled must not add a score, got %q", got)
	}
	enabled = true
	got := post(report)
	want := "**Confidence: 3/5** (needs attention) — 1 perspective requested changes"
	if !strings.Contains(got, want) {
		t.Fatalf("enabled body = %q, want it to contain %q", got, want)
	}
	if strings.Index(got, "Confidence:") > strings.Index(got, AttributionTrailerPrefix) && strings.Contains(got, AttributionTrailerPrefix) {
		t.Fatalf("confidence line must precede the attribution trailer: %q", got)
	}
	if got := post(""); strings.Contains(got, "Confidence:") {
		t.Fatalf("no verdict must mean no score, got %q", got)
	}
	outOfScope := strings.Replace(reviewBacklogFixtureReport(t), `"verdict":"approve"`, `"verdict":"changes_requested"`, 1)
	got = post(outOfScope)
	if strings.Contains(got, "high finding") || strings.Contains(got, "requested changes") {
		t.Fatalf("out-of-scope findings/verdict should not lower confidence line: %q", got)
	}
}

func TestLeadWithDecisionQuestion(t *testing.T) {
	marker := "<!-- hive-decision-question: Close #12 as a duplicate of #10? -->"
	body := "review text\n" + marker
	got := leadWithDecisionQuestion(body)
	if !strings.HasPrefix(got, "**Decision needed:** Close #12 as a duplicate of #10?\n\n") {
		t.Fatalf("question not leading: %q", got)
	}
	if !strings.Contains(got, marker) {
		t.Fatalf("marker must be kept: %q", got)
	}
	if again := leadWithDecisionQuestion(got); again != got {
		t.Fatalf("not idempotent: %q", again)
	}
	if plain := "no marker"; leadWithDecisionQuestion(plain) != plain {
		t.Fatal("body without a marker must be untouched")
	}
}

func TestAppendConfidenceLine_RedundantReplacesScore(t *testing.T) {
	report := validVerdictJSON(t, "o/r", 5, "correctness", "reject")
	set := review.PerspectiveSet{}
	plain := appendConfidenceLine("body", report, set, "")
	if !strings.Contains(plain, "Confidence: 0/5") {
		t.Fatalf("baseline should keep the score: %q", plain)
	}
	got := appendConfidenceLine("body\n<!-- hive-redundant-of: #334 -->", report, set, "")
	if !strings.Contains(got, "no-op merge: duplicate of #334") || strings.Contains(got, "Confidence:") {
		t.Fatalf("redundant headline = %q", got)
	}
}

func TestReviewRequestWatcherFilesOutOfScopeBacklogOnce(t *testing.T) {
	dir := withReviewDir(t)
	stateDir := t.TempDir()
	oldBacklog, oldLinks, oldReportDir := ReviewBacklogPath, ReviewLinksPath, review.DefaultReportDir
	ReviewBacklogPath = filepath.Join(stateDir, reviewBacklogFile)
	ReviewLinksPath = filepath.Join(stateDir, ReviewLinksFile)
	review.DefaultReportDir = filepath.Join(stateDir, "reports")
	t.Cleanup(func() {
		ReviewBacklogPath, ReviewLinksPath, review.DefaultReportDir = oldBacklog, oldLinks, oldReportDir
	})
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		{Repo: "o/r", Number: 5, HeadSHA: "abc", Perspective: review.PerspectiveCorrectness, Agent: "reviewer"},
	}})

	var createdIssues, prSummaryComments, reviews int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/pulls/5/reviews":
			reviews++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":1,"state":"COMMENTED","html_url":"https://github.test/o/r/pull/5#pullrequestreview-1","commit_id":"abc"}`)
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/repos/o/r/labels/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"not found"}`)
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/labels":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"agent/reviewer"}`)
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/issues":
			createdIssues++
			var payload struct {
				Title  string   `json:"title"`
				Body   string   `json:"body"`
				Labels []string `json:"labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if !containsString(payload.Labels, reviewBacklogLabel) {
				t.Errorf("created issue labels = %v, want %s", payload.Labels, reviewBacklogLabel)
			}
			// Both fixture findings share the correctness perspective, so
			// they collapse into one checklist item (hivecommons/hive#17065).
			if !strings.Contains(payload.Body, "PR: #5") || !strings.Contains(payload.Body, "(`pkg/old.go:10`)") || !strings.Contains(payload.Body, "(`pkg/old.go:20`)") {
				t.Errorf("created issue body did not link PR/evidence: %q", payload.Body)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"number":%d,"html_url":"https://github.test/o/r/issues/%d","title":%q}`, 100+createdIssues, 100+createdIssues, payload.Title)
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/issues/5/comments":
			prSummaryComments++
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if !strings.Contains(payload.Body, reviewBacklogSummaryMarker) || !strings.Contains(payload.Body, "#101") || !strings.Contains(payload.Body, "2 follow-ups") {
				t.Errorf("summary comment missing filed issues: %q", payload.Body)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":9}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"path":%q}`, r.URL.Path)
		}
	}))
	defer srv.Close()
	c := reviewTestClient(t, srv.URL)
	c.SetReviewBacklog(func() (bool, int) { return true, 2 })

	report := reviewBacklogFixtureReport(t)
	for i := 0; i < 2; i++ {
		if _, err := WriteReviewRequest(dir, ReviewRequest{Repo: "o/r", Number: 5, Event: "comment", Body: "out-of-scope only", Agent: "reviewer", Report: report}); err != nil {
			t.Fatal(err)
		}
		c.ProcessReviewRequestsOnce(context.Background())
	}

	if reviews != 2 {
		t.Fatalf("reviews = %d, want 2 re-reviews", reviews)
	}
	if createdIssues != 1 {
		t.Fatalf("created backlog issues = %d, want one collapsed item with no duplicates on re-review", createdIssues)
	}
	if prSummaryComments != 1 {
		t.Fatalf("PR summary comments = %d, want one", prSummaryComments)
	}
}

func reviewBacklogFixtureReport(t *testing.T) string {
	t.Helper()
	report := map[string]any{
		"lane":        "review-swarm",
		"kind":        "review",
		"perspective": "correctness",
		"verdict":     "approve",
		"repo":        "o/r",
		"number":      5,
		"head_sha":    "abc",
		"summary":     "in-scope pass; adjacent defects filed separately",
		"findings": []map[string]any{
			{"title": "first adjacent defect", "severity": "medium", "summary": "first should become backlog", "file": "pkg/old.go", "line": 10, "review_scope": "out-of-scope"},
			{"title": "second adjacent defect", "severity": "high", "summary": "second should become backlog", "file": "pkg/old.go", "line": 20, "review_scope": "out-of-scope"},
		},
		"prs_opened":  []any{},
		"beads_filed": []any{},
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	if _, err := review.ValidateReport(raw); err != nil {
		t.Fatalf("fixture report invalid: %v", err)
	}
	return string(raw)
}

func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// A verdict that fails validation must refuse the WHOLE request before the
// comment is posted. Posting first and dropping the verdict afterwards left the
// PR unrecorded, so the next kick handed it back and the same comment landed
// again — actions#548 collected six duplicate notices in two hours.
func TestReviewRequestWatcher_MalformedVerdictRefusesWholeRequest(t *testing.T) {
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/reviews") {
			posts++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":1,"state":"COMMENTED"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	c := reviewTestClient(t, srv.URL)
	dir := withReviewDir(t)

	// The shape the cadence reviewer actually produced on a live hive.
	freeform := `{"repo":"o/r","pr":5,"verdict":"requires_human","summary":"duplicate of #6"}`
	path, err := WriteReviewRequest(dir, ReviewRequest{Repo: "o/r", Number: 5, Event: "comment", Agent: "reviewer", Body: "This appears to duplicate #6", Report: freeform})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessReviewRequestsOnce(context.Background())

	if posts != 0 {
		t.Fatalf("a malformed verdict must post nothing, posted %d reviews", posts)
	}
	if _, err := os.Stat(path + ".bad"); err != nil {
		t.Fatalf("malformed request must be quarantined as .bad: %v", err)
	}
	raw, err := os.ReadFile(strings.TrimSuffix(path, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("result file: %v", err)
	}
	var resp ReviewResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.OK {
		t.Fatalf("result must report failure, got %+v", resp)
	}
	for _, want := range []string{"nothing posted", "lane: is required", `"lane":"review-swarm"`} {
		if !strings.Contains(resp.Error, want) {
			t.Errorf("error %q must contain %q so the agent can fix the JSON from the result alone", resp.Error, want)
		}
	}

	// A well-formed verdict on the same PR still goes through.
	if _, err := WriteReviewRequest(dir, ReviewRequest{Repo: "o/r", Number: 5, Event: "comment", Agent: "reviewer", Body: "This appears to duplicate #6", Report: validVerdictJSON(t, "o/r", 5, "intent-alignment", "requires_human")}); err != nil {
		t.Fatal(err)
	}
	c.ProcessReviewRequestsOnce(context.Background())
	if posts != 1 {
		t.Fatalf("valid verdict must post exactly once, posted %d", posts)
	}
}

// A verdict rejected for a malformed beads_filed element must be told the
// element shape, not only that the array exists: the example's empty array left
// the reviewer guessing and it resubmitted the same bad bead six times
// (hivecommons/hive#20823).
func TestMalformedVerdictRefusalShowsListItemShapes(t *testing.T) {
	got := malformedVerdictRefusal(fmt.Errorf("beads_filed[0].type: is required; beads_filed[0].title: is required"))
	for _, want := range []string{review.VerdictSchemaExample, review.VerdictBeadFiledItemExample, review.VerdictPROpenedItemExample, "task, bug, advisory, feature"} {
		if !strings.Contains(got, want) {
			t.Errorf("refusal %q must contain %q", got, want)
		}
	}
}

// The per-head backstop: once a head carries its quota of hive reviews, a
// further top-level review from an agent is denied without touching the API,
// whatever the agent's prompt said. A new head lifts the denial.
func TestReviewRequestWatcher_PerHeadBackstop(t *testing.T) {
	head := "abc"
	posts, createdIssues, prSummaryComments := 0, 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/reviews"):
			posts++
			fmt.Fprintf(w, `{"id":%d,"state":"COMMENTED","commit_id":%q,"html_url":"https://x/pr/5#r%d"}`, posts, head, posts)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/pulls/5"):
			fmt.Fprintf(w, `{"number":5,"head":{"sha":%q}}`, head)
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues":
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/repos/o/r/labels/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"not found"}`)
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/labels":
			_, _ = io.WriteString(w, `{"name":"agent/reviewer"}`)
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/issues":
			createdIssues++
			fmt.Fprintf(w, `{"number":%d,"html_url":"https://x/issues/%d","title":"filed"}`, 100+createdIssues, 100+createdIssues)
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/issues/5/comments":
			prSummaryComments++
			_, _ = io.WriteString(w, `{"id":9}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := reviewTestClient(t, srv.URL)
	dir := withReviewDir(t)
	oldLinks := ReviewLinksPath
	ReviewLinksPath = filepath.Join(t.TempDir(), "review-links.json")
	t.Cleanup(func() { ReviewLinksPath = oldLinks })
	oldBacklog := ReviewBacklogPath
	ReviewBacklogPath = filepath.Join(t.TempDir(), reviewBacklogFile)
	t.Cleanup(func() { ReviewBacklogPath = oldBacklog })
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		{Repo: "o/r", Number: 5, HeadSHA: head, Perspective: review.PerspectiveCorrectness, Agent: "reviewer"},
	}})
	c.SetReviewCadenceLimits(func() bool { return true }, func() int { return 0 })
	c.SetReviewBacklog(func() (bool, int) { return true, 2 })

	submit := func(body, report string) (string, ReviewResponse) {
		if report == "" {
			report = validVerdictJSON(t, "o/r", 5, "correctness", "approve")
		}
		path, err := WriteReviewRequest(dir, ReviewRequest{Repo: "o/r", Number: 5, Event: "comment", Agent: "reviewer", Body: body, Report: report})
		if err != nil {
			t.Fatal(err)
		}
		c.ProcessReviewRequestsOnce(context.Background())
		raw, err := os.ReadFile(strings.TrimSuffix(path, ".json") + ".result.json")
		if err != nil {
			t.Fatal(err)
		}
		var resp ReviewResponse
		_ = json.Unmarshal(raw, &resp)
		return path, resp
	}

	if _, resp := submit("looks correct to me", ""); !resp.OK || posts != 1 {
		t.Fatalf("first review must post: %+v posts=%d", resp, posts)
	}
	links, _ := LoadReviewLinks("")
	if l := links["o/r#5"]; l.HeadSHA != head || l.HeadCount != 1 {
		t.Fatalf("ledger must carry the created review's head: %+v", l)
	}

	path, resp := submit("looks correct to me, again", reviewBacklogFixtureReport(t))
	if !resp.OK || resp.State != ReviewEventRecordVerdict || posts != 1 {
		t.Fatalf("second review on the same head must record the verdict but post nothing: %+v posts=%d", resp, posts)
	}
	if createdIssues != 1 || prSummaryComments != 1 {
		t.Fatalf("suppressed verdict should file the backlog once, both findings collapsed into one item: issues=%d summary=%d", createdIssues, prSummaryComments)
	}
	if !strings.Contains(resp.Note, "already carries 1 hive review") || !strings.Contains(resp.Note, "--revise") {
		t.Fatalf("note must explain the cap and the way out: %q", resp.Note)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("suppressed request must be consumed, not retried: %v", err)
	}

	head = "bbbbbbb000000000000000000000000000000000"
	if _, resp := submit("re-read at the new head", ""); !resp.OK || posts != 2 {
		t.Fatalf("a new head must be reviewable again: %+v posts=%d", resp, posts)
	}
	links, _ = LoadReviewLinks("")
	if l := links["o/r#5"]; l.HeadSHA != head || l.HeadCount != 1 || l.Count != 2 {
		t.Fatalf("ledger must reset the per-head count on a new head: %+v", l)
	}

	// Non-combined mode allows one review per perspective.
	c.SetReviewCadenceLimits(func() bool { return false }, func() int { return 0 })
	if _, resp := submit("security perspective", ""); !resp.OK || posts != 3 {
		t.Fatalf("non-combined must allow up to one per perspective: %+v posts=%d", resp, posts)
	}
	// Negative disables the backstop entirely.
	c.SetReviewCadenceLimits(func() bool { return true }, func() int { return -1 })
	if _, resp := submit("backstop off", ""); !resp.OK || posts != 4 {
		t.Fatalf("negative cap must disable the backstop: %+v posts=%d", resp, posts)
	}
}
