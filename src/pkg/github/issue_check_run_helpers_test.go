package github

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/writeback"
)

// TestIssueCheckRunRefRepoFull covers the empty-half guards that
// ParseIssueCheckRunRef's same-repo preference never reaches.
func TestIssueCheckRunRefRepoFull(t *testing.T) {
	cases := []struct {
		name string
		ref  IssueCheckRunRef
		want string
	}{
		{"owner and repo", IssueCheckRunRef{Owner: "o", Repo: "r"}, "o/r"},
		{"missing repo", IssueCheckRunRef{Owner: "o"}, ""},
		{"missing owner", IssueCheckRunRef{Repo: "r"}, ""},
		{"empty", IssueCheckRunRef{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ref.RepoFull(); got != tc.want {
				t.Fatalf("RepoFull() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestParseIssueCheckRunRefEdgeCases covers run IDs the regex matches but the
// parser must discard, and the default-repo trimming and fallback paths.
func TestParseIssueCheckRunRefEdgeCases(t *testing.T) {
	cases := []struct {
		name        string
		body        string
		defaultRepo string
		wantOK      bool
		wantRepo    string
		wantID      int64
	}{
		{
			name:        "zero run id is skipped",
			body:        "Last seen: https://github.com/o/r/actions/runs/0",
			defaultRepo: "o/r",
			wantOK:      false,
		},
		{
			name:        "run id overflowing int64 is skipped",
			body:        "Last seen: https://github.com/o/r/actions/runs/99999999999999999999",
			defaultRepo: "o/r",
			wantOK:      false,
		},
		{
			name:        "invalid id followed by a valid run",
			body:        "https://github.com/o/r/actions/runs/0 then https://github.com/o/r/actions/runs/55",
			defaultRepo: "o/r",
			wantOK:      true,
			wantRepo:    "o/r",
			wantID:      55,
		},
		{
			name:        "default repo is trimmed before matching",
			body:        "https://github.com/o/r/actions/runs/7",
			defaultRepo: " o/r/ ",
			wantOK:      true,
			wantRepo:    "o/r",
			wantID:      7,
		},
		{
			name:        "same-repo match is case-insensitive",
			body:        "https://github.com/o/r/actions/runs/7",
			defaultRepo: "O/R",
			wantOK:      true,
			wantRepo:    "o/r",
			wantID:      7,
		},
		{
			name:        "empty default repo falls back to the last run overall",
			body:        "First: https://github.com/o/a/actions/runs/1\nLast: https://github.com/o/b/actions/runs/2",
			defaultRepo: "",
			wantOK:      true,
			wantRepo:    "o/b",
			wantID:      2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseIssueCheckRunRef(tc.body, tc.defaultRepo)
			if ok != tc.wantOK {
				t.Fatalf("ParseIssueCheckRunRef ok = %v, want %v (got %+v)", ok, tc.wantOK, got)
			}
			if !tc.wantOK {
				return
			}
			if got.RepoFull() != tc.wantRepo || got.RunID != tc.wantID {
				t.Fatalf("got %s#%d, want %s#%d", got.RepoFull(), got.RunID, tc.wantRepo, tc.wantID)
			}
		})
	}
}

// TestWorkflowRunTimeFallsBack covers the run timestamp precedence and the nil
// run guard.
func TestWorkflowRunTimeFallsBack(t *testing.T) {
	started := time.Date(2026, 12, 11, 5, 0, 0, 0, time.UTC)
	created := started.Add(time.Minute)
	updated := started.Add(2 * time.Minute)

	if got := workflowRunTime(nil); !got.IsZero() {
		t.Fatalf("nil run time = %v, want zero", got)
	}
	if got := workflowRunTime(&gh.WorkflowRun{RunStartedAt: &gh.Timestamp{Time: started}, CreatedAt: &gh.Timestamp{Time: created}}); !got.Equal(started) {
		t.Fatalf("run_started_at preference = %v, want %v", got, started)
	}
	if got := workflowRunTime(&gh.WorkflowRun{CreatedAt: &gh.Timestamp{Time: created}, UpdatedAt: &gh.Timestamp{Time: updated}}); !got.Equal(created) {
		t.Fatalf("created_at fallback = %v, want %v", got, created)
	}
	if got := workflowRunTime(&gh.WorkflowRun{UpdatedAt: &gh.Timestamp{Time: updated}}); !got.Equal(updated) {
		t.Fatalf("updated_at fallback = %v, want %v", got, updated)
	}
	if got := workflowRunTime(&gh.WorkflowRun{}); !got.IsZero() {
		t.Fatalf("empty run time = %v, want zero", got)
	}
}

// TestClassifyCheckRunConclusion covers every decisive conclusion, the
// case-insensitive trim, and the non-decisive residue.
func TestClassifyCheckRunConclusion(t *testing.T) {
	decisive := []struct {
		conclusion string
		want       IssueCheckRunState
	}{
		{"success", IssueCheckRunGreen},
		{" SUCCESS ", IssueCheckRunGreen},
		{"failure", IssueCheckRunFailed},
		{"timed_out", IssueCheckRunFailed},
		{"startup_failure", IssueCheckRunFailed},
		{"action_required", IssueCheckRunFailed},
	}
	for _, tc := range decisive {
		t.Run(tc.conclusion, func(t *testing.T) {
			got, ok := classifyCheckRunConclusion(tc.conclusion)
			if !ok || got != tc.want {
				t.Fatalf("classifyCheckRunConclusion(%q) = %q, %v; want %q, true", tc.conclusion, got, ok, tc.want)
			}
		})
	}
	for _, conclusion := range []string{"", "cancelled", "skipped", "neutral"} {
		t.Run("non-decisive "+conclusion, func(t *testing.T) {
			if got, ok := classifyCheckRunConclusion(conclusion); ok || got != "" {
				t.Fatalf("classifyCheckRunConclusion(%q) = %q, %v; want zero, false", conclusion, got, ok)
			}
		})
	}
}

// TestWorkflowRunURL covers the html_url preference, the ID fallback, and the
// cases where no URL can be built.
func TestWorkflowRunURL(t *testing.T) {
	if got := workflowRunURL("o", "r", nil); got != "" {
		t.Fatalf("nil run URL = %q, want empty", got)
	}
	withHTML := &gh.WorkflowRun{HTMLURL: gh.String("https://github.com/o/r/actions/runs/5"), ID: gh.Int64(5)}
	if got := workflowRunURL("o", "r", withHTML); got != "https://github.com/o/r/actions/runs/5" {
		t.Fatalf("html_url = %q", got)
	}
	noHTML := &gh.WorkflowRun{ID: gh.Int64(6)}
	if got := workflowRunURL("o", "r", noHTML); got != "https://github.com/o/r/actions/runs/6" {
		t.Fatalf("id fallback = %q", got)
	}
	if got := workflowRunURL("", "", noHTML); got != "" {
		t.Fatalf("id fallback without owner/repo = %q, want empty", got)
	}
	if got := workflowRunURL("o", "r", &gh.WorkflowRun{}); got != "" {
		t.Fatalf("empty run URL = %q, want empty", got)
	}
}

// checkRunEdgeServer is a configurable mock for the issue check-run branches
// the happy-path tests do not reach: HTTP errors at each step, labeled
// events, and comment dedupe.
type checkRunEdgeServer struct {
	mu            sync.Mutex
	number        int
	body          string
	labels        []string
	events        []map[string]any
	comments      []string
	removed       []string
	runByID       map[int64]map[string]any
	workflowRuns  []map[string]any
	issueStatus   int
	runStatus     int
	listStatus    int
	commentStatus int
	postStatus    int
	deleteStatus  int
	issueGets     int
	actionsCalls  int
	posts         int
}

func (s *checkRunEdgeServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "boom"})
		}
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/actions/runs/"):
			s.actionsCalls++
			if s.runStatus != 0 {
				fail(s.runStatus)
				return
			}
			raw := r.URL.Path[strings.LastIndex(r.URL.Path, "/actions/runs/")+len("/actions/runs/"):]
			raw = strings.TrimSuffix(raw, "/")
			for id, payload := range s.runByID {
				if raw == strings.TrimSpace(jsonInt64String(id)) {
					_ = json.NewEncoder(w).Encode(payload)
					return
				}
			}
			fail(http.StatusNotFound)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/actions/workflows/") && strings.HasSuffix(r.URL.Path, "/runs"):
			s.actionsCalls++
			if s.listStatus != 0 {
				fail(s.listStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(s.workflowRuns), "workflow_runs": s.workflowRuns})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
			events := s.events
			if events == nil {
				events = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(events)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
			if s.commentStatus != 0 {
				fail(s.commentStatus)
				return
			}
			out := make([]map[string]any, 0, len(s.comments))
			for i, body := range s.comments {
				out = append(out, map[string]any{"id": i + 1, "body": body})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			if s.postStatus != 0 {
				fail(s.postStatus)
				return
			}
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			s.comments = append(s.comments, payload.Body)
			s.posts++
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": len(s.comments), "body": payload.Body})
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/"):
			if s.deleteStatus != 0 {
				fail(s.deleteStatus)
				return
			}
			name := r.URL.Path[strings.LastIndex(r.URL.Path, "/labels/")+len("/labels/"):]
			name = strings.TrimSuffix(name, "/")
			s.removed = append(s.removed, name)
			s.labels = removeIssueLabel(s.labels, name)
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/issues/"):
			s.issueGets++
			if s.issueStatus != 0 {
				fail(s.issueStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": s.number,
				"state":  "open",
				"body":   s.body,
				"labels": wireLabelsOf(s.labels),
				"user":   map[string]any{"login": "someone", "type": "User"},
			})
		default:
			fail(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestVerifyIssueCheckRunEdgeBranches covers the issue-read failure, the
// no-referenced-run short circuit (zero Actions calls), and a run lookup
// failure that still reports the body's self-closing claim.
func TestVerifyIssueCheckRunEdgeBranches(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 11, 5, 0, 0, 0, time.UTC)

	t.Run("issue read failure", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 12, issueStatus: http.StatusInternalServerError}
		out, err := testClient(t, s.start(t).URL).VerifyIssueCheckRun(ctx, "o/r", 12, at)
		if err == nil || out.State != IssueCheckRunUnknown {
			t.Fatalf("verify = %+v, %v; want unknown with error", out, err)
		}
	})

	t.Run("no referenced run costs no Actions call", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 12, body: "Pending the next green build; this issue closes itself."}
		out, err := testClient(t, s.start(t).URL).VerifyIssueCheckRun(ctx, "o/r", 12, at)
		if err != nil || out.State != IssueCheckRunNone || !out.BodySelfCloses {
			t.Fatalf("verify = %+v, %v; want none with self-closing body", out, err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.actionsCalls != 0 {
			t.Fatalf("actions calls = %d, want 0 without a referenced run", s.actionsCalls)
		}
	})

	t.Run("run lookup failure keeps the self-closing claim", func(t *testing.T) {
		s := &checkRunEdgeServer{
			number:    12,
			body:      "Last seen: https://github.com/o/r/actions/runs/7\nIt closes itself on the next green run.",
			runStatus: http.StatusInternalServerError,
		}
		out, err := testClient(t, s.start(t).URL).VerifyIssueCheckRun(ctx, "o/r", 12, at)
		if err == nil || out.State != IssueCheckRunUnknown || !out.BodySelfCloses {
			t.Fatalf("verify = %+v, %v; want unknown, error, and self-closing body", out, err)
		}
	})

	t.Run("invalid issue number makes no request", func(t *testing.T) {
		out, err := testClient(t, "http://127.0.0.1:1").VerifyIssueCheckRun(ctx, "o/r", 0, at)
		if err != nil || out.State != IssueCheckRunNone {
			t.Fatalf("verify = %+v, %v; want none, nil", out, err)
		}
	})
}

// TestDropAlreadyDoneForFailingCheckEdgeBranches covers the read, write, and
// dedupe failure paths plus the configured-label fallback and empty run
// reference prose.
func TestDropAlreadyDoneForFailingCheckEdgeBranches(t *testing.T) {
	ctx := context.Background()
	out := IssueCheckRunOutcome{
		State:       IssueCheckRunFailed,
		LatestRunID: 9,
		LatestURL:   "https://github.com/o/r/actions/runs/9",
		Conclusion:  "failure",
	}

	t.Run("issue read failure", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 12, issueStatus: http.StatusInternalServerError}
		dropped, err := testClient(t, s.start(t).URL).DropAlreadyDoneForFailingCheck(ctx, "o/r", 12, "", out)
		if err == nil || dropped {
			t.Fatalf("drop = %v, %v; want false with error", dropped, err)
		}
	})

	t.Run("comment marker dedupes a repost", func(t *testing.T) {
		s := &checkRunEdgeServer{
			number:   12,
			labels:   []string{AlreadyDoneLabel},
			comments: []string{AlreadyDoneCheckFailedMarker(9)},
		}
		dropped, err := testClient(t, s.start(t).URL).DropAlreadyDoneForFailingCheck(ctx, "o/r", 12, "", out)
		if err != nil || !dropped {
			t.Fatalf("drop = %v, %v; want true, nil", dropped, err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.posts != 0 {
			t.Fatalf("posts = %d, want 0 when the marker is already present", s.posts)
		}
	})

	t.Run("empty run reference falls back to prose", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 12, labels: []string{LikelyDoneLabel}}
		dropped, err := testClient(t, s.start(t).URL).DropAlreadyDoneForFailingCheck(ctx, "o/r", 12, "", IssueCheckRunOutcome{State: IssueCheckRunFailed})
		if err != nil || dropped {
			t.Fatalf("drop = %v, %v; want false, nil", dropped, err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.posts != 1 || !strings.Contains(s.comments[0], "a later run") || !strings.Contains(s.comments[0], "`failure`") {
			t.Fatalf("comments = %v, want one note with the prose fallbacks", s.comments)
		}
	})

	t.Run("configured label falls back to the standard label", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 12, labels: []string{AlreadyDoneLabel}}
		c := testClient(t, s.start(t).URL)
		c.SetAlreadyDoneLabelFunc(func() string { return "hive/custom-done" })
		dropped, err := c.DropAlreadyDoneForFailingCheck(ctx, "o/r", 12, "", out)
		if err != nil || !dropped {
			t.Fatalf("drop = %v, %v; want true, nil", dropped, err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if issueHasLabel(s.labels, AlreadyDoneLabel) {
			t.Fatalf("labels = %v, want %s removed", s.labels, AlreadyDoneLabel)
		}
		if len(s.comments) != 1 || !strings.Contains(s.comments[0], "dropped `"+AlreadyDoneLabel+"`") {
			t.Fatalf("comments = %v, want note naming %s", s.comments, AlreadyDoneLabel)
		}
	})

	t.Run("writeback gate refusal makes no write", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 12, labels: []string{AlreadyDoneLabel}}
		c := testClient(t, s.start(t).URL)
		c.SetWritebackGate(writeback.New(writeback.Config{
			PerRepo: map[string]writeback.RepoOverride{"o/r": {Mode: writeback.RepoModeOff}},
		}, writeback.Deps{}, ""))
		dropped, err := c.DropAlreadyDoneForFailingCheck(ctx, "o/r", 12, "", out)
		if err != nil || dropped {
			t.Fatalf("drop = %v, %v; want false, nil under a refused write", dropped, err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.posts != 0 || !issueHasLabel(s.labels, AlreadyDoneLabel) {
			t.Fatalf("refused write touched the issue: labels=%v posts=%d", s.labels, s.posts)
		}
	})

	t.Run("label removal failure", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 12, labels: []string{AlreadyDoneLabel}, deleteStatus: http.StatusInternalServerError}
		dropped, err := testClient(t, s.start(t).URL).DropAlreadyDoneForFailingCheck(ctx, "o/r", 12, "", out)
		if err == nil || dropped {
			t.Fatalf("drop = %v, %v; want false with error", dropped, err)
		}
	})

	t.Run("comment scan failure reports the drop", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 12, labels: []string{AlreadyDoneLabel}, commentStatus: http.StatusInternalServerError}
		dropped, err := testClient(t, s.start(t).URL).DropAlreadyDoneForFailingCheck(ctx, "o/r", 12, "", out)
		if err == nil || !dropped {
			t.Fatalf("drop = %v, %v; want true with error", dropped, err)
		}
	})

	t.Run("comment post failure reports the drop", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 12, labels: []string{AlreadyDoneLabel}, postStatus: http.StatusInternalServerError}
		dropped, err := testClient(t, s.start(t).URL).DropAlreadyDoneForFailingCheck(ctx, "o/r", 12, "", out)
		if err == nil || !dropped {
			t.Fatalf("drop = %v, %v; want true with error", dropped, err)
		}
	})
}

