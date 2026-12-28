package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func filedForHelpTestBuild(cfg *config.Config, status *StatusPayload, issue github.Issue) (StageTrackerResponse, StageTrackerItem) {
	return filedForHelpTestBuildOn(newTestServer(), cfg, status, issue)
}

// filedForHelpTestNow is the clock filedForHelpTestBuildOn builds at.
var filedForHelpTestNow = time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)

func filedForHelpTestBuildOn(s *Server, cfg *config.Config, status *StatusPayload, issue github.Issue) (StageTrackerResponse, StageTrackerItem) {
	now := filedForHelpTestNow
	store := stagelabels.NewStore("", func() time.Time { return now })
	key := stagelabels.Key(issue.Repo, issue.Number)
	store.Observe(key, stagelabels.Actionable, "triaged and eligible")
	s.deps = &Dependencies{Config: cfg}
	s.stageStore = store
	if status.Repos == nil {
		status.Repos = []FrontendRepo{{
			Name:             "sensi",
			Full:             issue.Repo,
			ActionableIssues: []any{issue},
		}}
	}
	resp := s.buildStageTracker(status, store, now)
	for _, it := range resp.Items {
		if it.Kind == "issue" && it.Number == issue.Number {
			return resp, it
		}
	}
	return resp, StageTrackerItem{}
}

func scannerOnlyHiveConfig(releaseAfter string) *config.Config {
	acmmLevel := 5
	return &config.Config{
		ACMMLevel: &acmmLevel,
		Project: config.ProjectConfig{
			Org:                      "Danathar",
			Repos:                    []string{"sensi"},
			FiledForHelpReleaseAfter: releaseAfter,
		},
		Governor: config.GovernorConfig{
			Modes: map[string]config.ModeConfig{
				"idle": {
					Cadences: map[string]config.Cadence{
						"scanner":       "1h",
						"reviewer":      "30m",
						"adjudicator":   "30m",
						"fixer":         "15m",
						"quality":       "2h",
						"sec-check":     "4h",
						"ci-maintainer": "4h",
						"guide":         "4h",
						"dedupe":        "24h",
						"supervisor":    "5m",
					},
				},
			},
		},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"scanner":       {Enabled: true, Role: "scanner", Mode: "ISSUES_AND_PRS"},
				"scanner-2":     {Enabled: true, Role: "scanner", ReplicaOf: "scanner", Mode: "ISSUES_AND_PRS"},
				"reviewer":      {Enabled: true, Role: "reviewer", Mode: "ADVISORY"},
				"adjudicator":   {Enabled: true, Role: "reviewer", Mode: "ISSUES_AND_PRS"},
				"fixer":         {Enabled: true, Role: "fixer", Mode: "ISSUES_AND_PRS"},
				"quality":       {Enabled: true, Role: "quality", Mode: "ISSUES_AND_PRS"},
				"sec-check":     {Enabled: true, Role: "sec-check", Mode: "ISSUES_AND_PRS"},
				"ci-maintainer": {Enabled: true, Role: "ci-maintainer", Mode: "ISSUES_AND_PRS"},
				"guide":         {Enabled: true, Role: "guide", Mode: "ISSUES_AND_PRS"},
				"dedupe":        {Enabled: true, Role: "dedupe", Mode: "ISSUES_ONLY"},
				"supervisor":    {Enabled: true, Role: "supervisor", Mode: "ADVISORY"},
			},
		},
	}
}

