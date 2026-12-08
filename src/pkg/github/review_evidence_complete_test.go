package github

// Tests for the rest of the bundle: the CI summary and human actions captured
// when a PR merges (review_evidence_merge.go), and the sentinel findings the
// sweep appends to the flagged head's bundle (review_evidence.go). Every
// capture is best-effort: a GitHub failure leaves that part empty and never
// stops the merge from being recorded.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/sentinel"
)

type evidenceContextFixture struct {
	mu          sync.Mutex
	head        string
	opened      string
	checksFail  bool
	reviewsFail bool
	eventsFail  bool
	checkRuns   []map[string]any
	reviews     []map[string]any
	events      []map[string]any
	checkHits   int
}

func newEvidenceContextServer(t *testing.T, f *evidenceContextFixture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		fail := func(failed bool) bool {
			if failed {
				w.WriteHeader(http.StatusInternalServerError)
			}
			return failed
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/7":
			pr := map[string]any{
				"number": 7, "head": map[string]any{"sha": f.head},
				"merged_by": map[string]any{"login": "hive-app[bot]"},
			}
			if f.opened != "" {
				pr["created_at"] = f.opened
			}
			_ = json.NewEncoder(w).Encode(pr)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/commits/"+f.head+"/check-runs":
			f.checkHits++
			if !fail(f.checksFail) {
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(f.checkRuns), "check_runs": f.checkRuns})
			}
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/7/reviews":
			if !fail(f.reviewsFail) {
				_ = json.NewEncoder(w).Encode(f.reviews)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/7/events":
			if !fail(f.eventsFail) {
				_ = json.NewEncoder(w).Encode(f.events)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/7/comments":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/7/comments":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		default:
			t.Logf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRecordReviewEvidenceMergeCapturesCIAndHumanActions(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	checkRuns := []map[string]any{
		{"id": 1, "name": "test", "status": "completed", "conclusion": "success", "html_url": "https://ci/test", "app": map[string]any{"id": 1}},
		{"id": 2, "name": "build", "status": "completed", "conclusion": "failure", "html_url": "https://ci/build", "app": map[string]any{"id": 1}},
		{"id": 3, "name": "lint", "status": "in_progress", "app": map[string]any{"id": 1}},
		{"id": 4, "name": "", "status": "completed", "conclusion": "success"},
	}
	wantCI := []evidence.Check{
		{Name: "build", Conclusion: "failure", URL: "https://ci/build"},
		{Name: "lint", Conclusion: "in_progress"},
		{Name: "test", Conclusion: "success", URL: "https://ci/test"},
	}
	human := map[string]any{"login": "bob", "type": "User"}
	bot := map[string]any{"login": "hive-app[bot]", "type": "Bot"}
	reviews := []map[string]any{
		// Approval of an older head, before the bundle was started: not this head's evidence.
		{"id": 1, "user": human, "state": "APPROVED", "commit_id": "h0", "submitted_at": "2026-09-30T00:00:00Z", "html_url": "https://r/1"},
		// Approval of this head that predates the bundle still counts.
		{"id": 2, "user": human, "state": "APPROVED", "commit_id": "h1", "submitted_at": "2026-09-30T12:00:00Z", "html_url": "https://r/2"},
		{"id": 3, "user": bot, "state": "APPROVED", "commit_id": "h1", "submitted_at": "2026-10-01T01:00:00Z"},
		{"id": 4, "user": human, "state": "COMMENTED", "commit_id": "h1", "submitted_at": "2026-10-01T01:00:00Z"},
	}
	events := []map[string]any{
		{"event": "labeled", "actor": human, "label": map[string]any{"name": "lgtm"}, "created_at": "2026-10-01T02:00:00Z"},
		{"event": "unlabeled", "actor": human, "label": map[string]any{"name": "hold"}, "created_at": "2026-10-01T03:00:00Z"},
		{"event": "unlabeled", "actor": human, "label": map[string]any{"name": "triage"}, "created_at": "2026-10-01T04:00:00Z"},
		{"event": "labeled", "actor": bot, "label": map[string]any{"name": "hive/queued"}, "created_at": "2026-10-01T02:30:00Z"},
		{"event": "labeled", "actor": human, "label": map[string]any{"name": "early"}, "created_at": "2026-09-30T00:00:00Z"},
		{"event": "closed", "actor": human, "created_at": "2026-10-01T05:00:00Z"},
	}
	approval := evidence.Action{Actor: "bob", Kind: ReviewEvidenceActionApproval, Detail: "https://r/2", At: time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)}
	labelActions := []evidence.Action{
		{Actor: "bob", Kind: ReviewEvidenceActionLabelAdded, Detail: "lgtm", At: t0.Add(2 * time.Hour)},
		{Actor: "bob", Kind: ReviewEvidenceActionHoldLift, Detail: "hold", At: t0.Add(3 * time.Hour)},
		{Actor: "bob", Kind: ReviewEvidenceActionLabelRemoved, Detail: "triage", At: t0.Add(4 * time.Hour)},
	}

	tests := []struct {
		name        string
		fixture     *evidenceContextFixture
		wantCI      []evidence.Check
		wantActions []evidence.Action
	}{
		{
			name:        "CI and human actions captured",
			fixture:     &evidenceContextFixture{head: "h1", checkRuns: checkRuns, reviews: reviews, events: events},
			wantCI:      wantCI,
			wantActions: append([]evidence.Action{approval}, labelActions...),
		},
		{
			name:        "check runs fail leaves CI empty",
			fixture:     &evidenceContextFixture{head: "h1", checksFail: true, reviews: reviews, events: events},
			wantActions: append([]evidence.Action{approval}, labelActions...),
		},
		{
			name:    "reviews fail leaves human actions empty",
			fixture: &evidenceContextFixture{head: "h1", checkRuns: checkRuns, reviewsFail: true, events: events},
			wantCI:  wantCI,
		},
		{
			name:    "events fail leaves human actions empty",
			fixture: &evidenceContextFixture{head: "h1", checkRuns: checkRuns, reviews: reviews, eventsFail: true},
			wantCI:  wantCI,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := withEvidenceRoot(t)
			writeTestEvidence(t, root, "h1", "", t0)
			f := tt.fixture
			c := newTestClient(t, newEvidenceContextServer(t, f), "o", []string{"o/r"})
			c.SetReviewEvidence(func(string) ReviewEvidenceSettings { return ReviewEvidenceSettings{Enabled: true} })

			c.RecordPRMergedAudit("o/r", 7, "squash", "m1", PRAuditPathSweep)

			b := mustLoadBundle(t, root, "h1")
			if b.Merge == nil || b.Merge.SHA != "m1" {
				t.Fatalf("merge not recorded: %+v", b.Merge)
			}
			if !reflect.DeepEqual(b.CI.Checks, tt.wantCI) {
				t.Fatalf("ci checks = %+v, want %+v", b.CI.Checks, tt.wantCI)
			}
			if (len(tt.wantCI) > 0) == b.CI.CapturedAt.IsZero() {
				t.Fatalf("ci captured_at = %v with %d checks", b.CI.CapturedAt, len(tt.wantCI))
			}
			if wantStatus := "failure"; len(tt.wantCI) > 0 && b.CI.Status != wantStatus {
				t.Fatalf("ci status = %q, want %q", b.CI.Status, wantStatus)
			}
			if !reflect.DeepEqual(b.HumanActions, tt.wantActions) {
				t.Fatalf("human actions = %+v, want %+v", b.HumanActions, tt.wantActions)
			}
			if err := b.Validate(); err != nil {
				t.Fatalf("bundle invalid: %v", err)
			}
			if h, _ := evidence.Hash(b); h != b.Hash {
				t.Fatalf("hash not resealed: %s vs %s", h, b.Hash)
			}

			// A replayed merge neither refetches CI nor changes the bundle.
			hits := f.checkHits
			c.RecordPRMergedAudit("o/r", 7, "squash", "m1", PRAuditPathRelay)
			if f.checkHits != hits {
				t.Fatalf("replayed merge refetched check runs")
			}
			if again := mustLoadBundle(t, root, "h1"); again.Hash != b.Hash {
				t.Fatalf("replayed merge changed the bundle")
			}
		})
	}
}

