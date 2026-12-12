package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/pipeline"
)

// reviewPipelineTestServer reuses the review-queue snapshot (#1 agent
// coverage, #2 contributor fix, #3 held docs) and points the verdict,
// dispatch-state and review-links files at dir.
func reviewPipelineTestServer(t *testing.T, dir string) *Server {
	t.Helper()
	s := reviewQueueTestServer(t, filepath.Join(dir, "review-verdicts.json"))

	origDispatch, origLegacy, origLinks := review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath, ghpkg.ReviewLinksPath
	review.ReviewDispatchStatePath = filepath.Join(dir, "review-dispatch-state.json")
	review.LegacyReviewDispatchStatePath = filepath.Join(dir, "legacy-review-dispatch-state.json")
	ghpkg.ReviewLinksPath = filepath.Join(dir, "review-links.json")
	t.Cleanup(func() {
		review.ReviewDispatchStatePath, review.LegacyReviewDispatchStatePath, ghpkg.ReviewLinksPath = origDispatch, origLegacy, origLinks
	})
	return s
}

func seedReviewPipeline(t *testing.T, dir string) {
	t.Helper()
	if err := review.WriteArtifact(filepath.Join(dir, "review-verdicts.json"), review.Artifact{Items: []review.Aggregate{{
		Repo: "myorg/repo1", Number: 1, HeadSHA: "h1", Verdict: review.VerdictChangesRequested,
		Perspectives: map[review.Perspective]review.Verdict{"security": review.VerdictChangesRequested},
		ReviewModel:  "model-x",
	}}}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	if err := review.WriteDispatchState(review.ReviewDispatchStatePath, review.DispatchState{
		Fixes: []review.PendingFix{{Repo: "myorg/repo1", Number: 1, HeadSHA: "h1", Agent: "fixer", Attempts: 1}},
	}); err != nil {
		t.Fatalf("WriteDispatchState: %v", err)
	}
	// Recorded under the bare name to exercise lookupReviewLink's fallback.
	if err := ghpkg.RecordReviewLink(ghpkg.ReviewLinksPath, "repo1", 2, ghpkg.ReviewLink{
		URL: "https://github.com/myorg/repo1/pull/2#pullrequestreview-9", State: "changes_requested", HeadSHA: "h2",
	}); err != nil {
		t.Fatalf("RecordReviewLink: %v", err)
	}
}

func decodeReviewPipeline(t *testing.T, rec *httptest.ResponseRecorder) reviewPipelineResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp reviewPipelineResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp
}

func TestHandleReviewPipeline_DerivesStagesFiltersAndPages(t *testing.T) {
	dir := t.TempDir()
	s := reviewPipelineTestServer(t, dir)
	seedReviewPipeline(t, dir)

	all := decodeReviewPipeline(t, doOwnerGet(s, "/api/review/pipeline"))
	if all.Total != 3 || all.Limit != reviewQueueDefaultLimit || all.Offset != 0 || all.HasMore || len(all.Cards) != 3 {
		t.Fatalf("all = %+v", all)
	}
	want := []struct {
		number int
		stage  pipeline.Stage
	}{
		{2, pipeline.StageChangesRequested},
		{3, pipeline.StageHumanHold},
		{1, pipeline.StageFixing},
	}
	for i, w := range want {
		c := all.Cards[i]
		if c.Number != w.number || c.Stage != w.stage || c.Repo != "myorg/repo1" {
			t.Fatalf("card %d = %+v, want #%d %s", i, c, w.number, w.stage)
		}
	}
	if got := all.Cards[0].NextAction; got.Kind != pipeline.ActionFix || got.URL != "https://github.com/myorg/repo1/pull/2#pullrequestreview-9" {
		t.Fatalf("contributor fix next action = %+v", got)
	}
	if got := all.Cards[2]; got.LoopCount != 1 || len(got.Reviewers) != 1 || got.Reviewers[0].Model != "model-x" {
		t.Fatalf("fixing card = %+v", got)
	}

	fixing := decodeReviewPipeline(t, doOwnerGet(s, "/api/review/pipeline?stage=FIXING"))
	if fixing.Total != 1 || len(fixing.Cards) != 1 || fixing.Cards[0].Number != 1 {
		t.Fatalf("stage filter = %+v", fixing)
	}

	page := decodeReviewPipeline(t, doOwnerGet(s, "/api/review/pipeline?repo=repo1&limit=1&offset=1"))
	if page.Total != 3 || page.Limit != 1 || page.Offset != 1 || !page.HasMore || len(page.Cards) != 1 || page.Cards[0].Number != 3 {
		t.Fatalf("repo page = %+v", page)
	}

	none := decodeReviewPipeline(t, doOwnerGet(s, "/api/review/pipeline?repo=myorg/other"))
	if none.Total != 0 || none.HasMore || none.Cards == nil || len(none.Cards) != 0 {
		t.Fatalf("other repo = %+v", none)
	}

	beyond := decodeReviewPipeline(t, doOwnerGet(s, "/api/review/pipeline?offset=10"))
	if beyond.Total != 3 || beyond.HasMore || len(beyond.Cards) != 0 {
		t.Fatalf("offset past the end = %+v", beyond)
	}
}

