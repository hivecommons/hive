package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// newIssueMockServer mocks GET /issues (dedupe list) and POST /issues (create)
// plus label ensure endpoints. existingTitle, when non-empty, is returned by
// the list as an open issue titled exactly that. created counts POST /issues.
// failCreates, when >0, makes the first N create attempts return 502.
func newIssueMockServer(t *testing.T, existingTitle string, created *int, failCreates *int, commented *int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/comments"):
			if commented != nil {
				*commented++
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":1}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			if existingTitle != "" {
				b, _ := json.Marshal([]map[string]any{{
					"number": 7, "title": existingTitle,
					"html_url": "https://github.example/o/r/issues/7",
				}})
				_, _ = w.Write(b)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			if failCreates != nil && *failCreates > 0 {
				*failCreates--
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if created != nil {
				*created++
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":990099,"number":99,"html_url":"https://github.example/o/r/issues/99"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func issueTestClient(t *testing.T, srvURL string) *Client {
	t.Helper()
	c := testClient(t, srvURL)
	c.issueAuthz = func(agent string, uid int, kind string) error { return nil }
	return c
}

func writeRateLimitResponse(w http.ResponseWriter, reset time.Time) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-RateLimit-Remaining", "0")
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
	w.WriteHeader(http.StatusForbidden)
	_, _ = io.WriteString(w, `{"message":"API rate limit exceeded"}`)
}

func writeTooManyRequestsResponse(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", "60")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = io.WriteString(w, `{"message":"too many requests"}`)
}

func withIssueDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := issueRequestDirForTest
	issueRequestDirForTest = dir
	t.Cleanup(func() { issueRequestDirForTest = old })
	// The #9840 split-parent ledger is process-global state on /data; keep
	// each watcher test's writes in its own temp dir.
	oldLedger := SplitParentsPath
	SplitParentsPath = filepath.Join(dir, SplitParentsFile)
	t.Cleanup(func() { SplitParentsPath = oldLedger })
	return dir
}

// End-to-end: a request file becomes an issue, is consumed, result written.
func TestIssueRequestWatcher_CreatesAndConsumes(t *testing.T) {
	created := 0
	srv := newIssueMockServer(t, "", &created, nil, nil)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[sec-check] High: CVE-2026-1", Body: "detail — additional report details",
		Labels: []string{"agent/security"}, Agent: "sec-check",
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if created != 1 {
		t.Fatalf("expected 1 issue created, got %d", created)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("request file should be removed after success")
	}
	var res IssueResponse
	b, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("result file missing: %v", err)
	}
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Number != 99 || res.AlreadyExisted {
		t.Errorf("unexpected result: %+v", res)
	}
}

// Idempotency: an open issue with the identical title is reused, not duplicated.
// This is the guard against the "create timed out but actually landed" ambiguity
// and against watcher crash between create and request-file removal.
func TestIssueRequestWatcher_DedupesByTitle(t *testing.T) {
	created := 0
	srv := newIssueMockServer(t, "[sec-check] already filed", &created, nil, nil)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[sec-check] already filed", Body: "detail — additional report details", Agent: "sec-check",
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if created != 0 {
		t.Fatalf("expected 0 issues created (dedupe), got %d", created)
	}
	var res IssueResponse
	b, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("result file missing: %v", err)
	}
	_ = json.Unmarshal(b, &res)
	if !res.OK || !res.AlreadyExisted || res.Number != 7 {
		t.Errorf("expected reuse of issue 7, got %+v", res)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("request should be consumed on reuse")
	}
}

// Transient failure: request survives, error recorded, retried after backoff,
// then succeeds.
func TestIssueRequestWatcher_RetriesTransientFailure(t *testing.T) {
	created := 0
	fails := 1
	srv := newIssueMockServer(t, "", &created, &fails, nil)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] flaky forge", Body: "x — additional report details", Agent: "scanner",
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	clock := func() time.Time { return now }
	c.processIssueRequests(context.Background(), clock)
	if created != 0 {
		t.Fatalf("first attempt should have failed")
	}
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("request must survive a transient failure: %v", err)
	}
	// Within backoff: skipped.
	c.processIssueRequests(context.Background(), clock)
	if created != 0 {
		t.Fatalf("retry should be suppressed inside the backoff window")
	}
	// After backoff: retried and succeeds.
	now = now.Add(issueRetryBase + time.Second)
	c.processIssueRequests(context.Background(), clock)
	if created != 1 {
		t.Fatalf("expected creation on post-backoff retry, got %d", created)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("request should be consumed after eventual success")
	}
}

// Give-up horizon: a request failing past issueRequestMaxAge is quarantined
// as .failed and never retried again.
func TestIssueRequestWatcher_QuarantinesAfterMaxAge(t *testing.T) {
	created := 0
	fails := 1000
	srv := newIssueMockServer(t, "", &created, &fails, nil)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] never lands", Body: "x — additional report details", Agent: "scanner",
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	clock := func() time.Time { return now }
	c.processIssueRequests(context.Background(), clock) // first failure, starts the clock
	now = now.Add(issueRequestMaxAge + time.Hour)
	c.processIssueRequests(context.Background(), clock) // exceeds horizon → quarantine

	if _, err := os.Stat(reqPath + ".failed"); err != nil {
		t.Fatalf("expected .failed quarantine: %v", err)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("original request should be renamed away")
	}
}

// Malformed requests (bad JSON, missing fields, unknown kind) are quarantined
// as .bad immediately — they can never succeed, so they must never retry.
func TestIssueRequestWatcher_QuarantinesMalformed(t *testing.T) {
	srv := newIssueMockServer(t, "", nil, nil, nil)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	badJSON := dir + "/agent-1.json"
	_ = os.WriteFile(badJSON, []byte("{not json"), 0o644)
	ageForQuarantine(t, badJSON)
	noTitle, _ := WriteIssueRequest(dir, IssueRequest{Repo: "o/r", Agent: "a"})
	badKind, _ := WriteIssueRequest(dir, IssueRequest{Kind: "wat", Repo: "o/r", Title: "t", Agent: "a"})
	noNumber, _ := WriteIssueRequest(dir, IssueRequest{Kind: "comment", Repo: "o/r", Body: "b", Agent: "a"})

	c.ProcessIssueRequestsOnce(context.Background())

	for _, p := range []string{badJSON, noTitle, badKind, noNumber} {
		if _, err := os.Stat(p + ".bad"); err != nil {
			t.Errorf("expected %s.bad quarantine: %v", p, err)
		}
	}
}

