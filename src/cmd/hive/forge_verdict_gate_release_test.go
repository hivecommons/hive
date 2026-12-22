package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/writeback"
)

// isolateForgeVerdictGateFacts points the verdict artifact and the relay's
// opened-change-request record at temp files, so a live hive on the same
// machine cannot change what the pass releases. It returns the isolated
// record path.
func isolateForgeVerdictGateFacts(t *testing.T) string {
	t.Helper()
	isolateForgePRStageFacts(t)
	dir := t.TempDir()
	origOpened := forgeVerdictGateOpenedPath
	forgeVerdictGateOpenedPath = filepath.Join(dir, "forge-relay-opened.json")
	t.Cleanup(func() { forgeVerdictGateOpenedPath = origOpened })
	return forgeVerdictGateOpenedPath
}

// writeForgeVerdictArtifact records one aggregate for acme/widgets#12 and
// returns the artifact written.
func writeForgeVerdictArtifact(t *testing.T, verdict review.Verdict, mergeEligible bool, head string) {
	t.Helper()
	artifact := review.Artifact{Items: []review.Aggregate{{
		Repo: "acme/widgets", Number: 12, HeadSHA: head,
		Verdict: verdict, MergeEligible: mergeEligible, RecordedAt: time.Now(),
	}}}
	if err := review.WriteArtifact(review.ReviewVerdictsPath, artifact); err != nil {
		t.Fatalf("write verdict artifact: %v", err)
	}
}

// recordForgeVerdictGateOpened writes the relay's record naming
// acme/widgets#12 as a change request the relay opened.
func recordForgeVerdictGateOpened(t *testing.T, cfg *config.Config, path string) {
	t.Helper()
	if err := recordForgeOpened(path, forgeOpenedKey(cfg, "widgets", 12, "fix-widget")); err != nil {
		t.Fatalf("write relay-opened record: %v", err)
	}
}

// forgeVerdictGatePR is the held change request every release test uses:
// opened and held by the relay (author hive-bot), carrying the gate label.
func forgeVerdictGatePR() github.PullRequest {
	return github.PullRequest{
		Repo: "widgets", Number: 12, HeadSHA: "abc123", Author: "hive-bot",
		Labels: []string{"ready-for-review", "size/L"},
	}
}

// forgeVerdictGateResult holds one such PR in the Held bucket.
func forgeVerdictGateResult() *github.ActionableResult {
	return &github.ActionableResult{PRs: github.PRResult{Held: []github.PullRequest{forgeVerdictGatePR()}}}
}

// TestSyncForgeVerdictGateReleaseAgainstFakeForgejo drives the whole pass
// against a real Forgejo adapter over a fake server: a held, relay-opened
// change request whose head carries an approving merge-eligible verdict gets
// its ready-for-review gate label removed — the fresh pull read, the label
// timeline, the label id resolution and the DELETE, in that order.
func TestSyncForgeVerdictGateReleaseAgainstFakeForgejo(t *testing.T) {
	openedPath := isolateForgeVerdictGateFacts(t)
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	writeForgeVerdictArtifact(t, review.VerdictApprove, true, "abc123")

	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		call := r.Method + " " + r.URL.Path
		requests = append(requests, call)
		switch call {
		case "GET /api/v1/repos/acme/widgets/pulls/12":
			fmt.Fprintf(w, `{"number":12,"state":"open","created_at":"2026-01-02T03:04:05Z",
				"labels":[{"id":77,"name":"ready-for-review"},{"id":50,"name":"size/L"}],
				"user":{"login":"hive-bot"},"head":{"ref":"fix-widget","sha":"abc123"},"base":{"ref":"main"}}`)
		case "GET /api/v1/repos/acme/widgets/issues/12/timeline":
			fmt.Fprint(w, `[{"type":"label","body":"1","user":{"login":"hive-bot"},"label":{"name":"ready-for-review"}}]`)
		case "GET /api/v1/repos/acme/widgets/issues/12/labels":
			fmt.Fprint(w, `[{"id":77,"name":"ready-for-review"},{"id":50,"name":"size/L"}]`)
		case "DELETE /api/v1/repos/acme/widgets/issues/12/labels/77":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected forge request: %s", call)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := forgejoOnlyConfig(srv.URL)
	level := writeback.DefaultMinLevel
	cfg.ACMMLevel = &level
	recordForgeVerdictGateOpened(t, cfg, openedPath)
	gate := writeback.New(cfg.WritebackPolicy(), cfg.WritebackGateDeps(), "")

	syncForgeVerdictGateRelease(t.Context(), cfg, forgeVerdictGateResult(), gate, discardLogger())

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"GET /api/v1/repos/acme/widgets/pulls/12",
		"GET /api/v1/repos/acme/widgets/issues/12/timeline",
		"GET /api/v1/repos/acme/widgets/issues/12/labels",
		"DELETE /api/v1/repos/acme/widgets/issues/12/labels/77",
	}
	if !slices.Equal(requests, want) {
		t.Fatalf("forge requests = %v, want %v", requests, want)
	}
}