// TestReconcileFailingCheckVerdictClaimsEdgeBranches covers the labeled-event
// cutoff for label-only issues, the SettledAt fallback, and the paths that
// keep a claim when the run read errors, passes, or is not referenced.
func TestReconcileFailingCheckVerdictClaimsEdgeBranches(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	at := time.Date(2026, 12, 11, 4, 52, 0, 0, time.UTC)
	body := "Install set does not resolve.\n\nLast seen: https://github.com/o/r/actions/runs/100"
	refRun := fakeWorkflowRun(100, 42, "main", "completed", "failure", at.Add(-6*time.Hour), at.Add(time.Hour))
	failRun := fakeWorkflowRun(101, 42, "main", "completed", "failure", at.Add(3*time.Hour), at.Add(4*time.Hour))
	passRun := fakeWorkflowRun(101, 42, "main", "completed", "success", at.Add(3*time.Hour), at.Add(4*time.Hour))
	labeledEvent := func(label string, when time.Time) map[string]any {
		return map[string]any{
			"event":      "labeled",
			"label":      map[string]any{"name": label},
			"created_at": when.UTC().Format(time.RFC3339),
		}
	}

	t.Run("invalid issue numbers are skipped", func(t *testing.T) {
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), nil)
		result := &ActionableResult{Issues: IssueResult{Items: []Issue{
			{Repo: "o/r", Number: 0},
			{Repo: "o/r", Number: -1},
		}}}
		if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, testClient(t, "http://127.0.0.1:1"), result, logger); got != 0 {
			t.Fatalf("voided = %d, want 0", got)
		}
	})

	t.Run("label-only issue drops the label using the labeled event cutoff", func(t *testing.T) {
		s := &checkRunEdgeServer{
			number:       1466,
			body:         body,
			labels:       []string{AlreadyDoneLabel, LikelyDoneLabel},
			events:       []map[string]any{labeledEvent(AlreadyDoneLabel, at)},
			runByID:      map[int64]map[string]any{100: refRun},
			workflowRuns: []map[string]any{failRun, refRun},
		}
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), nil)
		result := &ActionableResult{Issues: IssueResult{Items: []Issue{{
			Repo:   "o/r",
			Number: 1466,
			Body:   body,
			Labels: []string{AlreadyDoneLabel, LikelyDoneLabel},
		}}}}
		if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, testClient(t, s.start(t).URL), result, logger); got != 0 {
			t.Fatalf("voided = %d, want 0 without a verdict claim", got)
		}
		if issueHasLabel(result.Issues.Items[0].Labels, AlreadyDoneLabel) || issueHasLabel(result.Issues.Items[0].Labels, LikelyDoneLabel) {
			t.Fatalf("labels still carry done labels: %v", result.Issues.Items[0].Labels)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if !issueHasLabel(s.removed, AlreadyDoneLabel) || s.posts != 1 {
			t.Fatalf("removed=%v posts=%d, want the label dropped with one comment", s.removed, s.posts)
		}
	})

	t.Run("zero MergedAt falls back to SettledAt", func(t *testing.T) {
		s := &checkRunEdgeServer{
			number:       1466,
			body:         body,
			runByID:      map[int64]map[string]any{100: refRun},
			workflowRuns: []map[string]any{failRun, refRun},
		}
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), nil)
		if err := ledger.Record(IssueClaim{
			Repo:            "o/r",
			Issue:           1466,
			PRNumber:        1464,
			MergedPR:        true,
			FirstObservedAt: at,
			Source:          ClaimSourceVerdict,
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		result := &ActionableResult{Issues: IssueResult{Items: []Issue{{Repo: "o/r", Number: 1466, Body: body}}}}
		if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, testClient(t, s.start(t).URL), result, logger); got != 1 {
			t.Fatalf("voided = %d, want 1", got)
		}
		if _, ok := ledger.Lookup("o/r", 1466); ok {
			t.Fatal("claim must be voided using the settled-at cutoff")
		}
	})

	t.Run("run read error keeps the claim", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 1466, body: body, runStatus: http.StatusInternalServerError}
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), nil)
		if err := ledger.Record(IssueClaim{Repo: "o/r", Issue: 1466, PRNumber: 1464, MergedPR: true, MergedAt: at, Source: ClaimSourceVerdict}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		result := &ActionableResult{Issues: IssueResult{Items: []Issue{{Repo: "o/r", Number: 1466, Body: body}}}}
		if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, testClient(t, s.start(t).URL), result, logger); got != 0 {
			t.Fatalf("voided = %d, want 0", got)
		}
		if _, ok := ledger.Lookup("o/r", 1466); !ok {
			t.Fatal("claim must survive a run read error")
		}
	})

	t.Run("newer green run keeps the claim", func(t *testing.T) {
		s := &checkRunEdgeServer{
			number:       1466,
			body:         body,
			runByID:      map[int64]map[string]any{100: refRun},
			workflowRuns: []map[string]any{nil, passRun, refRun},
		}
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), nil)
		if err := ledger.Record(IssueClaim{Repo: "o/r", Issue: 1466, PRNumber: 1464, MergedPR: true, MergedAt: at, Source: ClaimSourceVerdict}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		result := &ActionableResult{Issues: IssueResult{Items: []Issue{{Repo: "o/r", Number: 1466, Body: body}}}}
		if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, testClient(t, s.start(t).URL), result, logger); got != 0 {
			t.Fatalf("voided = %d, want 0", got)
		}
		if _, ok := ledger.Lookup("o/r", 1466); !ok {
			t.Fatal("claim must survive a green run")
		}
	})

	t.Run("body without a run reference keeps the claim and costs no Actions call", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 1466, body: "Plain bug report with no run link."}
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), nil)
		if err := ledger.Record(IssueClaim{Repo: "o/r", Issue: 1466, PRNumber: 1464, MergedPR: true, MergedAt: at, Source: ClaimSourceVerdict}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		result := &ActionableResult{Issues: IssueResult{Items: []Issue{{Repo: "o/r", Number: 1466, Body: "Plain bug report with no run link."}}}}
		if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, testClient(t, s.start(t).URL), result, logger); got != 0 {
			t.Fatalf("voided = %d, want 0", got)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.actionsCalls != 0 {
			t.Fatalf("actions calls = %d, want 0 without a referenced run", s.actionsCalls)
		}
		if _, ok := ledger.Lookup("o/r", 1466); !ok {
			t.Fatal("claim must survive a body without a run reference")
		}
	})

	t.Run("verdict claim without the label is voided but writes nothing", func(t *testing.T) {
		s := &checkRunEdgeServer{
			number:       1466,
			body:         body,
			runByID:      map[int64]map[string]any{100: refRun},
			workflowRuns: []map[string]any{failRun, refRun},
		}
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), nil)
		if err := ledger.Record(IssueClaim{Repo: "o/r", Issue: 1466, PRNumber: 1464, MergedPR: true, MergedAt: at, Source: ClaimSourceVerdict}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		result := &ActionableResult{Issues: IssueResult{Items: []Issue{{Repo: "o/r", Number: 1466, Body: body}}}}
		if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, testClient(t, s.start(t).URL), result, logger); got != 1 {
			t.Fatalf("voided = %d, want 1", got)
		}
		if _, ok := ledger.Lookup("o/r", 1466); ok {
			t.Fatal("claim must be voided")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.removed) != 0 || s.posts != 0 {
			t.Fatalf("label-free issue saw writes: removed=%v posts=%d", s.removed, s.posts)
		}
	})

	t.Run("configured label falls back to the standard label", func(t *testing.T) {
		s := &checkRunEdgeServer{
			number:       1466,
			body:         body,
			labels:       []string{AlreadyDoneLabel},
			events:       []map[string]any{labeledEvent(AlreadyDoneLabel, at)},
			runByID:      map[int64]map[string]any{100: refRun},
			workflowRuns: []map[string]any{failRun, refRun},
		}
		c := testClient(t, s.start(t).URL)
		c.SetAlreadyDoneLabelFunc(func() string { return "hive/custom-done" })
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), nil)
		result := &ActionableResult{Issues: IssueResult{Items: []Issue{{
			Repo:   "o/r",
			Number: 1466,
			Body:   body,
			Labels: []string{AlreadyDoneLabel},
		}}}}
		if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, c, result, logger); got != 0 {
			t.Fatalf("voided = %d, want 0 without a verdict claim", got)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if !issueHasLabel(s.removed, AlreadyDoneLabel) || s.posts != 1 {
			t.Fatalf("removed=%v posts=%d, want the standard label dropped with one comment", s.removed, s.posts)
		}
	})

	t.Run("drop failure still voids the claim", func(t *testing.T) {
		s := &checkRunEdgeServer{
			number:       1466,
			body:         body,
			labels:       []string{AlreadyDoneLabel},
			runByID:      map[int64]map[string]any{100: refRun},
			workflowRuns: []map[string]any{failRun, refRun},
			deleteStatus: http.StatusInternalServerError,
		}
		ledger := NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), nil)
		if err := ledger.Record(IssueClaim{Repo: "o/r", Issue: 1466, PRNumber: 1464, MergedPR: true, MergedAt: at, Source: ClaimSourceVerdict}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		result := &ActionableResult{Issues: IssueResult{Items: []Issue{{
			Repo:   "o/r",
			Number: 1466,
			Body:   body,
			Labels: []string{AlreadyDoneLabel},
		}}}}
		if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, testClient(t, s.start(t).URL), result, logger); got != 1 {
			t.Fatalf("voided = %d, want 1", got)
		}
		if _, ok := ledger.Lookup("o/r", 1466); ok {
			t.Fatal("claim must be voided even when the label write fails")
		}
		if !issueHasLabel(result.Issues.Items[0].Labels, AlreadyDoneLabel) {
			t.Fatalf("in-memory labels = %v, want the label kept after a failed removal", result.Issues.Items[0].Labels)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.removed) != 0 || s.posts != 0 {
			t.Fatalf("failed removal saw writes: removed=%v posts=%d", s.removed, s.posts)
		}
	})
}

