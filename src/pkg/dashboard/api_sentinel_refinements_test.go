package dashboard

// Tests for the Security tab's sentinel refinement proposals
// (hivecommons/hive#22246, #22247): grouping of recorded releases,
// confirm writing sentinel.refinements (and reverting restoring the
// alert), dismiss remembering the decision, and the owner-only gate on
// every mutation.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/sentinel"
)

// sentinelRefinementsServer builds a dashboard whose GitHub client holds
// the release corpus and whose config has somewhere to write.
func sentinelRefinementsServer(t *testing.T) (*Server, *Dependencies, *ghpkg.Client) {
	t.Helper()
	s, deps := apiServer(t)
	// The refinement endpoints only read the client's local release store,
	// never GitHub; a 404 server stands in for the API.
	ghSrv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(ghSrv.Close)
	deps.GHClient = ghpkg.NewClientForTest(ghSrv.URL, "myorg", []string{"repo1"}, deps.Logger)
	writableConfig(t, deps.Config)
	return s, deps, deps.GHClient
}

// sentinelRefinementsGet decodes the proposals payload.
func sentinelRefinementsGet(t *testing.T, s *Server) ([]sentinelRefinementProposal, []config.SentinelRefinement) {
	t.Helper()
	rec := doGet(s, "/api/sentinel/refinements")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/sentinel/refinements = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Proposals []sentinelRefinementProposal `json:"proposals"`
		Confirmed []config.SentinelRefinement  `json:"confirmed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decoding proposals: %v", err)
	}
	return payload.Proposals, payload.Confirmed
}

// sentinelRefinementsPost issues a non-owner POST, to prove the gate.
func sentinelRefinementsPostNoRole(t *testing.T, s *Server, path string, body map[string]string) int {
	t.Helper()
	var buf bytes.Buffer
	json.NewEncoder(&buf).Encode(body)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	s.mux.ServeHTTP(rec, req)
	return rec.Code
}

func TestSentinelRefinementsGroupsRecordedReleases(t *testing.T) {
	s, _, client := sentinelRefinementsServer(t)
	// A second supporting release for the seed pair: same
	// (path, shape), different repo and maintainer.
	client.RecordSentinelRelease(ghpkg.SentinelReleaseRecord{
		Repo: "myorg/repo1", Number: 5, Head: "ff003", Path: "discord/package.json",
		Shape: sentinel.ShapePackageJSONScriptsOnly, ReleasedBy: "danathar",
		At: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC),
	})
	proposals, _ := sentinelRefinementsGet(t, s)
	if len(proposals) != 2 {
		t.Fatalf("proposals=%+v", proposals)
	}
	for _, p := range proposals {
		switch p.Path {
		case "discord/package.json":
			if len(p.Releases) != 2 {
				t.Fatalf("scripts-only pair must group both releases: %+v", p)
			}
			if p.Releases[0].At.Before(p.Releases[1].At) {
				t.Fatalf("releases must be newest first: %+v", p.Releases)
			}
			if p.Shape != sentinel.ShapePackageJSONScriptsOnly {
				t.Fatalf("shape=%q", p.Shape)
			}
		case ".github/workflows/mutation.yml":
			if len(p.Releases) != 1 || p.Shape != sentinel.ShapeWorkflowNonPermission {
				t.Fatalf("workflow pair=%+v", p)
			}
		default:
			t.Fatalf("unexpected proposal %+v", p)
		}
	}
}

func TestSentinelRefinementsConfirmWritesConfigAndRevertRestores(t *testing.T) {
	s, deps, _ := sentinelRefinementsServer(t)
	proposals, _ := sentinelRefinementsGet(t, s)
	if len(proposals) != 2 {
		t.Fatalf("proposals=%+v", proposals)
	}
	rec := doPost(s, "/api/sentinel/refinements/confirm", map[string]string{
		"path": "discord/package.json", "shape": sentinel.ShapePackageJSONScriptsOnly,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm = %d: %s", rec.Code, rec.Body.String())
	}
	sc := deps.Config.Sentinel
	if len(sc.Refinements) != 1 || sc.Refinements[0].Path != "discord/package.json" ||
		sc.Refinements[0].Shape != sentinel.ShapePackageJSONScriptsOnly {
		t.Fatalf("refinement not written to config: %+v", sc.Refinements)
	}

	// The evaluator consults the confirmed refinement, and it never leaks
	// past its exact pair: a dependencies change under the refined path
	// still raises sensitive_path (the hunk-aware rule of #22243 already
	// keeps scripts-only changes quiet on their own, so the refinement is
	// the maintainer-confirmed record for that exact path and shape).
	dependencies := sentinel.File{Path: "discord/package.json", Status: "modified", Patch: dependenciesPatchForRefinements}
	if findings := sentinel.Evaluate(sentinel.PR{Author: "eve", Files: []sentinel.File{dependencies}}, sc.EvaluatorConfig()); !hasSentinelRule(findings, sentinel.RuleSensitivePath) {
		t.Fatal("a refinement must not cover a change whose shape does not match")
	}

	// The proposal leaves the panel; the confirmed refinement is listed.
	proposals, confirmed := sentinelRefinementsGet(t, s)
	if len(proposals) != 1 || proposals[0].Path != ".github/workflows/mutation.yml" {
		t.Fatalf("proposals after confirm=%+v", proposals)
	}
	if len(confirmed) != 1 || confirmed[0].Path != "discord/package.json" {
		t.Fatalf("confirmed=%+v", confirmed)
	}

	// Confirming twice does not duplicate the entry.
	rec = doPost(s, "/api/sentinel/refinements/confirm", map[string]string{
		"path": "discord/package.json", "shape": sentinel.ShapePackageJSONScriptsOnly,
	})
	if rec.Code != http.StatusOK || len(deps.Config.Sentinel.Refinements) != 1 {
		t.Fatalf("second confirm = %d entries=%d", rec.Code, len(deps.Config.Sentinel.Refinements))
	}

	// Reverting removes the refinement from the config and the proposal
	// returns to the panel.
	rec = doPost(s, "/api/sentinel/refinements/revert", map[string]string{
		"path": "discord/package.json", "shape": sentinel.ShapePackageJSONScriptsOnly,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("revert = %d: %s", rec.Code, rec.Body.String())
	}
	if len(deps.Config.Sentinel.Refinements) != 0 {
		t.Fatalf("refinement not reverted: %+v", deps.Config.Sentinel.Refinements)
	}
	if findings := sentinel.Evaluate(sentinel.PR{Author: "eve", Files: []sentinel.File{dependencies}}, deps.Config.Sentinel.EvaluatorConfig()); !hasSentinelRule(findings, sentinel.RuleSensitivePath) {
		t.Fatal("the dependencies change must still alert after the revert")
	}
	proposals, _ = sentinelRefinementsGet(t, s)
	if len(proposals) != 2 {
		t.Fatalf("proposals after revert=%+v", proposals)
	}
}

func TestSentinelRefinementsDismissIsRemembered(t *testing.T) {
	s, _, client := sentinelRefinementsServer(t)
	rec := doPost(s, "/api/sentinel/refinements/dismiss", map[string]string{
		"path": ".github/workflows/mutation.yml", "shape": sentinel.ShapeWorkflowNonPermission,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss = %d: %s", rec.Code, rec.Body.String())
	}
	proposals, _ := sentinelRefinementsGet(t, s)
	if len(proposals) != 1 || proposals[0].Path != "discord/package.json" {
		t.Fatalf("dismissed pair must not be proposed: %+v", proposals)
	}
	if got := client.SentinelRefinementDismissals(); len(got) != 1 || got[0].Path != ".github/workflows/mutation.yml" {
		t.Fatalf("dismissals=%+v", got)
	}
	// An unknown shape is refused rather than remembered.
	rec = doPost(s, "/api/sentinel/refinements/dismiss", map[string]string{
		"path": "OWNERS", "shape": "made up shape",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid shape dismiss = %d", rec.Code)
	}
}

func TestSentinelRefinementsMutationsRequireOwner(t *testing.T) {
	s, _, _ := sentinelRefinementsServer(t)
	body := map[string]string{"path": "discord/package.json", "shape": sentinel.ShapePackageJSONScriptsOnly}
	for _, path := range []string{
		"/api/sentinel/refinements/confirm",
		"/api/sentinel/refinements/revert",
		"/api/sentinel/refinements/dismiss",
	} {
		if code := sentinelRefinementsPostNoRole(t, s, path, body); code != http.StatusForbidden {
			t.Fatalf("%s without owner = %d, want 403", path, code)
		}
	}
}

// Opt-in auto-refinement (#22248): the GET lists the journal with the
// supporting releases and the policy in force, an active automatic
// refinement is not proposed again, and Revert reverts it in the journal
// (audited, kept as reverted) without touching sentinel.refinements.
func TestSentinelRefinementsAutoJournalAndRevert(t *testing.T) {
	s, deps, client := sentinelRefinementsServer(t)
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	for i, head := range []string{"h1", "h2"} {
		client.RecordSentinelRelease(ghpkg.SentinelReleaseRecord{
			Repo: "myorg/repo1", Number: 10 + i, Head: head, Path: "discord/package.json",
			Shape: sentinel.ShapePackageJSONScriptsOnly, ReleasedBy: "danathar", At: at,
			BehaviorAssessed: true,
		})
	}
	// Off by default: three distinct heads (the seed plus two) refine
	// nothing until the operator opts in.
	if got := client.ApplySentinelAutoRefine(deps.Config.Sentinel.AutoRefine, nil); len(got) != 0 {
		t.Fatalf("auto-refinement must be off by default: %+v", got)
	}
	deps.Config.Sentinel.AutoRefine.Enabled = true
	if got := client.ApplySentinelAutoRefine(deps.Config.Sentinel.AutoRefine, nil); len(got) != 1 {
		t.Fatalf("applied=%+v", got)
	}

	var payload struct {
		Proposals  []sentinelRefinementProposal   `json:"proposals"`
		Auto       []ghpkg.SentinelAutoRefinement `json:"auto"`
		AutoRefine struct {
			Enabled     bool `json:"enabled"`
			MinReleases int  `json:"min_releases"`
			MaxShapes   int  `json:"max_shapes"`
		} `json:"auto_refine"`
	}
	rec := doGet(s, "/api/sentinel/refinements")
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("GET = %d: %v", rec.Code, err)
	}
	if !payload.AutoRefine.Enabled || payload.AutoRefine.MinReleases != 3 || payload.AutoRefine.MaxShapes != config.DefaultSentinelAutoRefineMaxShapes {
		t.Fatalf("policy=%+v", payload.AutoRefine)
	}
	if len(payload.Auto) != 1 || payload.Auto[0].Path != "discord/package.json" || len(payload.Auto[0].Releases) != 3 || !payload.Auto[0].Active() {
		t.Fatalf("journal=%+v", payload.Auto)
	}
	for _, p := range payload.Proposals {
		if p.Path == "discord/package.json" {
			t.Fatalf("an active automatic refinement must not be proposed: %+v", payload.Proposals)
		}
	}

	rec = doPost(s, "/api/sentinel/refinements/revert", map[string]string{
		"path": "discord/package.json", "shape": sentinel.ShapePackageJSONScriptsOnly,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("revert = %d: %s", rec.Code, rec.Body.String())
	}
	journal := client.SentinelAutoRefinements()
	if len(journal) != 1 || journal[0].Active() || journal[0].RevertedAt == nil {
		t.Fatalf("journal after revert=%+v", journal)
	}
	if len(deps.Config.Sentinel.Refinements) != 0 {
		t.Fatalf("reverting an automatic refinement must not write sentinel.refinements: %+v", deps.Config.Sentinel.Refinements)
	}
	proposals, _ := sentinelRefinementsGet(t, s)
	found := false
	for _, p := range proposals {
		found = found || p.Path == "discord/package.json"
	}
	if !found {
		t.Fatalf("a reverted pair returns to the proposals for a maintainer's decision: %+v", proposals)
	}
}

// dependenciesPatchForRefinements is a dependencies change to the
// discord/package.json of hivecommons/hive#22173: the supply-chain surface
// the sensitive_path rule exists for, which no refinement may cover.
const dependenciesPatchForRefinements = "@@ -12,4 +12,5 @@\n" +
	"   \"dependencies\": {\n" +
	"     \"discord.js\": \"^14.28.1\",\n" +
	"+    \"left-pad\": \"^1.3.0\",\n" +
	"     \"x\": \"^1.0.0\"\n" +
	"   },\n"

func hasSentinelRule(findings []sentinel.Finding, rule string) bool {
	for _, f := range findings {
		if f.Rule == rule {
			return true
		}
	}
	return false
}