// hivecommons/hive#23540: an issue whose filed-for-help marker names scanner,
// on a hive whose only issue claimers are scanner/scanner-N with no
// contributor lane and no release duration, must not show as plain
// actionable "waiting for the scanner"; it surfaces as Needs human
// (filed-for-help) and reaches Waiting on you.
func TestStageTrackerFiledForHelpUnclaimableOnScannerOnlyHive(t *testing.T) {
	cfg := scannerOnlyHiveConfig("")
	// Covers the derivation upstream of the one rule (upstreamOfTheOneRule).
	cfg.Decisions.OneRule = &config.OneRuleConfig{Mode: config.OneRuleModeOff}
	status := &StatusPayload{
		HiveID:          "wild-mole",
		ContributorPool: &ContributorPoolStatus{},
	}
	issue := github.Issue{
		Repo:   "Danathar/sensi",
		Number: 788,
		Title:  "[scanner] Sync the shared command-refusal list",
		Body:   "Sync the list.\n\n" + github.FiledForHelpMarker("scanner"),
		Labels: []string{"help wanted", "stage/010-actionable"},
		Lane:   "scanner",
	}

	resp, it := filedForHelpTestBuild(cfg, status, issue)
	if it.Number != 788 {
		t.Fatalf("missing issue #788 in stage tracker response: %+v", resp.Items)
	}
	if strings.Contains(strings.ToLower(it.Caption), "waiting for the scanner") {
		t.Fatalf("unclaimable filed-for-help issue kept actionable scanner caption: %q", it.Caption)
	}
	if !strings.Contains(it.Caption, "so scanner may not work on it, and no other agent in this hive takes issues like this") {
		t.Fatalf("caption = %q, want refused-to-filer explanation", it.Caption)
	}
	if !it.NeedsHuman || it.NeedsHumanWhy == nil || it.NeedsHumanWhy.Source != needsHumanSourceFiledForHelp {
		t.Fatalf("needs_human = %v, why = %+v; want true with source %q", it.NeedsHuman, it.NeedsHumanWhy, needsHumanSourceFiledForHelp)
	}
	if !it.WaitingOnYou || it.WaitKind != waitKindOther || resp.WaitingOnHuman.Count != 1 || resp.WaitingOnHuman.Items[0].Number != 788 {
		t.Fatalf("waiting_on_you = %v (%q), header = %+v; want issue #788 in waiting_on_human", it.WaitingOnYou, it.WaitKind, resp.WaitingOnHuman)
	}
	if resp.NeedsHuman != 1 {
		t.Fatalf("NeedsHuman count = %d, want 1", resp.NeedsHuman)
	}
	if it.StageActor == nil || it.StageActor.Kind != StageActorHuman || it.StageActor.HumanReason == "" {
		t.Fatalf("stage_actor = %+v, want human actor with reason", it.StageActor)
	}
	if it.HumanAttention == nil || it.HumanAttention.Reason != it.NeedsHumanWhy.Reason {
		t.Fatalf("human_attention = %+v, want reason %q", it.HumanAttention, it.NeedsHumanWhy.Reason)
	}
}

func TestStageTrackerFiledForHelpClaimableVariantsStayActionable(t *testing.T) {
	baseIssue := github.Issue{
		Repo:   "Danathar/sensi",
		Number: 788,
		Title:  "[scanner] Sync the shared command-refusal list",
		Body:   "Sync the list.\n\n" + github.FiledForHelpMarker("scanner"),
		Labels: []string{"help wanted", "stage/010-actionable"},
		Lane:   "scanner",
	}

	cases := []struct {
		name   string
		cfg    func() *config.Config
		status func() *StatusPayload
		issue  func() github.Issue
	}{
		{
			name:   "release duration configured",
			cfg:    func() *config.Config { return scannerOnlyHiveConfig("1h") },
			status: func() *StatusPayload { return &StatusPayload{ContributorPool: &ContributorPoolStatus{}} },
			issue:  func() github.Issue { return baseIssue },
		},
		{
			name:   "release setting off",
			cfg:    func() *config.Config { return scannerOnlyHiveConfig("off") },
			status: func() *StatusPayload { return &StatusPayload{ContributorPool: &ContributorPoolStatus{}} },
			issue:  func() github.Issue { return baseIssue },
		},
		{
			name:   "outside contributors registered and active",
			cfg:    func() *config.Config { return scannerOnlyHiveConfig("") },
			status: func() *StatusPayload { return &StatusPayload{ContributorPool: &ContributorPoolStatus{Registered: 2}} },
			issue:  func() github.Issue { return baseIssue },
		},
		{
			name: "finding lane filed it while scanner can claim",
			cfg:  func() *config.Config { return scannerOnlyHiveConfig("") },
			status: func() *StatusPayload {
				return &StatusPayload{ContributorPool: &ContributorPoolStatus{}}
			},
			issue: func() github.Issue {
				iss := baseIssue
				iss.Body = "Outreach finding.\n\n" + github.FiledForHelpMarker("outreach")
				iss.Lane = "outreach"
				return iss
			},
		},
		{
			name:   "quality lane issue when quality agent is enabled",
			cfg:    func() *config.Config { return scannerOnlyHiveConfig("") },
			status: func() *StatusPayload { return &StatusPayload{ContributorPool: &ContributorPoolStatus{}} },
			issue: func() github.Issue {
				iss := baseIssue
				iss.Title = "[quality] Add missing unit tests"
				iss.Lane = "quality"
				return iss
			},
		},
		{
			name: "another non-scanner-base worker with role scanner",
			cfg: func() *config.Config {
				c := scannerOnlyHiveConfig("")
				c.Agents["worker"] = config.AgentConfig{Enabled: true, Role: "scanner", Mode: "ISSUES_AND_PRS"}
				return c
			},
			status: func() *StatusPayload { return &StatusPayload{ContributorPool: &ContributorPoolStatus{}} },
			issue:  func() github.Issue { return baseIssue },
		},
		{
			name:   "issue already covered by an open PR",
			cfg:    func() *config.Config { return scannerOnlyHiveConfig("") },
			status: func() *StatusPayload { return &StatusPayload{ContributorPool: &ContributorPoolStatus{}} },
			issue: func() github.Issue {
				iss := baseIssue
				iss.LinkedPRs = []github.IssueLinkedPR{{Number: 790, State: "open"}}
				return iss
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, it := filedForHelpTestBuild(tc.cfg(), tc.status(), tc.issue())
			if it.NeedsHuman || it.NeedsHumanWhy != nil || it.WaitingOnYou || resp.WaitingOnHuman.Count != 0 {
				t.Fatalf("unexpected human wait: needsHuman=%v why=%+v waiting=%v header=%+v",
					it.NeedsHuman, it.NeedsHumanWhy, it.WaitingOnYou, resp.WaitingOnHuman)
			}
			if it.StageActor == nil || it.StageActor.Kind != StageActorHive {
				t.Fatalf("stage_actor = %+v, want hive actor", it.StageActor)
			}
		})
	}
}