func TestEvidenceHumanUser(t *testing.T) {
	tests := []struct {
		name string
		user *gh.User
		want bool
	}{
		{name: "nil", want: false},
		{name: "person", user: &gh.User{Login: gh.Ptr("bob"), Type: gh.Ptr("User")}, want: true},
		{name: "bot type", user: &gh.User{Login: gh.Ptr("ci"), Type: gh.Ptr("Bot")}, want: false},
		{name: "bot suffix", user: &gh.User{Login: gh.Ptr("dependabot[bot]")}, want: false},
		{name: "empty login", user: &gh.User{Type: gh.Ptr("User")}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := evidenceHumanUser(tt.user); got != tt.want {
				t.Fatalf("evidenceHumanUser = %v, want %v", got, tt.want)
			}
		})
	}
}

func evidenceSentinelPR(head string) *gh.PullRequest {
	return &gh.PullRequest{
		Number: gh.Ptr(7),
		User:   &gh.User{Login: gh.Ptr("alice"), Type: gh.Ptr("User")},
		Base:   &gh.PullRequestBranch{SHA: gh.Ptr("base000")},
		Head:   &gh.PullRequestBranch{SHA: gh.Ptr(head)},
	}
}

func TestRecordReviewEvidenceSentinel(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	now := t0.Add(time.Hour)
	findings := []sentinel.Finding{
		{Rule: sentinel.RuleSensitivePath, Summary: "touches OWNERS", Paths: []string{"z.yml", " OWNERS "}},
		{Rule: "", Summary: "no rule, dropped"},
	}
	want := []evidence.SentinelFinding{{Rule: sentinel.RuleSensitivePath, Summary: "touches OWNERS", Paths: []string{"OWNERS", "z.yml"}}}
	wantNotice := []evidence.SentinelFinding{{Rule: sentinel.RuleSensitivePath, Summary: "touches OWNERS", Paths: []string{"OWNERS", "z.yml"}, Notice: true}}

	tests := []struct {
		name         string
		settings     *ReviewEvidenceSettings
		seed         bool
		corrupt      bool
		notice       bool
		pr           *gh.PullRequest
		findings     []sentinel.Finding
		wantSentinel []evidence.SentinelFinding
		wantNoBundle bool
		wantVerdicts int
	}{
		{name: "not wired", pr: evidenceSentinelPR("h1"), findings: findings, wantNoBundle: true},
		{name: "disabled", settings: &ReviewEvidenceSettings{}, pr: evidenceSentinelPR("h1"), findings: findings, wantNoBundle: true},
		{name: "no findings", settings: &ReviewEvidenceSettings{Enabled: true}, pr: evidenceSentinelPR("h1"), wantNoBundle: true},
		{name: "only ruleless findings", settings: &ReviewEvidenceSettings{Enabled: true}, pr: evidenceSentinelPR("h1"), findings: findings[1:], wantNoBundle: true},
		{name: "no head", settings: &ReviewEvidenceSettings{Enabled: true}, pr: evidenceSentinelPR(""), findings: findings, wantNoBundle: true},
		{
			name: "appends to existing bundle", settings: &ReviewEvidenceSettings{Enabled: true}, seed: true,
			pr: evidenceSentinelPR("h1"), findings: findings, wantSentinel: want, wantVerdicts: 1,
		},
		{
			name: "starts a bundle from the listed PR", settings: &ReviewEvidenceSettings{Enabled: true},
			pr: evidenceSentinelPR("h1"), findings: findings, wantSentinel: want,
		},
		{
			name: "notice-only pass marks the finding", settings: &ReviewEvidenceSettings{Enabled: true}, notice: true,
			pr: evidenceSentinelPR("h1"), findings: findings, wantSentinel: wantNotice,
		},
		{
			name: "unreadable bundle left alone", settings: &ReviewEvidenceSettings{Enabled: true}, corrupt: true,
			pr: evidenceSentinelPR("h1"), findings: findings,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := withEvidenceRoot(t)
			if tt.seed {
				writeTestEvidence(t, root, "h1", "", t0)
			}
			path := ReviewEvidencePath(root, "o/r", 7, "h1")
			if tt.corrupt {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{broken"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			c := evidenceTestClient(t, &evidencePRFixture{head: "h1"}, tt.settings)

			c.recordReviewEvidenceSentinel("o/r", tt.pr, tt.findings, !tt.notice, now)

			if tt.wantNoBundle {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("bundle written: %v", err)
				}
				return
			}
			if tt.corrupt {
				if data, _ := os.ReadFile(path); string(data) != "{broken" {
					t.Fatalf("unreadable bundle overwritten: %s", data)
				}
				return
			}
			b := mustLoadBundle(t, root, "h1")
			if !reflect.DeepEqual(b.Sentinel, tt.wantSentinel) {
				t.Fatalf("sentinel = %+v, want %+v", b.Sentinel, tt.wantSentinel)
			}
			if len(b.Verdicts) != tt.wantVerdicts {
				t.Fatalf("verdicts = %d, want %d", len(b.Verdicts), tt.wantVerdicts)
			}
			if b.BaseSHA != "base000" || b.Author.Login != "alice" || !b.UpdatedAt.Equal(now) {
				t.Fatalf("bundle metadata = base %q author %+v updated %v", b.BaseSHA, b.Author, b.UpdatedAt)
			}
			if err := b.Validate(); err != nil {
				t.Fatalf("bundle invalid: %v", err)
			}

			// The same finding flagged again is not duplicated and the file is untouched.
			c.recordReviewEvidenceSentinel("o/r", tt.pr, tt.findings, !tt.notice, now.Add(time.Hour))
			if again := mustLoadBundle(t, root, "h1"); again.Hash != b.Hash || len(again.Sentinel) != len(tt.wantSentinel) {
				t.Fatalf("re-flag changed the bundle: %+v", again.Sentinel)
			}
		})
	}
}