// TestCheckWorkflowRunSinceSelectionEdgeBranches covers the workflow-less run
// fallbacks, the non-decisive conclusion, and the same-instant ID tie-break.
func TestCheckWorkflowRunSinceSelectionEdgeBranches(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 11, 5, 0, 0, 0, time.UTC)

	t.Run("workflow-less non-decisive run stays pending", func(t *testing.T) {
		s := &checkRunEdgeServer{runByID: map[int64]map[string]any{200: actionRunJSON(200, 0, "completed", "cancelled", at)}}
		out, err := testClient(t, s.start(t).URL).CheckWorkflowRunSince(ctx, IssueCheckRunRef{Owner: "o", Repo: "r", RunID: 200}, at.Add(-time.Hour))
		if err != nil || out.State != IssueCheckRunPending {
			t.Fatalf("outcome = %+v, %v; want pending", out, err)
		}
	})

	t.Run("workflow-less incomplete run stays pending", func(t *testing.T) {
		s := &checkRunEdgeServer{runByID: map[int64]map[string]any{201: actionRunJSON(201, 0, "queued", "", at)}}
		out, err := testClient(t, s.start(t).URL).CheckWorkflowRunSince(ctx, IssueCheckRunRef{Owner: "o", Repo: "r", RunID: 201}, time.Time{})
		if err != nil || out.State != IssueCheckRunPending {
			t.Fatalf("outcome = %+v, %v; want pending", out, err)
		}
	})

	t.Run("same-instant runs break the tie by ID", func(t *testing.T) {
		lower := fakeWorkflowRun(105, 42, "main", "completed", "failure", at, at.Add(time.Minute))
		higher := fakeWorkflowRun(106, 42, "main", "completed", "failure", at, at.Add(time.Minute))
		refRun := fakeWorkflowRun(100, 42, "main", "completed", "failure", at.Add(-2*time.Hour), at.Add(-time.Hour))
		s := &checkRunEdgeServer{
			runByID:      map[int64]map[string]any{100: refRun},
			workflowRuns: []map[string]any{lower, higher, refRun},
		}
		out, err := testClient(t, s.start(t).URL).CheckWorkflowRunSince(ctx, IssueCheckRunRef{Owner: "o", Repo: "r", RunID: 100}, at.Add(-time.Hour))
		if err != nil || out.LatestRunID != 106 {
			t.Fatalf("outcome = %+v, %v; want latest run 106", out, err)
		}
	})

	t.Run("list skips incomplete and non-decisive runs", func(t *testing.T) {
		queued := fakeWorkflowRun(103, 42, "main", "queued", "", at.Add(2*time.Hour), at.Add(2*time.Hour))
		cancelled := fakeWorkflowRun(104, 42, "main", "completed", "cancelled", at.Add(2*time.Hour), at.Add(2*time.Hour))
		pass := fakeWorkflowRun(105, 42, "main", "completed", "success", at.Add(3*time.Hour), at.Add(3*time.Hour))
		refRun := fakeWorkflowRun(100, 42, "main", "completed", "failure", at.Add(-2*time.Hour), at.Add(-time.Hour))
		s := &checkRunEdgeServer{
			runByID:      map[int64]map[string]any{100: refRun},
			workflowRuns: []map[string]any{queued, cancelled, pass, refRun},
		}
		out, err := testClient(t, s.start(t).URL).CheckWorkflowRunSince(ctx, IssueCheckRunRef{Owner: "o", Repo: "r", RunID: 100}, at.Add(-time.Hour))
		if err != nil || out.State != IssueCheckRunGreen || out.LatestRunID != 105 {
			t.Fatalf("outcome = %+v, %v; want green run 105", out, err)
		}
	})

	t.Run("list skips the referenced run when since is zero", func(t *testing.T) {
		refRun := fakeWorkflowRun(100, 42, "main", "completed", "success", at.Add(-2*time.Hour), at.Add(-time.Hour))
		later := fakeWorkflowRun(107, 42, "main", "completed", "failure", at.Add(time.Hour), at.Add(2*time.Hour))
		s := &checkRunEdgeServer{
			runByID:      map[int64]map[string]any{100: refRun},
			workflowRuns: []map[string]any{refRun, later},
		}
		out, err := testClient(t, s.start(t).URL).CheckWorkflowRunSince(ctx, IssueCheckRunRef{Owner: "o", Repo: "r", RunID: 100}, time.Time{})
		if err != nil || out.State != IssueCheckRunFailed || out.LatestRunID != 107 {
			t.Fatalf("outcome = %+v, %v; want failed run 107", out, err)
		}
	})
}