// The actionable snapshot uses "common", while the merge sweep records the
// release under "projectbluefin/common" (hivecommons/hive#23475).
func TestApprovedReviewReleasesDashboardHold23475(t *testing.T) {
	dir := t.TempDir()
	s := reviewPipelineTestServer(t, dir)
	s.deps.Config.Project.Org = "projectbluefin"

	const full = "projectbluefin/common"
	since := time.Date(2026, 12, 9, 16, 19, 36, 0, time.UTC)
	approved := time.Date(2026, 12, 10, 12, 1, 46, 0, time.UTC)
	pr := ghpkg.PullRequest{
		Repo: "common", Number: 1857, HeadSHA: "488ce26502d3026939e15920d1d8fe7da26ee998", AppAuthored: true,
	}
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		PRs: ghpkg.PRResult{Items: []ghpkg.PullRequest{pr}},
	}}
	verdict := review.Aggregate{
		Repo: full, Number: pr.Number, HeadSHA: pr.HeadSHA,
		Verdict: review.VerdictRequiresHuman, RequiresHuman: true, RecordedAt: since,
		Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveSecurity: review.VerdictRequiresHuman},
	}
	otherVerdict := verdict
	otherVerdict.Repo = "other/common"
	if err := review.WriteArtifact("", review.Artifact{Items: []review.Aggregate{verdict, otherVerdict}}); err != nil {
		t.Fatal(err)
	}
	oldReleasePath := ghpkg.ReviewHoldReleasesPath
	t.Cleanup(func() { ghpkg.ReviewHoldReleasesPath = oldReleasePath })
	ghpkg.ReviewHoldReleasesPath = filepath.Join(dir, ghpkg.ReviewHoldReleasesFile)

	env := newOwnershipEnv(s.deps.Config, nil, "", approved, nil)
	env.loadReviewSwarm()
	if holds := env.reviewHolds(pr); len(holds) != 1 || holds[0].Kind != pipeline.ReviewHoldRequiresHuman {
		t.Fatalf("ownership holds before approval = %+v, want requires_human", holds)
	}

	err := ghpkg.RecordReviewHoldRelease("", full, pr.Number, ghpkg.ReviewHoldRelease{
		Via: ghpkg.ReviewHoldReleaseViaReview, State: "APPROVED", By: "Danathar", Person: true,
		At: approved, HoldHeadSHA: pr.HeadSHA, HeldSince: since,
	})
	if err != nil {
		t.Fatal(err)
	}
	env.loadReviewSwarm()
	for _, repo := range []string{pr.Repo, full} {
		row := pr
		row.Repo = repo
		if holds := env.reviewHolds(row); len(holds) != 0 {
			t.Errorf("ownership holds for %s after approval = %+v, want none", repo, holds)
		}
	}
	pr.Repo = otherVerdict.Repo
	if holds := env.reviewHolds(pr); len(holds) != 1 || holds[0].Kind != pipeline.ReviewHoldRequiresHuman {
		t.Errorf("other organization's ownership holds = %+v, want requires_human", holds)
	}

	resp := decodeReviewPipeline(t, doOwnerGet(s, "/api/review/pipeline"))
	if len(resp.Cards) != 1 || resp.Cards[0].Stage != pipeline.StageApproved {
		t.Fatalf("pipeline cards after approval = %+v, want one approved PR", resp.Cards)
	}
}

func TestHandleReviewPipeline_MissingEvidenceIsUnreviewed(t *testing.T) {
	s := reviewPipelineTestServer(t, t.TempDir())
	resp := decodeReviewPipeline(t, doOwnerGet(s, "/api/review/pipeline?stage=unreviewed"))
	if resp.Total != 2 || len(resp.Cards) != 2 {
		t.Fatalf("unreviewed = %+v", resp)
	}
	for _, c := range resp.Cards {
		if c.Stage != pipeline.StageUnreviewed || c.NextAction.Kind != pipeline.ActionReview {
			t.Fatalf("card = %+v", c)
		}
	}
}