// A notice (trusted author, no label) is recorded as one, so readers can tell
// it from a blocking alert a maintainer later cleared.
func TestRecordReviewEvidenceSentinelMarksNotices(t *testing.T) {
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	root := withEvidenceRoot(t)
	c := evidenceTestClient(t, &evidencePRFixture{head: "h1"}, &ReviewEvidenceSettings{Enabled: true})
	findings := []sentinel.Finding{{Rule: sentinel.RuleSensitivePath, Summary: "touches OWNERS", Paths: []string{"OWNERS"}}}

	c.recordReviewEvidenceSentinel("o/r", evidenceSentinelPR("h1"), findings, false, now)

	b := mustLoadBundle(t, root, "h1")
	want := []evidence.SentinelFinding{{Rule: sentinel.RuleSensitivePath, Summary: "touches OWNERS", Paths: []string{"OWNERS"}, Notice: true}}
	if !reflect.DeepEqual(b.Sentinel, want) {
		t.Fatalf("sentinel = %+v, want %+v", b.Sentinel, want)
	}
	if err := b.Validate(); err != nil {
		t.Fatalf("bundle with a notice finding invalid: %v", err)
	}
}

func TestSweepSentinelRecordsReviewEvidence(t *testing.T) {
	root := withEvidenceRoot(t)
	pr := sentinelPR(7, "vjymisal0", "aaa111")
	pr["base"] = map[string]string{"sha": "base000"}
	f := &sentinelFixture{
		prs: []map[string]any{pr},
		files: map[int][]map[string]any{7: {{
			"filename": "OWNERS", "status": "modified", "additions": 1, "deletions": 0,
			"patch": "@@ -5,3 +5,4 @@\n reviewers:\n   - clubanderson\n+  - vjymisal0\n",
		}}},
	}
	srv := newSentinelServer(t, f)
	defer srv.Close()
	c := newTestClient(t, srv, "o", []string{"o/r"})
	c.SetReviewEvidence(func(string) ReviewEvidenceSettings { return ReviewEvidenceSettings{Enabled: true} })

	res, err := c.SweepSentinel(context.Background(), defaultSentinelOpts(nil))
	if err != nil || len(res.Flagged) != 1 {
		t.Fatalf("sweep: res=%+v err=%v", res, err)
	}
	b := mustLoadBundle(t, root, "aaa111")
	var rules []string
	for _, s := range b.Sentinel {
		rules = append(rules, s.Rule)
		if s.Notice {
			t.Fatalf("a blocking alert was recorded as a notice: %+v", s)
		}
	}
	if want := res.Flagged[0].Rules(); !reflect.DeepEqual(rules, want) {
		t.Fatalf("bundle sentinel rules = %v, want %v", rules, want)
	}
	if b.Author.Login != "vjymisal0" || b.BaseSHA != "base000" {
		t.Fatalf("bundle started with author %+v base %q", b.Author, b.BaseSHA)
	}
}