func TestStageTrackerFiledForHelpSuspendedContributorsStillNeedsHuman(t *testing.T) {
	cfg := scannerOnlyHiveConfig("")
	// Covers the derivation upstream of the one rule (upstreamOfTheOneRule).
	cfg.Decisions.OneRule = &config.OneRuleConfig{Mode: config.OneRuleModeOff}
	cfg.Hub.ContributeSuspended = true
	status := &StatusPayload{
		ContributorPool: &ContributorPoolStatus{Registered: 3, Online: 1},
	}
	issue := github.Issue{
		Repo:   "Danathar/sensi",
		Number: 788,
		Title:  "[scanner] Sync the shared command-refusal list",
		Body:   "Sync the list.\n\n" + github.FiledForHelpMarker("scanner"),
		Labels: []string{"help wanted", "stage/010-actionable"},
	}

	resp, it := filedForHelpTestBuild(cfg, status, issue)
	if !it.NeedsHuman || it.NeedsHumanWhy == nil || it.NeedsHumanWhy.Source != needsHumanSourceFiledForHelp || !it.WaitingOnYou || resp.WaitingOnHuman.Count != 1 {
		t.Fatalf("suspended contributor pool should not count as eligible claimer: needsHuman=%v why=%+v waiting=%v header=%+v",
			it.NeedsHuman, it.NeedsHumanWhy, it.WaitingOnYou, resp.WaitingOnHuman)
	}
}

func TestStageTrackerFiledForHelpStatusAgentsFallback(t *testing.T) {
	status := &StatusPayload{
		ContributorPool: &ContributorPoolStatus{},
		Agents: []FrontendAgent{
			{Name: "scanner", Role: "scanner", Mode: "ISSUES_AND_PRS"},
			{Name: "scanner-2", Role: "scanner", ReplicaBase: "scanner", Mode: "ISSUES_AND_PRS"},
			{Name: "reviewer", Role: "reviewer", Mode: "ADVISORY"},
		},
	}
	issue := github.Issue{
		Repo:   "Danathar/sensi",
		Number: 788,
		Title:  "[scanner] Sync the shared command-refusal list",
		Body:   "Sync the list.\n\n" + github.FiledForHelpMarker("scanner"),
		Labels: []string{"help wanted", "stage/010-actionable"},
	}

	_, it := filedForHelpTestBuild(nil, status, issue)
	if !it.NeedsHuman || it.NeedsHumanWhy == nil || it.NeedsHumanWhy.Source != needsHumanSourceFiledForHelp || !it.WaitingOnYou {
		t.Fatalf("status-agents fallback failed: needsHuman=%v why=%+v waiting=%v", it.NeedsHuman, it.NeedsHumanWhy, it.WaitingOnYou)
	}
}