// TestSyncForgeVerdictGateReleaseSkipsWhatItMustNotTouch pins the pass's
// guards. A label is never removed when: the verdict is not an approving
// merge-eligible one for this head, the relay did not open the change
// request, the gate label's latest add event names someone other than the
// account that opened the PR (a person's re-hold), or the write-back gate
// refuses the repo.
func TestSyncForgeVerdictGateReleaseSkipsWhatItMustNotTouch(t *testing.T) {
	openedPath := isolateForgeVerdictGateFacts(t)
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)

	var mu sync.Mutex
	var deletes int
	// timelineJSON is the label-add event the timeline read serves; the
	// person re-hold case swaps the login.
	timelineJSON := `[{"type":"label","body":"1","user":{"login":"hive-bot"},"label":{"name":"ready-for-review"}}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if r.Method == http.MethodDelete {
			deletes++
		}
		call := r.Method + " " + r.URL.Path
		mu.Unlock()
		switch call {
		case "GET /api/v1/repos/acme/widgets/pulls/12":
			fmt.Fprintf(w, `{"number":12,"state":"open","created_at":"2026-01-02T03:04:05Z",
				"labels":[{"id":77,"name":"ready-for-review"},{"id":50,"name":"size/L"}],
				"user":{"login":"hive-bot"},"head":{"ref":"fix-widget","sha":"abc123"},"base":{"ref":"main"}}`)
		case "GET /api/v1/repos/acme/widgets/issues/12/timeline":
			mu.Lock()
			body := timelineJSON
			mu.Unlock()
			fmt.Fprint(w, body)
		case "GET /api/v1/repos/acme/widgets/issues/12/labels":
			fmt.Fprint(w, `[{"id":77,"name":"ready-for-review"},{"id":50,"name":"size/L"}]`)
		case "DELETE /api/v1/repos/acme/widgets/issues/12/labels/77":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected forge request: %s", call)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	newCfg := func() *config.Config {
		cfg := forgejoOnlyConfig(srv.URL)
		level := writeback.DefaultMinLevel
		cfg.ACMMLevel = &level
		recordForgeVerdictGateOpened(t, cfg, openedPath)
		return cfg
	}
	run := func(cfg *config.Config) {
		t.Helper()
		gate := writeback.New(cfg.WritebackPolicy(), cfg.WritebackGateDeps(), "")
		syncForgeVerdictGateRelease(t.Context(), cfg, forgeVerdictGateResult(), gate, discardLogger())
	}
	assertNoRelease := func(what string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if deletes > 0 {
			deletes = 0
			t.Fatalf("%s: the gate label was removed", what)
		}
	}

	// An approve that does not deem the PR merge eligible is not the
	// verdict the gate waits for.
	writeForgeVerdictArtifact(t, review.VerdictApprove, false, "abc123")
	run(newCfg())
	assertNoRelease("approve without merge eligibility")

	// A changes-requested verdict never releases the gate.
	writeForgeVerdictArtifact(t, review.VerdictChangesRequested, true, "abc123")
	run(newCfg())
	assertNoRelease("changes-requested verdict")

	// A verdict for another head never releases the gate.
	writeForgeVerdictArtifact(t, review.VerdictApprove, true, "moved999")
	run(newCfg())
	assertNoRelease("verdict for another head")

	// No verdicts at all: nothing releases.
	if err := review.WriteArtifact(review.ReviewVerdictsPath, review.Artifact{}); err != nil {
		t.Fatalf("clear verdict artifact: %v", err)
	}
	run(newCfg())
	assertNoRelease("no verdicts")

	// The verdict qualifies again for the guards below.
	writeForgeVerdictArtifact(t, review.VerdictApprove, true, "abc123")

	// A change request the relay did not open (a person's) keeps its gate.
	cfg := newCfg()
	notOpened := filepath.Join(t.TempDir(), "not-opened.json")
	if err := recordForgeOpened(notOpened, forgeOpenedKey(cfg, "widgets", 13, "another-branch")); err != nil {
		t.Fatalf("write other record: %v", err)
	}
	origPath := forgeVerdictGateOpenedPath
	forgeVerdictGateOpenedPath = notOpened
	run(cfg)
	forgeVerdictGateOpenedPath = origPath
	assertNoRelease("change request the relay did not open")

	// A write-back gate refusal (per-repo mode off) suppresses the removal.
	cfg = newCfg()
	cfg.Writeback.PerRepo = map[string]writeback.RepoOverride{"acme/widgets": {Mode: writeback.RepoModeOff}}
	run(cfg)
	assertNoRelease("write-back gate refusal")

	// A person's re-hold: the label's latest add event names a person, so
	// the gate is theirs to remove no matter what the verdict says.
	mu.Lock()
	timelineJSON = `[{"type":"label","body":"1","user":{"login":"maintainer"},"label":{"name":"ready-for-review"}}]`
	mu.Unlock()
	run(newCfg())
	assertNoRelease("person's re-hold")
}

// TestForgeReadyForReviewGateLabels pins which label spellings count as the
// ready-for-review gate: the configured name and the default, matched
// case-insensitively, returned exactly as the PR carries them.
func TestForgeReadyForReviewGateLabels(t *testing.T) {
	cases := []struct {
		name   string
		set    string
		labels []string
		want   []string
	}{
		{"default", "", []string{"ready-for-review", "size/L"}, []string{"ready-for-review"}},
		{"case-insensitive", "", []string{"Ready-For-Review"}, []string{"Ready-For-Review"}},
		{"renamed", "needs-a-human", []string{"needs-a-human", "size/L"}, []string{"needs-a-human"}},
		{"renamed keeps releasing the default too", "needs-a-human", []string{"ready-for-review"}, []string{"ready-for-review"}},
		{"none", "", []string{"hold", "decision-needed"}, nil},
		{"empty", "", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Governor.Labels.ReadyForReview = tc.set
			got := forgeReadyForReviewGateLabels(cfg, tc.labels)
			if !slices.Equal(got, tc.want) {
				t.Errorf("gate labels = %v, want %v", got, tc.want)
			}
		})
	}
}