func evidenceCheckRun(id int64, name, status, conclusion string) *gh.CheckRun {
	cr := &gh.CheckRun{ID: gh.Ptr(id), Name: gh.Ptr(name), Status: gh.Ptr(status), App: &gh.App{ID: gh.Ptr(int64(1))}}
	if conclusion != "" {
		cr.Conclusion = gh.Ptr(conclusion)
	}
	return cr
}

func TestRecordReviewEvidenceCI(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	green := []*gh.CheckRun{evidenceCheckRun(1, "test", "completed", "success"), evidenceCheckRun(2, "build", "completed", "success")}
	red := []*gh.CheckRun{evidenceCheckRun(1, "test", "completed", "success"), evidenceCheckRun(3, "build", "completed", "failure")}
	wantGreen := []evidence.Check{{Name: "build", Conclusion: "success"}, {Name: "test", Conclusion: "success"}}
	wantRed := []evidence.Check{{Name: "build", Conclusion: "failure"}, {Name: "test", Conclusion: "success"}}

	newClient := func(t *testing.T, enabled bool) *Client {
		t.Helper()
		c := newTestClient(t, newEvidenceContextServer(t, &evidenceContextFixture{head: "h1"}), "o", []string{"o/r"})
		c.SetReviewEvidence(func(string) ReviewEvidenceSettings { return ReviewEvidenceSettings{Enabled: enabled} })
		return c
	}

	t.Run("captures verdict and rewrites only on change", func(t *testing.T) {
		root := withEvidenceRoot(t)
		orig := writeTestEvidence(t, root, "h1", "", t0)
		c := newClient(t, true)

		c.recordReviewEvidenceCI("o/r", 7, "h1", "success", nil, green)
		b := mustLoadBundle(t, root, "h1")
		if b.CI.Status != "success" || !reflect.DeepEqual(b.CI.Checks, wantGreen) || b.CI.CapturedAt.IsZero() {
			t.Fatalf("first capture: %+v", b.CI)
		}
		if b.Hash == orig.Hash || !b.UpdatedAt.Equal(b.CI.CapturedAt) {
			t.Fatalf("first capture not sealed in: hash %s (orig %s), updated_at %v", b.Hash, orig.Hash, b.UpdatedAt)
		}
		if h, _ := evidence.Hash(b); h != b.Hash {
			t.Fatalf("hash not resealed: %s vs %s", h, b.Hash)
		}

		// Same verdict and checks again: nothing written, captured_at stays put.
		c.recordReviewEvidenceCI("o/r", 7, "h1", "success", nil, green)
		if again := mustLoadBundle(t, root, "h1"); again.Hash != b.Hash || !again.CI.CapturedAt.Equal(b.CI.CapturedAt) {
			t.Fatalf("unchanged verdict rewrote the bundle: %+v", again.CI)
		}

		// Same checks from the other source (GraphQL batch fills details_url,
		// REST fills html_url): still nothing written.
		greenWithURLs := []*gh.CheckRun{
			evidenceCheckRun(1, "test", "completed", "success"), evidenceCheckRun(2, "build", "completed", "success"),
		}
		for i, cr := range greenWithURLs {
			cr.HTMLURL = gh.Ptr(fmt.Sprintf("https://example.com/runs/%d", i))
		}
		c.recordReviewEvidenceCI("o/r", 7, "h1", "success", nil, greenWithURLs)
		if again := mustLoadBundle(t, root, "h1"); again.Hash != b.Hash {
			t.Fatalf("URL-only difference rewrote the bundle: %+v", again.CI)
		}

		// A changed verdict is recorded.
		c.recordReviewEvidenceCI("o/r", 7, "h1", "failure", nil, red)
		b2 := mustLoadBundle(t, root, "h1")
		if b2.CI.Status != "failure" || !reflect.DeepEqual(b2.CI.Checks, wantRed) || b2.Hash == b.Hash {
			t.Fatalf("changed verdict not recorded: %+v", b2.CI)
		}
		if err := b2.Validate(); err != nil {
			t.Fatalf("bundle invalid: %v", err)
		}

		// A gate status the caller never set falls back to the runs' verdict.
		c.recordReviewEvidenceCI("o/r", 7, "h1", "", nil, green)
		if b3 := mustLoadBundle(t, root, "h1"); b3.CI.Status != "success" {
			t.Fatalf("derived status = %q, want success", b3.CI.Status)
		}
	})

	t.Run("never touches a merged bundle", func(t *testing.T) {
		root := withEvidenceRoot(t)
		b := writeTestEvidence(t, root, "h1", "", t0)
		b.Merge = &evidence.MergeEvent{Actor: "bob", Method: "squash", At: t0, SHA: "m1"}
		if err := evidence.Seal(b, nil); err != nil {
			t.Fatal(err)
		}
		if err := writeReviewEvidence(ReviewEvidencePath(root, "o/r", 7, "h1"), b); err != nil {
			t.Fatal(err)
		}
		newClient(t, true).recordReviewEvidenceCI("o/r", 7, "h1", "success", nil, green)
		if got := mustLoadBundle(t, root, "h1"); got.Hash != b.Hash || got.CI.Status != "" {
			t.Fatalf("merged bundle was rewritten: %+v", got.CI)
		}
	})

	t.Run("starts a bundle from available PR metadata", func(t *testing.T) {
		root := withEvidenceRoot(t)
		pr := &gh.PullRequest{
			User: &gh.User{Login: gh.Ptr("alice"), Type: gh.Ptr("User")},
			Base: &gh.PullRequestBranch{SHA: gh.Ptr("base000")},
		}
		newClient(t, true).recordReviewEvidenceCI("o/r", 7, "h1", "success", pr, green)
		got := mustLoadBundle(t, root, "h1")
		if got.Author.Login != "alice" || got.BaseSHA != "base000" || got.CI.Status != "success" || !reflect.DeepEqual(got.CI.Checks, wantGreen) {
			t.Fatalf("bundle started from CI snapshot: author %+v base %q CI %+v", got.Author, got.BaseSHA, got.CI)
		}
	})

	t.Run("missing PR metadata warns once per head", func(t *testing.T) {
		root := withEvidenceRoot(t)
		c := newClient(t, true)
		var logs bytes.Buffer
		c.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		const msg = "review evidence: PR metadata unavailable, bundle not started"
		t.Cleanup(func() { evidenceMetadataUnavailable.Delete(ReviewEvidencePath("", "o/r", 7, "h-nometa")) })

		for i := 0; i < 3; i++ {
			c.recordReviewEvidenceCI("o/r", 7, "h-nometa", "success", nil, green)
		}
		if _, err := os.Stat(ReviewEvidencePath(root, "o/r", 7, "h-nometa")); !os.IsNotExist(err) {
			t.Fatalf("bundle started without PR metadata: %v", err)
		}
		out := logs.String()
		if n := strings.Count(out, "level=WARN msg=\""+msg); n != 1 {
			t.Fatalf("want 1 warning, got %d:\n%s", n, out)
		}
		if n := strings.Count(out, "level=DEBUG msg=\""+msg); n != 2 {
			t.Fatalf("want 2 debug repeats, got %d:\n%s", n, out)
		}

		// Once metadata arrives the bundle starts and the marker is cleared.
		pr := &gh.PullRequest{
			User: &gh.User{Login: gh.Ptr("alice"), Type: gh.Ptr("User")},
			Base: &gh.PullRequestBranch{SHA: gh.Ptr("base000")},
		}
		c.recordReviewEvidenceCI("o/r", 7, "h-nometa", "success", pr, green)
		if _, seen := evidenceMetadataUnavailable.Load(ReviewEvidencePath("", "o/r", 7, "h-nometa")); seen {
			t.Fatal("marker kept after the bundle started")
		}
	})

	t.Run("skips when disabled or checks are empty", func(t *testing.T) {
		root := withEvidenceRoot(t)
		pr := &gh.PullRequest{
			User: &gh.User{Login: gh.Ptr("alice"), Type: gh.Ptr("User")},
			Base: &gh.PullRequestBranch{SHA: gh.Ptr("base000")},
		}
		newClient(t, false).recordReviewEvidenceCI("o/r", 7, "h1", "success", pr, green)
		if _, err := os.Stat(ReviewEvidencePath(root, "o/r", 7, "h1")); !os.IsNotExist(err) {
			t.Fatalf("disabled evidence started a bundle: %v", err)
		}
		newClient(t, true).recordReviewEvidenceCI("o/r", 7, "h1", "success", pr, nil)
		if _, err := os.Stat(ReviewEvidencePath(root, "o/r", 7, "h1")); !os.IsNotExist(err) {
			t.Fatalf("empty run list started a bundle: %v", err)
		}
	})
}