func TestIssueRequestWatcher_RejectsMalformedIssueContent(t *testing.T) {
	tests := []struct {
		name        string
		title       string
		body        string
		wantBad     bool
		errorSubstr string
	}{
		{
			name:        "unsubstituted title placeholder",
			title:       "[scanner] <specific description>",
			body:        "## Finding\n\nThe scanner found a concrete defect.\n\n## Recommendation\n\nFix it.",
			wantBad:     true,
			errorSubstr: "unsubstituted template placeholder",
		},
		{
			name:        "unsubstituted body placeholder",
			title:       "[scanner] concrete defect",
			body:        "## Finding\n\n<analysis>\n\n## Recommendation\n\n<fix>",
			wantBad:     true,
			errorSubstr: "unsubstituted template placeholder",
		},
		{
			name:        "unchosen priority option list (#7898)",
			title:       "[quality] proxy attribution branches untested",
			body:        "## Finding\n\nhandleTransparentTLS's UID attribution has no tests.\n\n## Recommendation\n\nAdd them.\n\n## Priority\n- Impact: high/medium/low\n- Effort: high/medium/low",
			wantBad:     true,
			errorSubstr: "option list unchosen",
		},
		{
			name:    "a chosen priority is legitimate",
			title:   "[quality] proxy attribution branches untested",
			body:    "## Finding\n\nhandleTransparentTLS's UID attribution has no tests.\n\n## Recommendation\n\nAdd them.\n\n## Priority\n- Impact: high\n- Effort: low",
			wantBad: false,
		},
		{
			name:        "mis-escaped markdown newlines",
			title:       "[scanner] concrete defect",
			body:        `## Finding\n\nDetails of the defect.\n\n## Recommendation\n\nFix it.`,
			wantBad:     true,
			errorSubstr: "literal newline escape sequences",
		},
		{
			name:    "generic type parameter is legitimate",
			title:   "[scanner] generic type docs",
			body:    "## Finding\n\nThe API documents Foo<T> but not Foo<U>.\n\n## Recommendation\n\nClarify the type parameter.",
			wantBad: false,
		},
		{
			name:    "autolinked URL is legitimate",
			title:   "[scanner] reference link",
			body:    "## Finding\n\nSee <https://example.com/path?q=1> for the upstream behavior.\n\n## Recommendation\n\nMatch it.",
			wantBad: false,
		},
		{
			name:    "html tag with attribute is legitimate",
			title:   "[scanner] collapsible details",
			body:    "## Finding\n\n<details open>\n<summary>Logs</summary>\nConcrete diagnostic output.\n</details>\n\n## Recommendation\n\nRead the logs.",
			wantBad: false,
		},
		{
			name:  "literal newline escape in fenced code is legitimate",
			title: "[scanner] parser docs",
			body:  "## Finding\n\nThe docs should show the escaped newline in code:\n\n```go\nfmt.Println(\"\\\\n\")\n```\n\n## Recommendation\n\nKeep the code sample.",
		},
		{
			name:    "ordinary multiline body is legitimate",
			title:   "[scanner] concrete multiline report",
			body:    "## Finding\n\nA concrete finding spans multiple paragraphs.\n\n## Recommendation\n\nApply the described fix.",
			wantBad: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			created := 0
			srv := newIssueMockServer(t, "", &created, nil, nil)
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			dir := withIssueDir(t)

			reqPath, err := WriteIssueRequest(dir, IssueRequest{
				Repo: "o/r", Title: tt.title, Body: tt.body, Agent: "scanner",
			})
			if err != nil {
				t.Fatal(err)
			}

			c.ProcessIssueRequestsOnce(context.Background())

			if tt.wantBad {
				if created != 0 {
					t.Fatalf("malformed request created %d issues", created)
				}
				if _, err := os.Stat(reqPath + ".bad"); err != nil {
					t.Fatalf("malformed request should be quarantined as .bad: %v", err)
				}
				b, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
				if err != nil {
					t.Fatalf("result file missing: %v", err)
				}
				var res IssueResponse
				if err := json.Unmarshal(b, &res); err != nil {
					t.Fatal(err)
				}
				if res.OK || !strings.Contains(res.Error, tt.errorSubstr) {
					t.Fatalf("unexpected result: %+v, want error containing %q", res, tt.errorSubstr)
				}
				return
			}

			if created != 1 {
				t.Fatalf("legitimate request should create exactly one issue, got %d", created)
			}
			if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
				t.Fatalf("legitimate request should be consumed, stat err=%v", err)
			}
		})
	}
}

// Policy: a nil authorizer fails closed; a denying authorizer quarantines
// as .denied. Neither creates anything.
func TestIssueRequestWatcher_AuthzFailsClosed(t *testing.T) {
	created := 0
	srv := newIssueMockServer(t, "", &created, nil, nil)
	defer srv.Close()
	dir := withIssueDir(t)

	// nil authorizer
	c := testClient(t, srv.URL)
	c.issueAuthz = nil
	p1, _ := WriteIssueRequest(dir, IssueRequest{Repo: "o/r", Title: "a valid finding", Body: "A detailed report of the observed defect.", Agent: "a"})
	c.ProcessIssueRequestsOnce(context.Background())
	if _, err := os.Stat(p1 + ".denied"); err != nil {
		t.Fatalf("nil authorizer must deny: %v", err)
	}

	// explicit denial (e.g. advisory-mode agent)
	c2 := testClient(t, srv.URL)
	c2.issueAuthz = func(agent string, uid int, kind string) error {
		return errors.New("agent is advisory-only")
	}
	p2, _ := WriteIssueRequest(dir, IssueRequest{Repo: "o/r", Title: "a valid finding", Body: "A detailed report of the observed defect.", Agent: "a"})
	c2.ProcessIssueRequestsOnce(context.Background())
	if _, err := os.Stat(p2 + ".denied"); err != nil {
		t.Fatalf("denial must quarantine: %v", err)
	}
	if created != 0 {
		t.Fatalf("nothing should be created under denial, got %d", created)
	}
}

// Comments: kind=comment posts to the comments endpoint and is consumed.
func TestIssueRequestWatcher_PostsComment(t *testing.T) {
	commented := 0
	srv := newIssueMockServer(t, "", nil, nil, &commented)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 41, Body: "triage note", Agent: "quality",
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if commented != 1 {
		t.Fatalf("expected 1 comment, got %d", commented)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("comment request should be consumed")
	}
}

// The authorizer receives the kind, so issue-vs-comment policy can differ.
func TestIssueRequestWatcher_AuthzSeesKind(t *testing.T) {
	srv := newIssueMockServer(t, "", nil, nil, nil)
	defer srv.Close()
	c := testClient(t, srv.URL)
	var seen []string
	c.issueAuthz = func(agent string, uid int, kind string) error {
		seen = append(seen, kind)
		return errors.New("deny to stop processing")
	}
	dir := withIssueDir(t)
	_, _ = WriteIssueRequest(dir, IssueRequest{Repo: "o/r", Title: "a valid finding", Body: "A detailed report of the observed defect.", Agent: "a"})
	_, _ = WriteIssueRequest(dir, IssueRequest{Kind: "comment", Repo: "o/r", Number: 3, Body: "b", Agent: "a"})

	c.ProcessIssueRequestsOnce(context.Background())

	got := strings.Join(seen, ",")
	if !strings.Contains(got, "issue") || !strings.Contains(got, "comment") {
		t.Fatalf("authorizer should see both kinds, saw %q", got)
	}
}