func TestHandleReviewPipeline_RejectsBadQuery(t *testing.T) {
	s := reviewPipelineTestServer(t, t.TempDir())
	for _, q := range []string{"stage=bogus", "limit=0", "limit=201", "offset=-1"} {
		rec := httptest.NewRecorder()
		s.handleReviewPipeline(rec, httptest.NewRequest(http.MethodGet, "/api/review/pipeline?"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", q, rec.Code)
		}
	}
}

func TestHandleReviewPipeline_UnreadableEvidence(t *testing.T) {
	for _, name := range []string{"review-verdicts.json", "review-dispatch-state.json", "review-links.json"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := reviewPipelineTestServer(t, dir)
			if err := os.WriteFile(filepath.Join(dir, name), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			s.handleReviewPipeline(rec, httptest.NewRequest(http.MethodGet, "/api/review/pipeline", nil))
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status %d, want 500: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestReviewPipelineSendToHuman(t *testing.T) {
	var labels, comments int
	var commentBody string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/labels":
			labels++
			json.NewEncoder(w).Encode([]map[string]string{{"name": "needs-human"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/7/comments":
			if commentBody == "" {
				json.NewEncoder(w).Encode([]map[string]string{})
				return
			}
			json.NewEncoder(w).Encode([]map[string]string{{"body": commentBody}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/comments":
			comments++
			var in struct {
				Body string `json:"body"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			commentBody = in.Body
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"id": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	s := NewServer(0, slog.Default())
	s.deps = &Dependencies{
		Config:   &config.Config{Project: config.ProjectConfig{Org: "acme", Repos: []string{"widget"}}},
		GHClient: ghpkg.NewClient("app-token", "acme", []string{"widget"}, slog.Default(), api.URL),
		Logger:   slog.Default(),
	}
	send := func(role string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/review/pipeline/acme/widget/7/send-to-human", strings.NewReader(`{"reason":"fix cycles at 2 of 3"}`))
		req.SetPathValue("owner", "acme")
		req.SetPathValue("repo", "widget")
		req.SetPathValue("number", "7")
		req.Header.Set("X-Hive-User", "alice")
		req.Header.Set("X-Hive-Role", role)
		w := httptest.NewRecorder()
		s.handleReviewPipelineSendToHuman(w, req)
		return w
	}

	if w := send(config.RoleReadWrite); w.Code != http.StatusForbidden || labels != 0 {
		t.Fatalf("read-write: status %d labels %d", w.Code, labels)
	}
	if w := send(config.RoleMerger); w.Code != http.StatusOK || labels != 1 || comments != 1 {
		t.Fatalf("first send: status %d body %s labels %d comments %d", w.Code, w.Body.String(), labels, comments)
	}
	if !strings.Contains(commentBody, reviewLoopMarker) || !strings.Contains(commentBody, "fix cycles at 2 of 3") {
		t.Fatalf("comment body = %q", commentBody)
	}
	if w := send(config.RoleMerger); w.Code != http.StatusOK || comments != 1 {
		t.Fatalf("repeat send: status %d comments %d, want one comment", w.Code, comments)
	}
}

// A non-App comment quoting the hand-off marker must not stop the App from
// posting its own: the executed-decision release honours only App-authored
// markers, so a skipped post would let it lift a person's needs-human.
func TestReviewPipelineSendToHumanIgnoresPlantedMarker(t *testing.T) {
	const app = "hive-app[bot]"
	var comments int
	posted := []map[string]any{{"body": reviewLoopMarker + "\nplanted", "user": map[string]string{"login": "mallory"}}}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/labels":
			json.NewEncoder(w).Encode([]map[string]string{{"name": "needs-human"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/7/comments":
			json.NewEncoder(w).Encode(posted)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/comments":
			comments++
			var in struct {
				Body string `json:"body"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			posted = append(posted, map[string]any{"body": in.Body, "user": map[string]string{"login": app}})
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"id": 2})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	client := ghpkg.NewClient("app-token", "acme", []string{"widget"}, slog.Default(), api.URL)
	client.SetAppBotLogin(app)
	s := NewServer(0, slog.Default())
	s.deps = &Dependencies{
		Config:   &config.Config{Project: config.ProjectConfig{Org: "acme", Repos: []string{"widget"}}},
		GHClient: client,
		Logger:   slog.Default(),
	}
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/review/pipeline/acme/widget/7/send-to-human", strings.NewReader(`{"reason":"cap"}`))
		req.SetPathValue("owner", "acme")
		req.SetPathValue("repo", "widget")
		req.SetPathValue("number", "7")
		req.Header.Set("X-Hive-User", "alice")
		req.Header.Set("X-Hive-Role", config.RoleMerger)
		w := httptest.NewRecorder()
		s.handleReviewPipelineSendToHuman(w, req)
		return w
	}
	if w := send(); w.Code != http.StatusOK || comments != 1 {
		t.Fatalf("planted marker: status %d body %s comments %d, want the App comment posted", w.Code, w.Body.String(), comments)
	}
	if w := send(); w.Code != http.StatusOK || comments != 1 {
		t.Fatalf("repeat send: status %d comments %d, want one App comment", w.Code, comments)
	}
}