func TestEvidenceCIVerdict(t *testing.T) {
	tests := []struct {
		name string
		runs []*gh.CheckRun
		want string
	}{
		{"no runs", nil, "pending"},
		{"all green", []*gh.CheckRun{evidenceCheckRun(1, "test", "completed", "success")}, "success"},
		{"one failed", []*gh.CheckRun{evidenceCheckRun(1, "test", "completed", "success"), evidenceCheckRun(2, "build", "completed", "failure")}, "failure"},
		{"action required", []*gh.CheckRun{evidenceCheckRun(1, "test", "completed", "action_required")}, "failure"},
		{"still running", []*gh.CheckRun{evidenceCheckRun(1, "test", "completed", "success"), evidenceCheckRun(2, "lint", "in_progress", "")}, "pending"},
		{"only meta checks", []*gh.CheckRun{evidenceCheckRun(1, "tide", "completed", "success")}, "pending"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := evidenceCIVerdict(tt.runs); got != tt.want {
				t.Fatalf("evidenceCIVerdict = %q, want %q", got, tt.want)
			}
		})
	}
}

// The CI snapshot is called with the short repo name; it must land at the
// canonical owner/name path, never under a name-only directory.
func TestRecordReviewEvidenceCINormalizesShortRepo(t *testing.T) {
	root := withEvidenceRoot(t)
	c := newTestClient(t, newEvidenceContextServer(t, &evidenceContextFixture{head: "h1"}), "acme", []string{"acme/exult"})
	c.SetReviewEvidence(func(string) ReviewEvidenceSettings { return ReviewEvidenceSettings{Enabled: true} })

	pr := &gh.PullRequest{
		User: &gh.User{Login: gh.Ptr("alice"), Type: gh.Ptr("User")},
		Base: &gh.PullRequestBranch{SHA: gh.Ptr("base000")},
	}
	green := []*gh.CheckRun{evidenceCheckRun(1, "test", "completed", "success")}
	c.recordReviewEvidenceCI("exult", 192, "h1", "success", pr, green)

	b, err := LoadReviewEvidence(ReviewEvidencePath(root, "acme/exult", 192, "h1"))
	if err != nil {
		t.Fatalf("load bundle at canonical path: %v", err)
	}
	if b.Repo != "acme/exult" || b.CI.Status != "success" {
		t.Fatalf("bundle = repo %q ci %+v", b.Repo, b.CI)
	}
	if _, err := os.Stat(filepath.Join(root, "exult")); !os.IsNotExist(err) {
		t.Fatalf("short-name directory created: %v", err)
	}
}