// StartIssueRequestWatcher lifecycle: nil client is a no-op, the ticker loop
// drives processing, and ctx cancel stops it.
func TestIssueRequestWatcher_StartLoop(t *testing.T) {
	var nilClient *Client
	nilClient.StartIssueRequestWatcher(context.Background(), nil, nil) // must not panic
	nilClient.ProcessIssueRequestsOnce(context.Background())           // must not panic

	// The watcher goroutine processes concurrently with this test, so the
	// counter must be atomic (the shared newIssueMockServer uses a plain int).
	var created atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			created.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":990099,"number":99,"html_url":"https://github.example/o/r/issues/99"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	oldInterval := issueRequestPollInterval
	issueRequestPollInterval = 20 * time.Millisecond
	t.Cleanup(func() { issueRequestPollInterval = oldInterval })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := c.StartIssueRequestWatcher(ctx, func(agent string, uid int, kind string) error { return nil }, nil)
	drainAfter(t, cancel, done)

	if _, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[sec-check] via ticker", Body: "b — additional report details", Agent: "sec-check",
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for created.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := created.Load(); got != 1 {
		t.Fatalf("ticker loop never processed the request (created=%d)", got)
	}
	cancel() // loop exit path
	<-done
}

// The watcher disables itself (no panic, no goroutine) when the request dir
// cannot be created.
func TestIssueRequestWatcher_StartWithUncreatableDir(t *testing.T) {
	srv := newIssueMockServer(t, "", nil, nil, nil)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)

	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := issueRequestDirForTest
	issueRequestDirForTest = filepath.Join(blocker, "issue-requests")
	t.Cleanup(func() { issueRequestDirForTest = old })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := c.StartIssueRequestWatcher(ctx, nil, nil) // must return without panicking
	<-done
}

// The production path constant is used when no test override is set.
func TestIssueRequestDirDefault(t *testing.T) {
	old := issueRequestDirForTest
	issueRequestDirForTest = ""
	t.Cleanup(func() { issueRequestDirForTest = old })
	if got := issueRequestDir(); got != IssueRequestDir {
		t.Fatalf("issueRequestDir() = %q, want %q", got, IssueRequestDir)
	}
}

// WriteIssueRequest surfaces failures instead of losing the request silently.
func TestWriteIssueRequest_Errors(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteIssueRequest(filepath.Join(blocker, "sub"), IssueRequest{
		Repo: "o/r", Title: "t", Agent: "a",
	}); err == nil {
		t.Fatal("expected error when request dir cannot be created")
	}
}

// CreateIssue input validation and degraded-path behavior.
func TestCreateIssue_ValidationAndDegradedPaths(t *testing.T) {
	var nilClient *Client
	if _, err := nilClient.CreateIssue(context.Background(), CreateIssueRequest{Repo: "o/r", Title: "t", Body: "b", Origin: "governor"}); !errors.Is(err, ErrNoGitHubClient) {
		t.Fatalf("nil client: want ErrNoGitHubClient, got %v", err)
	}

	created := 0
	srv := newIssueMockServer(t, "", &created, nil, nil)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)

	if _, err := c.CreateIssue(context.Background(), CreateIssueRequest{Repo: "o/r", Title: "   ", Body: "b", Origin: "governor"}); err == nil {
		t.Fatal("blank title must be rejected")
	}

	// Blank labels are skipped, usable ones attached; create succeeds.
	res, err := c.CreateIssue(context.Background(), CreateIssueRequest{Repo: "o/r", Title: "with labels", Body: "b", Labels: []string{" ", "security"}, Origin: "governor"})
	if err != nil || res.Number != 99 {
		t.Fatalf("create with labels: res=%+v err=%v", res, err)
	}
}

func TestCreateIssue_DedupeRetryableFailureFailsClosed(t *testing.T) {
	// Keep this test's rate-limit readings out of the shared core snapshot.
	resetRESTAccountingForTest(t, time.Now())

	// This test answers a real client with a rate-limit refusal, which arms
	// the process-wide slow-start pacing ledger (#7439); clear it so later
	// tests in the binary are not spaced ~2s per request.
	t.Cleanup(ResetRateLimitPacingForTest)
	created := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"): // dedupe list
			writeRateLimitResponse(w, time.Now().Add(time.Hour))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			created++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":123,"html_url":"https://github.example/o/r/issues/123"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)

	if _, err := c.CreateIssue(context.Background(), CreateIssueRequest{Repo: "o/r", Title: "finding", Body: "body", Origin: "governor"}); err == nil || !isRetryableGitHubError(err) {
		t.Fatalf("dedupe rate limit must return retryable error, got %v", err)
	}
	if created != 0 {
		t.Fatalf("retryable dedupe failure must not create blind issue, got %d creates", created)
	}
}

func TestCreateIssue_DedupeTooManyRequestsFailsClosed(t *testing.T) {
	// This test answers a real client with a rate-limit refusal, which arms
	// the process-wide slow-start pacing ledger (#7439); clear it so later
	// tests in the binary are not spaced ~2s per request.
	t.Cleanup(ResetRateLimitPacingForTest)
	created := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			writeTooManyRequestsResponse(w)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			created++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":123,"html_url":"https://github.example/o/r/issues/123"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)

	if _, err := c.CreateIssue(context.Background(), CreateIssueRequest{Repo: "o/r", Title: "finding", Body: "body", Origin: "governor"}); err == nil || !isRetryableGitHubError(err) {
		t.Fatalf("dedupe 429 must return retryable error, got %v", err)
	}
	if created != 0 {
		t.Fatalf("429 dedupe failure must not create blind issue, got %d creates", created)
	}
}

func TestCreateIssue_LabelEnsureRetryableFailureFailsClosed(t *testing.T) {
	// Keep this test's rate-limit readings out of the shared core snapshot.
	resetRESTAccountingForTest(t, time.Now())

	// This test answers a real client with a rate-limit refusal, which arms
	// the process-wide slow-start pacing ledger (#7439); clear it so later
	// tests in the binary are not spaced ~2s per request.
	t.Cleanup(ResetRateLimitPacingForTest)
	created := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/"):
			writeRateLimitResponse(w, time.Now().Add(time.Hour))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			created++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":123,"html_url":"https://github.example/o/r/issues/123"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)

	if _, err := c.CreateIssue(context.Background(), CreateIssueRequest{Repo: "o/r", Title: "finding", Body: "body", Labels: []string{"agent/quality"}, Origin: "governor"}); err == nil || !isRetryableGitHubError(err) {
		t.Fatalf("label rate limit must return retryable error, got %v", err)
	}
	if created != 0 {
		t.Fatalf("retryable label failure must not create degraded issue, got %d creates", created)
	}
}