// TestReconcileAlreadyDoneCheckFailureEdgeBranches covers the empty-body read,
// the labeled-event cutoff, the configured-label fallback, and the read and
// write failure branches with a live logger.
func TestReconcileAlreadyDoneCheckFailureEdgeBranches(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	at := time.Date(2026, 12, 11, 4, 52, 0, 0, time.UTC)
	body := "Last seen: https://github.com/o/r/actions/runs/100\nIt closes itself on the next green run."
	refRun := fakeWorkflowRun(100, 42, "main", "completed", "failure", at.Add(-6*time.Hour), at.Add(time.Hour))
	failRun := fakeWorkflowRun(101, 42, "main", "completed", "failure", at.Add(3*time.Hour), at.Add(4*time.Hour))
	labeledAt := map[string]any{
		"event":      "labeled",
		"label":      map[string]any{"name": AlreadyDoneLabel},
		"created_at": at.UTC().Format(time.RFC3339),
	}

	t.Run("empty body reads the issue and uses the labeled-event cutoff", func(t *testing.T) {
		s := &checkRunEdgeServer{
			number:       1466,
			body:         body,
			labels:       []string{AlreadyDoneLabel, LikelyDoneLabel},
			events:       []map[string]any{labeledAt},
			runByID:      map[int64]map[string]any{100: refRun},
			workflowRuns: []map[string]any{failRun, refRun},
		}
		c := testClient(t, s.start(t).URL)
		c.SetAlreadyDoneLabelFunc(func() string { return "hive/custom-done" })
		in := IssueStageInput{Repo: "o/r", Number: 1466, Labels: []string{AlreadyDoneLabel, LikelyDoneLabel}}
		if !reconcileAlreadyDoneCheckFailure(ctx, c, in, logger) {
			t.Fatal("reconcileAlreadyDoneCheckFailure = false, want true")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if !issueHasLabel(s.removed, AlreadyDoneLabel) || !issueHasLabel(s.removed, LikelyDoneLabel) {
			t.Fatalf("removed = %v, want %s and %s", s.removed, AlreadyDoneLabel, LikelyDoneLabel)
		}
		if s.posts != 1 {
			t.Fatalf("posts = %d, want 1", s.posts)
		}
	})

	t.Run("issue body read failure", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 1466, issueStatus: http.StatusInternalServerError}
		in := IssueStageInput{Repo: "o/r", Number: 1466, Labels: []string{AlreadyDoneLabel}}
		if reconcileAlreadyDoneCheckFailure(ctx, testClient(t, s.start(t).URL), in, logger) {
			t.Fatal("reconcileAlreadyDoneCheckFailure = true on a failed issue read")
		}
	})

	t.Run("run read failure", func(t *testing.T) {
		s := &checkRunEdgeServer{number: 1466, body: body, runStatus: http.StatusInternalServerError}
		in := IssueStageInput{
			Repo:   "o/r",
			Number: 1466,
			Body:   body,
			Labels: []string{AlreadyDoneLabel},
			Claim:  &IssueClaimContext{PRNumber: 1464, MergedPR: true, MergedAt: at},
		}
		if reconcileAlreadyDoneCheckFailure(ctx, testClient(t, s.start(t).URL), in, logger) {
			t.Fatal("reconcileAlreadyDoneCheckFailure = true on a failed run read")
		}
	})

	t.Run("label removal failure reports no drop", func(t *testing.T) {
		s := &checkRunEdgeServer{
			number:       1466,
			body:         body,
			labels:       []string{AlreadyDoneLabel},
			runByID:      map[int64]map[string]any{100: refRun},
			workflowRuns: []map[string]any{failRun, refRun},
			deleteStatus: http.StatusInternalServerError,
		}
		in := IssueStageInput{
			Repo:   "o/r",
			Number: 1466,
			Body:   body,
			Labels: []string{AlreadyDoneLabel},
			Claim:  &IssueClaimContext{PRNumber: 1464, MergedPR: true, MergedAt: at},
		}
		if reconcileAlreadyDoneCheckFailure(ctx, testClient(t, s.start(t).URL), in, logger) {
			t.Fatal("reconcileAlreadyDoneCheckFailure = true when the label write failed")
		}
	})
}
