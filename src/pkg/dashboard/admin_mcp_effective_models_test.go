package dashboard

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

func TestAdminMCPEffectiveModelsPreviewAndConfirm(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", filepath.Join(t.TempDir(), "pending.json"))
	t.Setenv(effectiveModelsMinPRsEnv, "5")
	t.Setenv(effectiveModelsMinRunsEnv, "0")
	s := newFullServer(t)
	s.authToken = "secret"
	dir := t.TempDir()
	s.SetContributorsDir(dir)
	if s.contributeHub != nil {
		s.contributeHub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
	}
	saved := &s.deps.Config.Dashboard.EffectiveModels
	saved.HalfLifeDays = 14
	now := time.Now().UTC()
	var prs []ghpkg.PullRequest
	for i := 1; i <= 25; i++ {
		model := "baseline-model"
		if i <= 5 {
			model = "gemini-4-neon"
		}
		prs = append(prs, ghpkg.PullRequest{
			Repo: "effective-models-test/repo", Number: i, HiveAttributed: true, HiveModel: model, HiveBackend: "claude",
			CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-time.Hour),
			Rework: ghpkg.PRReworkStats{FirstPass: i <= 5},
		})
	}
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{PRs: ghpkg.PRResult{Attributed: prs}}}
	h := s.authenticate(s.roleEnforcement(s.securityHeaders(s.mux)))
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	member := adminMCPAs(t, h, map[string]string{"X-Hive-User": "alice", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})
	previewCall := func(args string) string {
		return codeScanningMCPCall("write_preview", `{"operation":"dashboard.effective_models","args":`+args+`}`)
	}
	if got := member(previewCall(`{"min_merged_prs":10}`)); !strings.Contains(got, "owner access required") || strings.Contains(got, "confirmation_id") {
		t.Fatalf("non-owner preview = %s", got)
	}
	preview := owner(previewCall(`{"min_merged_prs":10}`))
	for _, window := range []string{"7d", "30d", "all"} {
		if want := window + ": gemini-4-neon: Good → Not enough data (5 of 10 merged PRs)"; !strings.Contains(preview, want) {
			t.Errorf("preview missing %q: %s", want, preview)
		}
	}
	if saved.MinMergedPRs != 0 {
		t.Fatal("preview saved the setting")
	}
	if got := owner(previewCall(`{"min_runs":2}`)); !strings.Contains(got, "Hive-agent PRs have no contributor runs") {
		t.Fatalf("missing run minimum warning: %s", got)
	}
	confirm := func(preview string) string {
		return owner(codeScanningMCPCall("write_confirm", `{"confirmation_id":"`+confirmationID(t, preview)+`"}`))
	}
	saved.MinMergedPRs = 6
	if got := confirm(preview); !strings.Contains(got, "stale") || strings.Contains(got, `"write_result"`) || saved.MinMergedPRs != 6 {
		t.Fatalf("confirm after settings changed = %s; saved = %+v", got, *saved)
	}
	if got := confirm(owner(previewCall(`{"min_merged_prs":10}`))); !strings.Contains(got, `"after":{"half_life_days":14,"min_merged_prs":10,"min_runs":0}`) {
		t.Fatalf("confirm read-back = %s", got)
	}
	if saved.MinMergedPRs != 10 || saved.MinRuns != 0 || saved.HalfLifeDays != 14 {
		t.Fatalf("saved = %+v", *saved)
	}
	reset := owner(previewCall(`{"min_merged_prs":0,"half_life_days":0}`))
	for _, want := range []string{
		"min_merged_prs: 10 → 0 (saved)",
		"Effective minimums: 10 → 5 merged PRs",
		"gemini-4-neon: Not enough data → Good",
		"Recency weighting changes detailed effectiveness scores, not the verdict summary",
	} {
		if !strings.Contains(reset, want) {
			t.Errorf("reset preview missing %q: %s", want, reset)
		}
	}
}