func TestCreateIssue_LabelEnsureConcurrentCreateKeepsLabel(t *testing.T) {
	created := 0
	labelGets := 0
	var createLabels []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/"):
			labelGets++
			if labelGets == 1 {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"agent/quality"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"message":"Validation Failed"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			created++
			var body struct {
				Labels []string `json:"labels"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode issue create body: %v", err)
			}
			createLabels = append(createLabels, body.Labels...)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":123,"html_url":"https://github.example/o/r/issues/123"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)

	res, err := c.CreateIssue(context.Background(), CreateIssueRequest{Repo: "o/r", Title: "finding", Body: "body", Labels: []string{"agent/quality"}, Origin: "governor"})
	if err != nil {
		t.Fatalf("concurrent label creation should keep label: %v", err)
	}
	if created != 1 || res.Number != 123 || strings.Join(createLabels, ",") != "agent/quality" {
		t.Fatalf("unexpected create result: created=%d labels=%v res=%+v", created, createLabels, res)
	}
}

func TestCreateIssue_LabelEnsureTerminalFailureCreatesWithoutLabel(t *testing.T) {
	created := 0
	var createLabels []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"message":"Validation Failed"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			created++
			var body struct {
				Labels []string `json:"labels"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode issue create body: %v", err)
			}
			createLabels = append(createLabels, body.Labels...)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":123,"html_url":"https://github.example/o/r/issues/123"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)

	res, err := c.CreateIssue(context.Background(), CreateIssueRequest{Repo: "o/r", Title: "finding", Body: "body", Labels: []string{"bad label"}, Origin: "governor"})
	if err != nil {
		t.Fatalf("terminal label ensure failure should create without label: %v", err)
	}
	// The bad label is dropped; the non-lane origin/* label survives because a
	// 422 on an origin create means another writer defined it first.
	if created != 1 || res.Number != 123 || strings.Join(createLabels, ",") != "origin/governor" {
		t.Fatalf("unexpected create result: created=%d labels=%v res=%+v", created, createLabels, res)
	}
}

func TestIssueRequestWatcher_RateLimitBackoffUsesReset(t *testing.T) {
	// Keep this test's rate-limit readings out of the shared core snapshot.
	resetRESTAccountingForTest(t, time.Now())

	// This test answers a real client with a rate-limit refusal, which arms
	// the process-wide slow-start pacing ledger (#7439); clear it so later
	// tests in the binary are not spaced ~2s per request.
	t.Cleanup(ResetRateLimitPacingForTest)
	created := 0
	reset := time.Now().Add(2 * time.Minute).Truncate(time.Second)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			writeRateLimitResponse(w, reset)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			created++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":123,"html_url":"https://github.example/o/r/issues/123"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, IssueRequest{Repo: "o/r", Title: "rate limited", Body: "body — additional report details", Agent: "quality"})
	if err != nil {
		t.Fatal(err)
	}
	now := reset.Add(-2 * time.Minute)
	clock := func() time.Time { return now }

	c.processIssueRequests(context.Background(), clock)
	if created != 0 {
		t.Fatalf("rate-limited dedupe must not create, got %d creates", created)
	}
	st := c.issueRetries[reqPath]
	if st == nil {
		t.Fatal("expected retry state")
	}
	if st.nextTry.Before(reset) {
		t.Fatalf("rate-limit backoff should wait until reset: nextTry=%s reset=%s", st.nextTry, reset)
	}
}

// A "claim" request applies the hive/claimed-by-<agent> label and audits
// agent_issue_claimed (App bots can't be assignees, so ownership = a label).
func TestIssueRequestWatcher_ClaimAppliesLabelAndAudits(t *testing.T) {
	labeled := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/42" {
			_, _ = io.WriteString(w, `{"number":42,"labels":[]}`)
			return
		}
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels") {
			labeled++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"name":"hive/claimed-by-scanner"}]`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	var gotAction, gotDetail string
	c.SetAttributionAudit(func(action, detail, agent string) { gotAction, gotDetail = action, detail })

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Kind: "claim", Repo: "o/r", Number: 42, Agent: "scanner",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())

	if labeled != 1 {
		t.Fatalf("expected 1 label add, got %d", labeled)
	}
	if gotAction != AuditActionIssueClaimed {
		t.Errorf("audit action = %q, want %q", gotAction, AuditActionIssueClaimed)
	}
	if !strings.Contains(gotDetail, "number=42") {
		t.Errorf("audit detail missing number: %q", gotDetail)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("claim request should be consumed on success")
	}
}

func TestIssueRequestWatcher_ClaimLookupFailureRetriesWithoutWriting(t *testing.T) {
	writes := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/42" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		writes++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Kind: "claim", Repo: "o/r", Number: 42, Agent: "scanner",
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if writes != 0 {
		t.Fatalf("claim lookup failure performed %d write requests", writes)
	}
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("claim request should remain queued for retry: %v", err)
	}
	if _, err := os.Stat(reqPath + ".result"); !os.IsNotExist(err) {
		t.Fatalf("lookup failure wrote result file: %v", err)
	}
}

// A claim request missing number/agent is quarantined, not retried forever.
func TestIssueRequestWatcher_ClaimMalformed(t *testing.T) {
	c := issueTestClient(t, "http://127.0.0.1:0")
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, IssueRequest{Kind: "claim", Repo: "o/r", Agent: "scanner"}) // no number
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())
	if _, err := os.Stat(reqPath + ".bad"); err != nil {
		t.Errorf("malformed claim should be quarantined as .bad")
	}
}

// newIssueMockServerWithSubIssues extends newIssueMockServer's create/dedupe
// handling with the sub-issues link endpoint (#9435), recording each
// POST .../issues/{parent}/sub_issues so a test can assert the child got
// linked to the right parent.
func newIssueMockServerWithSubIssues(t *testing.T, created *int, linkedParents *[]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/sub_issues"):
			if linkedParents != nil {
				*linkedParents = append(*linkedParents, r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":1}`)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			if created != nil {
				*created++
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":990099,"number":99,"html_url":"https://github.example/o/r/issues/99"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// An "issue" request carrying a parent links the created child as a GitHub
// sub-issue of that parent (#9435): the watcher must call the created
// issue's numeric ID (990099, from the mock create response), not its
// repo-scoped number (99), as sub_issue_id.
func TestIssueRequestWatcher_LinksParentSubIssue(t *testing.T) {
	created := 0
	var linkedParents []string
	srv := newIssueMockServerWithSubIssues(t, &created, &linkedParents)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] split child", Body: "Part of #100 — additional report details", Agent: "scanner", Parent: 100,
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if created != 1 {
		t.Fatalf("expected 1 issue created, got %d", created)
	}
	if len(linkedParents) != 1 || !strings.HasSuffix(linkedParents[0], "/issues/100/sub_issues") {
		t.Fatalf("expected one sub-issue link against parent 100, got %v", linkedParents)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("request file should be removed after success")
	}

	resultData, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("reading result file: %v", err)
	}
	var resp IssueResponse
	if err := json.Unmarshal(resultData, &resp); err != nil {
		t.Fatalf("unmarshaling result: %v", err)
	}
	if !resp.OK || !resp.ParentLinked {
		t.Fatalf("expected OK result with ParentLinked=true, got %+v", resp)
	}
	// #9840: the relay-made link is remembered so the child can inherit the
	// parent's acknowledgement.
	children, err := LoadSplitParents(SplitParentsPath)
	if err != nil {
		t.Fatalf("LoadSplitParents: %v", err)
	}
	if got := splitParentOf(children, "o/r", 99); got != 100 {
		t.Fatalf("split-parent ledger: parent of o/r#99 = %d, want 100 (%+v)", got, children)
	}
}