func TestRecordReviewEvidenceCISkipsWithoutBaseSHA(t *testing.T) {
	root := withEvidenceRoot(t)
	c := newTestClient(t, newEvidenceContextServer(t, &evidenceContextFixture{head: "h1"}), "acme", []string{"acme/exult"})
	c.SetReviewEvidence(func(string) ReviewEvidenceSettings { return ReviewEvidenceSettings{Enabled: true} })

	pr := &gh.PullRequest{
		User: &gh.User{Login: gh.Ptr("alice"), Type: gh.Ptr("User")},
		Base: nil,
	}
	green := []*gh.CheckRun{evidenceCheckRun(1, "test", "completed", "success")}
	c.recordReviewEvidenceCI("exult", 192, "h1", "success", pr, green)

	if _, err := os.Stat(ReviewEvidencePath(root, "acme/exult", 192, "h1")); !os.IsNotExist(err) {
		t.Fatalf("bundle written without a base sha: %v", err)
	}
}

// TestRecordReviewEvidenceSentinelAck: the owner's Approve on a
// sentinel-flagged head records a head-keyed acknowledgment in the bundle
// (hivecommons/crux#30 carried findings but no label, so nothing could clear
// its alert); a head with no bundle or no findings has nothing to
// acknowledge, and a second approval does not duplicate the action.
func TestRecordReviewEvidenceSentinelAck(t *testing.T) {
	t0 := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	findings := []sentinel.Finding{{Rule: sentinel.RuleSensitivePath, Summary: "touches workflows", Paths: []string{".github/workflows/ci.yml"}}}
	enabled := &ReviewEvidenceSettings{Enabled: true}

	t.Run("not wired", func(t *testing.T) {
		withEvidenceRoot(t)
		c := evidenceTestClient(t, &evidencePRFixture{head: "h1"}, nil)
		if c.RecordReviewEvidenceSentinelAck("o/r", 7, "h1", "clubanderson", t0) {
			t.Fatal("no evidence wiring must acknowledge nothing")
		}
	})
	t.Run("no bundle", func(t *testing.T) {
		root := withEvidenceRoot(t)
		c := evidenceTestClient(t, &evidencePRFixture{head: "h1"}, enabled)
		if c.RecordReviewEvidenceSentinelAck("o/r", 7, "h1", "clubanderson", t0) {
			t.Fatal("a head without a bundle has nothing to acknowledge")
		}
		if _, err := os.Stat(ReviewEvidencePath(root, "o/r", 7, "h1")); !os.IsNotExist(err) {
			t.Fatalf("acknowledging must not start a bundle: %v", err)
		}
	})
	t.Run("bundle without findings", func(t *testing.T) {
		root := withEvidenceRoot(t)
		writeTestEvidence(t, root, "h1", "", t0)
		c := evidenceTestClient(t, &evidencePRFixture{head: "h1"}, enabled)
		if c.RecordReviewEvidenceSentinelAck("o/r", 7, "h1", "clubanderson", t0) {
			t.Fatal("a bundle without sentinel findings has nothing to acknowledge")
		}
		if b := mustLoadBundle(t, root, "h1"); b.SentinelAcknowledgedBy() != "" || len(b.HumanActions) != 0 {
			t.Fatalf("actions written without findings: %+v", b.HumanActions)
		}
	})
	t.Run("acknowledges once", func(t *testing.T) {
		root := withEvidenceRoot(t)
		c := evidenceTestClient(t, &evidencePRFixture{head: "h1"}, enabled)
		c.recordReviewEvidenceSentinel("o/r", evidenceSentinelPR("h1"), findings, false, t0)
		if b := mustLoadBundle(t, root, "h1"); b.SentinelAcknowledgedBy() != "" {
			t.Fatalf("fresh findings must not read as acknowledged: %+v", b.HumanActions)
		}
		if !c.RecordReviewEvidenceSentinelAck("o/r", 7, "h1", "clubanderson", t0.Add(time.Hour)) {
			t.Fatal("findings on the head must be acknowledgeable")
		}
		if !c.RecordReviewEvidenceSentinelAck("o/r", 7, "h1", "clubanderson", t0.Add(2*time.Hour)) {
			t.Fatal("a standing acknowledgment reports true")
		}
		b := mustLoadBundle(t, root, "h1")
		if got := b.SentinelAcknowledgedBy(); got != "clubanderson" {
			t.Fatalf("SentinelAcknowledgedBy = %q, want clubanderson", got)
		}
		if len(b.HumanActions) != 1 || b.HumanActions[0].Kind != evidence.ActionSentinelAcknowledged || !b.HumanActions[0].At.Equal(t0.Add(time.Hour)) {
			t.Fatalf("one acknowledgment expected, got %+v", b.HumanActions)
		}
		if len(b.Sentinel) != 1 {
			t.Fatalf("findings must stay on record, got %+v", b.Sentinel)
		}
		// A new head carries no acknowledgment.
		if c.RecordReviewEvidenceSentinelAck("o/r", 7, "h2", "clubanderson", t0) {
			t.Fatal("another head has no bundle to acknowledge")
		}
	})
}