// A sub-issue request with no parent field never calls the link endpoint.
func TestIssueRequestWatcher_NoParent_NoSubIssueCall(t *testing.T) {
	created := 0
	var linkedParents []string
	srv := newIssueMockServerWithSubIssues(t, &created, &linkedParents)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	_, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] standalone", Body: "no parent here — additional report details", Agent: "scanner",
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if created != 1 {
		t.Fatalf("expected 1 issue created, got %d", created)
	}
	if len(linkedParents) != 0 {
		t.Fatalf("expected no sub-issue link calls, got %v", linkedParents)
	}
}

// A parent-link failure (e.g. GitHub's sub-issue cap) is logged and recorded
// on the result, but the child issue creation still succeeds and the request
// is consumed like any other successful create.
func TestIssueRequestWatcher_ParentLinkFailureDoesNotFailCreate(t *testing.T) {
	created := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/sub_issues"):
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"message":"Maximum number of sub-issues reached"}`)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			created++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":990099,"number":99,"html_url":"https://github.example/o/r/issues/99"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Repo: "o/r", Title: "[scanner] split child", Body: "Part of #100 — additional report details", Agent: "scanner", Parent: 100,
	})
	if err != nil {
		t.Fatal(err)
	}

	c.ProcessIssueRequestsOnce(context.Background())

	if created != 1 {
		t.Fatalf("expected 1 issue created despite link failure, got %d", created)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("request file should still be consumed when only the sub-issue link fails")
	}

	resultData, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("reading result file: %v", err)
	}
	var resp IssueResponse
	if err := json.Unmarshal(resultData, &resp); err != nil {
		t.Fatalf("unmarshaling result: %v", err)
	}
	if !resp.OK {
		t.Fatalf("expected OK=true even though the sub-issue link failed, got %+v", resp)
	}
	if resp.ParentLinked {
		t.Fatalf("expected ParentLinked=false on link failure")
	}
	if resp.ParentLinkError == "" {
		t.Fatalf("expected ParentLinkError to be populated on link failure")
	}
}

// The central helper is where issue provenance is normalized: agent lanes use
// exactly one agent/<lane> label with any bare lane label stripped; non-lane
// origins still use origin/<source>.
func TestCreateIssue_InjectsExactlyOneOriginLabel(t *testing.T) {
	var createLabels [][]string
	var labelColors []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			var body struct {
				Name  string `json:"name"`
				Color string `json:"color"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if strings.HasPrefix(body.Name, "origin/") {
				labelColors = append(labelColors, body.Color)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"`+body.Name+`","color":"`+body.Color+`"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			var body struct {
				Labels []string `json:"labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			createLabels = append(createLabels, body.Labels)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":7,"html_url":"https://github.example/o/r/issues/7"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	ctx := context.Background()

	if _, err := c.CreateIssue(ctx, CreateIssueRequest{Repo: "o/r", Title: "finding", Body: "body"}); !errors.Is(err, ErrOriginRequired) {
		t.Fatalf("missing origin must be rejected before any write, got %v", err)
	}
	if len(createLabels) != 0 {
		t.Fatalf("issue created without origin: %v", createLabels)
	}
	if _, err := c.CreateIssue(ctx, CreateIssueRequest{Repo: "o/r", Title: "finding", Body: "body", Labels: []string{"agent/scanner", "scanner", "kind/bug"}, Origin: "scanner"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateIssue(ctx, CreateIssueRequest{Repo: "o/r", Title: "finding", Body: "body", Labels: []string{"origin/dashboard", "origin/forge", "agent/scanner", "scanner"}, Origin: "scanner"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"agent/scanner,kind/bug", "origin/dashboard,agent/scanner"}
	for i, labels := range createLabels {
		if strings.Join(labels, ",") != want[i] {
			t.Fatalf("create %d labels = %v, want %s", i, labels, want[i])
		}
	}
	if strings.Join(labelColors, ",") != OriginLabelColor {
		t.Fatalf("origin label colours = %v", labelColors)
	}
}

// Agent lane provenance is a gate: retryable failure ensuring agent/<lane>
// still fails closed so the request stays queued.
func TestCreateIssue_AgentLabelEnsureAllowsFilingWhenPresent(t *testing.T) {
	var createLabels [][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/agent/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"agent/scanner"}`)
		case strings.Contains(r.URL.Path, "/labels"):
			w.WriteHeader(http.StatusBadGateway)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			var body struct {
				Labels []string `json:"labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			createLabels = append(createLabels, body.Labels)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":9,"html_url":"https://github.example/o/r/issues/9"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)

	res, err := c.CreateIssue(context.Background(), CreateIssueRequest{Repo: "o/r", Title: "finding", Body: "body", Labels: []string{"agent/scanner"}, Origin: "scanner"})
	if err != nil || res.Number != 9 {
		t.Fatalf("agent label present should allow filing: res=%+v err=%v", res, err)
	}
	if len(createLabels) != 1 || strings.Join(createLabels[0], ",") != "agent/scanner" {
		t.Fatalf("labels = %v, want the agent author-kind label only", createLabels)
	}
}

// #14360: no_consolidate_reason round-trips through the request file and the
// watcher echoes it as consolidation_skipped_reason on the result.
func TestIssueRequestWatcher_NoConsolidateReason(t *testing.T) {
	tests := []struct {
		name       string
		reason     string
		wantReason string
	}{
		{name: "no reason leaves the result unmarked", reason: "", wantReason: ""},
		{name: "reason is recorded in the result", reason: "unrelated code change", wantReason: "unrelated code change"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			created := 0
			srv := newIssueMockServer(t, "", &created, nil, nil)
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			dir := withIssueDir(t)

			reqPath, err := WriteIssueRequest(dir, IssueRequest{
				Repo: "o/r", Title: "Fix capture path", Body: "detail — additional report details", Agent: "scanner",
				NoConsolidateReason: tt.reason,
			})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(reqPath)
			if err != nil {
				t.Fatal(err)
			}
			var got IssueRequest
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.NoConsolidateReason != tt.reason {
				t.Errorf("request round-trip reason = %q, want %q", got.NoConsolidateReason, tt.reason)
			}

			c.ProcessIssueRequestsOnce(context.Background())

			if created != 1 {
				t.Fatalf("expected 1 issue created, got %d", created)
			}
			b, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
			if err != nil {
				t.Fatalf("result file missing: %v", err)
			}
			var res IssueResponse
			if err := json.Unmarshal(b, &res); err != nil {
				t.Fatal(err)
			}
			if !res.OK || res.Consolidated || res.ConsolidationSkippedReason != tt.wantReason {
				t.Errorf("unexpected result: %+v", res)
			}
		})
	}
}

// issueCloseRequestServer is a GitHub stand-in for a relay "close" request
// on item 12 of o/r. payload is what the issue read returns; the first
// failReads reads answer 500 instead, and with missing set every read
// answers 404. It counts the issue reads, every other read (lookups), the
// closes (PATCH) and every other write.
type issueCloseRequestServer struct {
	payload   map[string]any
	failReads int64
	missing   bool
	reads     atomic.Int64
	lookups   atomic.Int64
	closes    atomic.Int64
	writes    atomic.Int64
}

func (s *issueCloseRequestServer) handler(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/12":
		n := s.reads.Add(1)
		if s.missing {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if n <= s.failReads {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(s.payload)
	case r.Method == http.MethodGet:
		s.lookups.Add(1)
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/issues/12":
		s.closes.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 12, "state": "closed"})
	default:
		s.writes.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}
}

// issueCloseRequestPayload is an open item 12 filed by a person, with the
// given sub-issue summary (nil for none), as an issue or a pull request.
func issueCloseRequestPayload(summary map[string]any, pullRequest bool) map[string]any {
	out := map[string]any{"number": 12, "state": "open", "title": "Tidy the sweep", "user": map[string]any{"login": "owner", "type": "User"}}
	if summary != nil {
		out["sub_issues_summary"] = summary
	}
	if pullRequest {
		out["pull_request"] = map[string]any{"url": "https://api.github.example/repos/o/r/pulls/12"}
	}
	return out
}

func readIssueCloseRequestResult(t *testing.T, reqPath string) IssueResponse {
	t.Helper()
	b, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("result file missing: %v", err)
	}
	var res IssueResponse
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// An agent may not close an issue that still has an open sub-issue: the
// request is refused with a reason the agent can read, parked as .denied
// and never retried, and nothing is written on the issue. An override
// reason does not lift the refusal. Before the fix both requests closed
// the issue.
func TestIssueRequestWatcher_CloseRefusedForIssueWithOpenSubIssues(t *testing.T) {
	tests := []struct {
		name     string
		override string
		summary  map[string]any
		wantText string
	}{
		{name: "two of three sub-issues open", summary: map[string]any{"total": 3, "completed": 1, "percent_completed": 33}, wantText: "o/r#12 has 2 open sub-issues,"},
		{name: "one sub-issue open", summary: map[string]any{"total": 1, "completed": 0, "percent_completed": 0}, wantText: "o/r#12 has 1 open sub-issue,"},
		{name: "override reason does not lift it", override: "duplicate of another report", summary: map[string]any{"total": 3, "completed": 1, "percent_completed": 33}, wantText: "o/r#12 has 2 open sub-issues,"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &issueCloseRequestServer{payload: issueCloseRequestPayload(tt.summary, false)}
			srv := httptest.NewServer(http.HandlerFunc(stub.handler))
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			dir := withIssueDir(t)
			reqPath, err := WriteIssueRequest(dir, IssueRequest{Kind: "close", Repo: "o/r", Number: 12, Agent: "scanner", OverrideReason: tt.override})
			if err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
			clock := func() time.Time { return now }

			c.processIssueRequests(context.Background(), clock)

			if got := stub.closes.Load(); got != 0 {
				t.Fatalf("issue with open sub-issues was closed (%d PATCH)", got)
			}
			if got := stub.writes.Load(); got != 0 {
				t.Fatalf("writes on the refused issue = %d, want none", got)
			}
			if _, err := os.Stat(reqPath + ".denied"); err != nil {
				t.Fatalf("refused close must be parked as .denied: %v", err)
			}
			if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
				t.Fatalf("refused request must leave the queue, stat err=%v", err)
			}
			res := readIssueCloseRequestResult(t, reqPath)
			if res.OK || !strings.Contains(res.Error, "issue close refused") || !strings.Contains(res.Error, tt.wantText) {
				t.Fatalf("result = %+v, want a refusal naming %q", res, tt.wantText)
			}
			if st := c.issueRetries[reqPath]; st != nil {
				t.Fatalf("a refusal must not schedule a retry: %+v", st)
			}

			// Not retried: a pass an hour later makes no request at all.
			reads := stub.reads.Load()
			now = now.Add(time.Hour)
			c.processIssueRequests(context.Background(), clock)
			if got := stub.reads.Load(); got != reads {
				t.Fatalf("refused request was tried again: %d reads, want %d", got, reads)
			}
			if got := stub.closes.Load() + stub.writes.Load(); got != 0 {
				t.Fatalf("a later pass wrote on the refused issue (%d writes)", got)
			}
		})
	}
}

// Everything else about a close request is as before: an issue with no
// sub-issues or with every sub-issue closed is closed, and so is a pull
// request, whatever its payload says about sub-issues.
func TestIssueRequestWatcher_CloseUnaffectedWithoutOpenSubIssues(t *testing.T) {
	tests := []struct {
		name        string
		summary     map[string]any
		pullRequest bool
	}{
		{name: "issue without sub-issues"},
		{name: "issue with every sub-issue closed", summary: map[string]any{"total": 2, "completed": 2, "percent_completed": 100}},
		{name: "pull request", pullRequest: true},
		{name: "pull request is never held", summary: map[string]any{"total": 1, "completed": 0}, pullRequest: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &issueCloseRequestServer{payload: issueCloseRequestPayload(tt.summary, tt.pullRequest)}
			srv := httptest.NewServer(http.HandlerFunc(stub.handler))
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			dir := withIssueDir(t)
			reqPath, err := WriteIssueRequest(dir, IssueRequest{Kind: "close", Repo: "o/r", Number: 12, Agent: "scanner"})
			if err != nil {
				t.Fatal(err)
			}

			c.ProcessIssueRequestsOnce(context.Background())

			if got := stub.closes.Load(); got != 1 {
				t.Fatalf("closes = %d, want 1", got)
			}
			if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
				t.Fatalf("close request should be consumed, stat err=%v", err)
			}
			if _, err := os.Stat(reqPath + ".denied"); !os.IsNotExist(err) {
				t.Fatalf("close request must not be denied, stat err=%v", err)
			}
			if res := readIssueCloseRequestResult(t, reqPath); !res.OK || res.Number != 12 {
				t.Fatalf("result = %+v, want ok for #12", res)
			}
		})
	}
}

func TestIssueRequestWatcher_CloseStateReason(t *testing.T) {
	tests := []struct {
		name        string
		reason      string
		pullRequest bool
		wantReason  string
		wantDenied  bool
	}{
		{name: "not planned", reason: "not_planned", wantReason: `"not_planned"`},
		{name: "completed", reason: "completed", wantReason: `"completed"`},
		{name: "default"},
		{name: "invalid", reason: "bogus", wantDenied: true},
		{name: "pull request ignores reason", reason: "not_planned", pullRequest: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &issueCloseRequestServer{payload: issueCloseRequestPayload(nil, tt.pullRequest)}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/issues/12" {
					var patch struct {
						State       string          `json:"state"`
						StateReason json.RawMessage `json:"state_reason"`
					}
					if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
						t.Errorf("decode close PATCH: %v", err)
					} else if patch.State != "closed" || string(patch.StateReason) != tt.wantReason {
						t.Errorf("close PATCH state = %q, state_reason = %q; want closed, %q", patch.State, patch.StateReason, tt.wantReason)
					}
				}
				stub.handler(w, r)
			}))
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			reqPath := filepath.Join(withIssueDir(t), "scanner-1.json")
			raw := `{"kind":"close","repo":"o/r","number":12,"agent":"scanner","state_reason":` + strconv.Quote(tt.reason) + `}`
			if err := os.WriteFile(reqPath, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}

			c.ProcessIssueRequestsOnce(context.Background())

			res := readIssueCloseRequestResult(t, reqPath)
			if tt.wantDenied {
				if res.OK || !strings.Contains(res.Error, "state_reason") || !strings.Contains(res.Error, tt.reason) {
					t.Fatalf("result = %+v, want refusal naming invalid state_reason", res)
				}
				if _, err := os.Stat(reqPath + ".denied"); err != nil {
					t.Fatalf("invalid close must be parked as .denied: %v", err)
				}
				if got := stub.closes.Load() + stub.writes.Load(); got != 0 {
					t.Fatalf("invalid close made %d writes, want none", got)
				}
			} else if got := stub.closes.Load(); !res.OK || got != 1 {
				t.Fatalf("result = %+v, closes = %d; want success and one close", res, got)
			}
		})
	}
}

// A failed read of the issue is not a verdict: nothing is closed, the
// request stays queued with the error in its result, and the retry closes
// the issue once the read works.
func TestIssueRequestWatcher_CloseRetriesFailedSubIssueRead(t *testing.T) {
	stub := &issueCloseRequestServer{payload: issueCloseRequestPayload(nil, false), failReads: 1}
	srv := httptest.NewServer(http.HandlerFunc(stub.handler))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, IssueRequest{Kind: "close", Repo: "o/r", Number: 12, Agent: "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	c.processIssueRequests(context.Background(), clock)

	if got := stub.closes.Load(); got != 0 {
		t.Fatalf("issue was closed although its read failed (%d PATCH)", got)
	}
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("request must stay queued for a retry: %v", err)
	}
	for _, suffix := range []string{".denied", ".failed"} {
		if _, err := os.Stat(reqPath + suffix); !os.IsNotExist(err) {
			t.Fatalf("a failed read must not park the request as %s, stat err=%v", suffix, err)
		}
	}
	if res := readIssueCloseRequestResult(t, reqPath); res.OK || !strings.Contains(res.Error, "reading issue o/r#12 before close") {
		t.Fatalf("result = %+v, want the failed read", res)
	}
	st := c.issueRetries[reqPath]
	if st == nil || !st.nextTry.After(now) {
		t.Fatalf("expected a scheduled retry, got %+v", st)
	}

	now = st.nextTry
	c.processIssueRequests(context.Background(), clock)

	if got := stub.closes.Load(); got != 1 {
		t.Fatalf("closes after the retry = %d, want 1", got)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Fatalf("retried request should be consumed, stat err=%v", err)
	}
	if res := readIssueCloseRequestResult(t, reqPath); !res.OK || res.Number != 12 {
		t.Fatalf("result after the retry = %+v, want ok for #12", res)
	}
}

// With no GitHub client the check stands aside, so the close helper reports
// the missing client itself, as before.
func TestIssueCloseRequestOpenSubIssuesRefusalWithoutClient(t *testing.T) {
	var nilClient *Client
	if reason, err := nilClient.issueCloseRequestOpenSubIssuesRefusal(context.Background(), "o/r", 12); reason != "" || err != nil {
		t.Fatalf("nil client = %q, %v; want no verdict and no error", reason, err)
	}
	if reason, err := (&Client{}).issueCloseRequestOpenSubIssuesRefusal(context.Background(), "o/r", 12); reason != "" || err != nil {
		t.Fatalf("client without a GitHub client = %q, %v; want no verdict and no error", reason, err)
	}
}

// The refusal comes before everything the close helper would do, so nothing
// at all is written on an issue with an open sub-issue, whatever else is
// true of it. A person's bug report that waits for its reporter's
// confirmation used to get the confirmation comment and label from such a
// request; now the request is denied and the issue is not touched. A
// tracking issue and an issue that is already closed are denied the same
// way.
func TestIssueRequestWatcher_CloseRefusalWritesNothingOnTheIssue(t *testing.T) {
	openSubIssues := map[string]any{"total": 3, "completed": 1, "percent_completed": 33}
	tests := []struct {
		name   string
		adjust func(payload map[string]any)
	}{
		{name: "person-filed bug awaiting reporter confirmation", adjust: func(payload map[string]any) {
			payload["title"] = "Bug: the sweep drops rows"
			payload["body"] = "It drops rows.\n\nhive: needs-confirmation"
			payload["labels"] = []map[string]any{{"name": "bug"}}
		}},
		{name: "tracking issue", adjust: func(payload map[string]any) {
			payload["title"] = "Weekly competitor report"
			payload["body"] = trackingTestBody
		}},
		{name: "issue that is already closed", adjust: func(payload map[string]any) {
			payload["state"] = "closed"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload := issueCloseRequestPayload(openSubIssues, false)
			tt.adjust(payload)
			stub := &issueCloseRequestServer{payload: payload}
			srv := httptest.NewServer(http.HandlerFunc(stub.handler))
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			dir := withIssueDir(t)
			reqPath, err := WriteIssueRequest(dir, IssueRequest{Kind: "close", Repo: "o/r", Number: 12, Agent: "scanner"})
			if err != nil {
				t.Fatal(err)
			}

			c.ProcessIssueRequestsOnce(context.Background())

			if got := stub.writes.Load(); got != 0 {
				t.Fatalf("writes on the issue = %d, want none (no confirmation comment, no label)", got)
			}
			if got := stub.closes.Load(); got != 0 {
				t.Fatalf("closes = %d, want 0", got)
			}
			if reads, lookups := stub.reads.Load(), stub.lookups.Load(); reads != 1 || lookups != 0 {
				t.Fatalf("reads = %d, other lookups = %d; want the one issue read and nothing else", reads, lookups)
			}
			if _, err := os.Stat(reqPath + ".denied"); err != nil {
				t.Fatalf("refused close must be parked as .denied: %v", err)
			}
			if res := readIssueCloseRequestResult(t, reqPath); res.OK || !strings.Contains(res.Error, "o/r#12 has 2 open sub-issues,") {
				t.Fatalf("result = %+v, want the open sub-issues refusal", res)
			}
		})
	}
}

// An issue read that answers 404 is a definite refusal, not something a
// retry can change: the request is quarantined as .failed at once, exactly
// as when the close helper's own read answers 404, and nothing is written.
func TestIssueRequestWatcher_CloseQuarantinesMissingIssue(t *testing.T) {
	stub := &issueCloseRequestServer{missing: true}
	srv := httptest.NewServer(http.HandlerFunc(stub.handler))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, IssueRequest{Kind: "close", Repo: "o/r", Number: 12, Agent: "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	c.processIssueRequests(context.Background(), clock)

	if got := stub.closes.Load() + stub.writes.Load(); got != 0 {
		t.Fatalf("writes for a missing issue = %d, want none", got)
	}
	if _, err := os.Stat(reqPath + ".failed"); err != nil {
		t.Fatalf("a 404 on the issue read must quarantine the request as .failed: %v", err)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Fatalf("quarantined request must leave the queue, stat err=%v", err)
	}
	if _, err := os.Stat(reqPath + ".denied"); !os.IsNotExist(err) {
		t.Fatalf("a missing issue is a failure, not a denial, stat err=%v", err)
	}
	if res := readIssueCloseRequestResult(t, reqPath); res.OK || !strings.Contains(res.Error, "reading issue o/r#12 before close") {
		t.Fatalf("result = %+v, want the failed read", res)
	}
	if st := c.issueRetries[reqPath]; st != nil {
		t.Fatalf("a definite refusal must not schedule a retry: %+v", st)
	}

	// Not retried: a pass an hour later makes no request.
	reads := stub.reads.Load()
	now = now.Add(time.Hour)
	c.processIssueRequests(context.Background(), clock)
	if got := stub.reads.Load(); got != reads {
		t.Fatalf("quarantined request was tried again: %d reads, want %d", got, reads)
	}
}

// A close request for a tracking/archive issue is refused by policy on
// every attempt (ErrTrackingIssue), so it can never succeed: the request is
// quarantined as .failed on the first attempt instead of retrying with
// backoff until the 24h horizon and self-reporting as issue_request_stuck
// (hivecommons/hive#23675: close of kubestellar/docs#7924 failed 11 times
// over 1h32m with this refusal).
func TestIssueRequestWatcher_CloseQuarantinesTrackingIssue(t *testing.T) {
	payload := issueCloseRequestPayload(nil, false)
	payload["title"] = "Weekly competitor report"
	payload["body"] = trackingTestBody
	stub := &issueCloseRequestServer{payload: payload}
	srv := httptest.NewServer(http.HandlerFunc(stub.handler))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, IssueRequest{Kind: "close", Repo: "o/r", Number: 12, Agent: "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	c.processIssueRequests(context.Background(), clock)

	if got := stub.closes.Load() + stub.writes.Load(); got != 0 {
		t.Fatalf("writes for a tracking issue = %d, want none", got)
	}
	if _, err := os.Stat(reqPath + ".failed"); err != nil {
		t.Fatalf("a tracking-issue refusal must quarantine the request as .failed: %v", err)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Fatalf("quarantined request must leave the queue, stat err=%v", err)
	}
	if _, err := os.Stat(reqPath + ".denied"); !os.IsNotExist(err) {
		t.Fatalf("a tracking issue is a failure, not a denial, stat err=%v", err)
	}
	if res := readIssueCloseRequestResult(t, reqPath); res.OK || !strings.Contains(res.Error, "closing issue o/r#12") || !strings.Contains(res.Error, "tracking/archive") {
		t.Fatalf("result = %+v, want the tracking-issue refusal", res)
	}
	if st := c.issueRetries[reqPath]; st != nil {
		t.Fatalf("a tracking-issue refusal must not schedule a retry: %+v", st)
	}

	// Not retried: a pass an hour later makes no request.
	reads := stub.reads.Load()
	now = now.Add(time.Hour)
	c.processIssueRequests(context.Background(), clock)
	if got := stub.reads.Load(); got != reads {
		t.Fatalf("quarantined request was tried again: %d reads, want %d", got, reads)
	}
}

// A comment-only grant (an ADVISORY agent with `converse`) passes the
// authorizer for kind=comment but not for kind=label. A comment that would
// park the item (--blocked-on-pr, or a not-agent-work verdict as a field or a
// body marker) labels and parks too, so it must be denied before any GitHub
// write; a plain comment still posts (hivecommons/hive#20351).
func TestIssueRequestWatcher_ParkingCommentNeedsLabelTier(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/comments") {
			_, _ = io.WriteString(w, `{"id":9}`)
			return
		}
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/comments") {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	for name, req := range map[string]IssueRequest{
		"blocked_on_pr":       {BlockedOnPR: 5, Body: "Blocked on #5."},
		"verdict field":       {NotAgentWork: NotAgentWorkVerdictNeedsEnvironment, Body: "needs real logins"},
		"verdict body marker": {Body: NotAgentWorkMarker(NotAgentWorkVerdictNeedsEnvironment) + "\nneeds real logins"},
	} {
		t.Run(name, func(t *testing.T) {
			mu.Lock()
			calls = nil
			mu.Unlock()
			c := testClient(t, srv.URL)
			var kinds []string
			c.issueAuthz = func(agent string, uid int, kind string) error {
				kinds = append(kinds, kind)
				if kind == "comment" {
					return nil
				}
				return errors.New("may not create issues or comments at this ACMM level")
			}
			dir := withIssueDir(t)
			req.Kind, req.Repo, req.Number, req.Agent = "comment", "o/r", 12, "talker"
			reqPath, err := WriteIssueRequest(dir, req)
			if err != nil {
				t.Fatal(err)
			}
			c.ProcessIssueRequestsOnce(context.Background())

			if got := strings.Join(kinds, ","); got != "comment,label" {
				t.Errorf("authorizer kinds = %q, want comment,label", got)
			}
			if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
				t.Errorf("denied request should be consumed")
			}
			mu.Lock()
			defer mu.Unlock()
			if len(calls) != 0 {
				t.Errorf("a denied parking comment must make no GitHub call, got %v", calls)
			}
		})
	}

	t.Run("plain comment", func(t *testing.T) {
		mu.Lock()
		calls = nil
		mu.Unlock()
		c := testClient(t, srv.URL)
		var kinds []string
		c.issueAuthz = func(agent string, uid int, kind string) error {
			kinds = append(kinds, kind)
			if kind == "comment" {
				return nil
			}
			return errors.New("denied")
		}
		dir := withIssueDir(t)
		if _, err := WriteIssueRequest(dir, IssueRequest{Kind: "comment", Repo: "o/r", Number: 12, Agent: "talker", Body: "looks fine to me"}); err != nil {
			t.Fatal(err)
		}
		c.ProcessIssueRequestsOnce(context.Background())
		if got := strings.Join(kinds, ","); got != "comment" {
			t.Errorf("authorizer kinds = %q, want comment only", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if !strings.Contains(strings.Join(calls, "\n"), "POST /repos/o/r/issues/12/comments") {
			t.Errorf("plain comment should post, calls = %v", calls)
		}
	})
}
