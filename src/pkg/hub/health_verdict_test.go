package hub

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/inferencehealth"
)

// ractivity builds a one-repo RepoActivityWire with the given create/merge
// timestamps (issue and merge), leaving other stats empty.
func ractivity(repo, issueAt, prAt, mergeAt, advisoryAt string) RepoActivityWire {
	return RepoActivityWire{
		Repo:     repo,
		Issues:   ActivityStatWire{Count: 1, NewestAt: issueAt},
		PRs:      ActivityStatWire{Count: 1, NewestAt: prAt},
		Merges:   ActivityStatWire{Count: 1, NewestAt: mergeAt},
		Advisory: ActivityStatWire{Count: 1, NewestAt: advisoryAt},
	}
}

func okRollup() agentFleetRollup {
	return agentFleetRollup{Expected: 2, Running: 2, Able: 2, Known: 2, Problems: 0}
}

func okApp() GitHubAppHealth { return GitHubAppHealth{Bucket: ghAppBucketOK} }

func int64Ptr(v int64) *int64 { return &v }

// withActivity attaches a repo-activity summary to an entry and returns it.
func withActivity(e RegistryEntry, repos ...RepoActivityWire) RegistryEntry {
	e.RepoActivity = repos
	return e
}

func TestHiveHealthFor_RunStageOutputCountsAsOutput(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	completed := now.Add(-30 * time.Minute).Format(time.RFC3339)
	e := RegistryEntry{
		Online:    true,
		ACMMLevel: 4,
		Agents: []AgentSummary{{
			Name: "architect", State: agentStateRunning, Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true,
		}},
		Runs: &RunsSummary{LastStageCompletedAt: &completed},
	}
	v := hiveHealthFor(e, okRollup(), okApp(), 8, now)
	if v.State != HealthStateGreen || v.OutputKind != "run-stage" || v.LastOutputAt != completed {
		t.Fatalf("verdict = %+v, want green run-stage output", v)
	}
}

func TestHiveHealthFor_RunStageDoesNotMaskAdvisoryPostFailure(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	completed := now.Add(-30 * time.Minute).Format(time.RFC3339)
	e := RegistryEntry{
		Online:               true,
		ACMMLevel:            2,
		AdvisoryLastPostedAt: now.Add(-30 * time.Minute).Format(time.RFC3339),
		AdvisoryError:        "403 issues:write denied",
		Agents: []AgentSummary{{
			Name: "advisor", State: agentStateRunning, Enabled: true, ExpectedActive: true, CanOpenIssue: true,
		}},
		Runs: &RunsSummary{LastStageCompletedAt: &completed},
	}
	v := hiveHealthFor(e, okRollup(), okApp(), 3, now)
	if v.State != HealthStateRed || v.Reason != "advisory posting failing" {
		t.Fatalf("verdict = %+v, want advisory failure to outrank run-stage output", v)
	}
}

func TestHiveHealthFor_RunSummaryAbsentDoesNotInventZero(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	e := RegistryEntry{Online: true, ACMMLevel: 4, Agents: []AgentSummary{{
		Name: "quality", State: agentStateRunning, Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true,
	}}}
	v := hiveHealthFor(e, okRollup(), okApp(), 0, now)
	if v.State != HealthStateGreen || v.OutputKind == "run-stage" {
		t.Fatalf("verdict = %+v, want ordinary idle verdict without fabricated run zero", v)
	}
}

func TestHiveHealthFor_StalledRunWaitingOnHumanIsAmberWithHint(t *testing.T) {
	t.Setenv("HIVE_FLEET_RUN_WAIT_AMBER_SECONDS", "3600")
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	e := RegistryEntry{
		Online:    true,
		ACMMLevel: 4,
		Agents: []AgentSummary{{
			Name: "architect", State: agentStateRunning, Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true,
		}},
		Runs: &RunsSummary{OldestWaitSeconds: int64Ptr(7200)},
	}
	e = withActivity(e, ractivity("o/r", now.Add(-time.Hour).Format(time.RFC3339), "", "", ""))
	v := hiveHealthFor(e, okRollup(), okApp(), 2, now)
	if v.State != HealthStateAmber || v.Remediation == nil {
		t.Fatalf("verdict = %+v, want amber with remediation", v)
	}
	if !strings.Contains(v.Remediation.Action, "since 2026-09-22T10:00:00Z") || !strings.Contains(v.Remediation.Action, "`!runs`") {
		t.Fatalf("remediation = %+v, want runs human-wait hint", v.Remediation)
	}
}

func TestHiveHealthFor_RunWaitThresholdIsStrictlyGreater(t *testing.T) {
	t.Setenv("HIVE_FLEET_RUN_WAIT_AMBER_SECONDS", "3600")
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	e := RegistryEntry{
		Online:    true,
		ACMMLevel: 4,
		Agents: []AgentSummary{{
			Name: "architect", State: agentStateRunning, Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true,
		}},
		Runs: &RunsSummary{OldestWaitSeconds: int64Ptr(3600)},
	}
	v := hiveHealthFor(e, okRollup(), okApp(), 0, now)
	if v.State == HealthStateAmber || v.cause == causeRunWaitingOnHuman {
		t.Fatalf("verdict = %+v, threshold boundary must not amber", v)
	}
}

func TestRunWaitAmberSecondsUsesConfiguredFleetKey(t *testing.T) {
	t.Cleanup(func() { SetFleetRunWaitAmberSeconds(0) })
	t.Setenv("HIVE_FLEET_RUN_WAIT_AMBER_SECONDS", "3600")
	SetFleetRunWaitAmberSeconds(42)
	if got := runWaitAmberSeconds(); got != 42 {
		t.Fatalf("runWaitAmberSeconds = %d, want configured fleet.run_wait_amber_seconds", got)
	}
}

// #9180: a stalled run is an amber overlay; it must not soften a red the band
// computes, or the WHY chip points at Runs instead of the real fault.
func TestHiveHealthFor_StalledRunDoesNotMaskBandedRed(t *testing.T) {
	t.Setenv("HIVE_FLEET_RUN_WAIT_AMBER_SECONDS", "3600")
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	stalled := &RunsSummary{OldestWaitSeconds: int64Ptr(7200)}
	writer := AgentSummary{Name: "architect", State: agentStateRunning, Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true}

	cases := []struct {
		name       string
		e          RegistryEntry
		wantReason string
	}{
		{
			name: "L2 advisory posting failing",
			e: RegistryEntry{
				Online: true, ACMMLevel: 2,
				AdvisoryLastPostedAt: now.Add(-30 * time.Minute).Format(time.RFC3339),
				AdvisoryError:        "403 issues:write denied",
				Agents:               []AgentSummary{writer},
				Runs:                 stalled,
			},
			wantReason: "advisory posting failing",
		},
		{
			name: "L2 advisory stale",
			e: RegistryEntry{
				Online: true, ACMMLevel: 2,
				AdvisoryLastPostedAt: now.Add(-72 * time.Hour).Format(time.RFC3339),
				Agents:               []AgentSummary{writer},
				Runs:                 stalled,
			},
			wantReason: "advisory stale",
		},
		{
			name: "L4 stale write output",
			e: withActivity(RegistryEntry{
				Online: true, ACMMLevel: 4,
				Agents: []AgentSummary{writer},
				Runs:   stalled,
			}, ractivity("o/r", now.Add(-48*time.Hour).Format(time.RFC3339), "", "", "")),
			wantReason: "no write in 2d (5 queued)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := hiveHealthFor(tc.e, okRollup(), okApp(), 5, now)
			if v.State != HealthStateRed || v.Reason != tc.wantReason || v.cause == causeRunWaitingOnHuman {
				t.Fatalf("verdict = %+v, want red %q to outrank the stalled run", v, tc.wantReason)
			}
		})
	}
}

// The stale-output red kept under a stalled run is still the generic
// no-output red, so the error-streak detector can re-explain it.
func TestHiveHealthFor_StalledRunKeepsErrorStreakReexplanation(t *testing.T) {
	t.Setenv("HIVE_FLEET_RUN_WAIT_AMBER_SECONDS", "3600")
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	e := withActivity(RegistryEntry{
		Online: true, ACMMLevel: 4,
		Agents: []AgentSummary{{
			Name: "architect", State: agentStateRunning, Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true,
		}},
		Runs:              &RunsSummary{OldestWaitSeconds: int64Ptr(7200)},
		AgentErrorStreaks: map[string]int{"architect": errorStreakRedThreshold},
	}, ractivity("o/r", now.Add(-48*time.Hour).Format(time.RFC3339), "", "", ""))
	v := hiveHealthFor(e, okRollup(), okApp(), 5, now)
	if v.State != HealthStateRed || v.cause != causeErrorStreak {
		t.Fatalf("verdict = %+v, want error-streak red", v)
	}
}

// "since" is the reported wait age subtracted from the heartbeat that carried
// it, so it does not drift forward as the hub's clock advances between beats.
func TestHiveHealthFor_StalledRunSinceAnchoredToHeartbeat(t *testing.T) {
	t.Setenv("HIVE_FLEET_RUN_WAIT_AMBER_SECONDS", "3600")
	beat := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	e := RegistryEntry{
		Online: true, ACMMLevel: 4,
		LastHeartbeat: beat.Format(time.RFC3339),
		Agents: []AgentSummary{{
			Name: "architect", State: agentStateRunning, Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true,
		}},
		Runs: &RunsSummary{OldestWaitSeconds: int64Ptr(7200)},
	}
	for _, read := range []time.Time{beat, beat.Add(4 * time.Minute)} {
		v := hiveHealthFor(e, okRollup(), okApp(), 0, read)
		if v.State != HealthStateAmber || v.Reason != "run waiting on human since 2026-09-22T10:00:00Z" {
			t.Fatalf("read at %s: verdict = %+v, want amber anchored to the heartbeat", read.Format(time.RFC3339), v)
		}
	}
}

// Config 0 and env 0 must mean the same thing: unset, use the default.
func TestRunWaitAmberSecondsZeroMeansDefaultInBothSources(t *testing.T) {
	t.Cleanup(func() { SetFleetRunWaitAmberSeconds(0) })
	SetFleetRunWaitAmberSeconds(0)
	for _, env := range []string{"", "0", "-5", "junk"} {
		t.Setenv("HIVE_FLEET_RUN_WAIT_AMBER_SECONDS", env)
		if got := runWaitAmberSeconds(); got != defaultRunWaitAmberSeconds {
			t.Fatalf("env %q: runWaitAmberSeconds = %d, want default %d", env, got, defaultRunWaitAmberSeconds)
		}
	}
	t.Setenv("HIVE_FLEET_RUN_WAIT_AMBER_SECONDS", "120")
	if got := runWaitAmberSeconds(); got != 120 {
		t.Fatalf("env 120 with config 0: runWaitAmberSeconds = %d, want 120", got)
	}
}

func TestHiveHealthFor_GatewayFaultPrecedesInferredAppBroken(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	e := RegistryEntry{
		Online:    true,
		ACMMLevel: 4,
		Agents: []AgentSummary{{
			Name: "quality", State: agentStateRunning, Backend: "litellm",
			Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true, CanMerge: true,
		}},
		GatewayHealth: []inferencehealth.GatewayStatus{{
			Name:        "litellm",
			ErrorClass:  inferencehealth.ClassDNS,
			LastErrorAt: now.Add(-time.Minute).Format(time.RFC3339),
		}},
	}
	v := hiveHealthFor(e, okRollup(), GitHubAppHealth{Bucket: ghAppBucketBroken}, 21, now)
	if v.State != HealthStateRed {
		t.Fatalf("state = %s, want red", v.State)
	}
	if v.Reason != "inference gateway 'litellm' unreachable (dns)" {
		t.Fatalf("reason = %q", v.Reason)
	}
	if v.Remediation == nil || !strings.Contains(v.Remediation.Action, "Settings → Model Gateways") {
		t.Fatalf("remediation = %+v, want Model Gateways hint", v.Remediation)
	}
}

func TestHiveHealthFor_GatewayDNSNamesEndpointHost(t *testing.T) {
	now := time.Date(2026, 9, 4, 23, 0, 0, 0, time.UTC)
	e := RegistryEntry{
		Online:    true,
		ACMMLevel: 4,
		Agents: []AgentSummary{{
			Name: "quality", State: agentStateRunning, Backend: "vllm", Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true, CanMerge: true,
		}},
		GatewayHealth: []inferencehealth.GatewayStatus{{
			Name: "vllm", Host: "hive-vllm-svc.hive-inference.svc.cluster.local", ErrorClass: inferencehealth.ClassDNS, LastErrorAt: now.Format(time.RFC3339),
		}},
	}
	v := hiveHealthFor(e, okRollup(), okApp(), 3, now)
	if want := "vllm endpoint hive-vllm-svc.hive-inference.svc.cluster.local not resolvable on this cluster — set inference.vllm.endpoint or disable"; v.Reason != want {
		t.Fatalf("reason = %q, want %q", v.Reason, want)
	}
}

func TestHiveHealthFor_UnusedGatewayFaultDoesNotShadowAppVerdict(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	e := RegistryEntry{
		Online:    true,
		ACMMLevel: 4,
		Agents: []AgentSummary{{
			Name: "quality", State: agentStateRunning, Backend: "claude",
			Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true, CanMerge: true,
		}},
		GatewayHealth: []inferencehealth.GatewayStatus{{
			Name:        "unused-litellm",
			ErrorClass:  inferencehealth.ClassDNS,
			LastErrorAt: now.Add(-time.Minute).Format(time.RFC3339),
		}},
	}
	v := hiveHealthFor(e, okRollup(), GitHubAppHealth{Bucket: ghAppBucketBroken}, 21, now)
	if v.Reason != "GitHub App broken" {
		t.Fatalf("reason = %q, want GitHub App broken because no agent uses the failing gateway", v.Reason)
	}
}

func TestHiveHealthFor_GatewayAuthReason(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	e := RegistryEntry{
		Online:    true,
		ACMMLevel: 4,
		Agents: []AgentSummary{{
			Name: "quality", State: agentStateRunning, Backend: "litellm",
			Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true, CanMerge: true,
		}},
		GatewayHealth: []inferencehealth.GatewayStatus{{
			Name:        "litellm",
			ErrorClass:  inferencehealth.ClassAuth,
			HTTPStatus:  http.StatusUnauthorized,
			LastErrorAt: now.Add(-time.Minute).Format(time.RFC3339),
		}},
	}
	v := hiveHealthFor(e, okRollup(), GitHubAppHealth{Bucket: ghAppBucketBroken, Detail: "GitHub App 123 broken"}, 21, now)
	if v.Reason != "inference gateway 'litellm' rejected key (401)" {
		t.Fatalf("reason = %q", v.Reason)
	}
}

func TestHiveHealthFor_GitHubAppStructuredReason(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	e := RegistryEntry{
		Online:               true,
		ACMMLevel:            4,
		GitHubAppState:       "not-installed",
		GitHubHost:           "github.ibm.com",
		GitHubAppID:          123,
		GitHubInstallationID: 456,
		GitHubAppErrorClass:  "installation-not-found",
		GitHubAppHTTPStatus:  404,
	}
	app := githubAppHealthFor(e, now)
	v := hiveHealthFor(e, okRollup(), app, 21, now)
	want := "GitHub App 123 on github.ibm.com: installation 456 not found (404) — reinstall or fix app_id/installation_id"
	if v.Reason != want {
		t.Fatalf("reason = %q, want %q", v.Reason, want)
	}
}

func TestHiveHealthFor_PerAgentQuotaUsesRollupInsteadOfPrecondition(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	e := RegistryEntry{
		Online:              true,
		ACMMLevel:           4,
		ProviderLimitReason: "1 agent(s) out of provider quota",
		ProviderLimitAgents: []string{"guide"},
	}
	rollup := agentFleetRollup{Expected: 3, Running: 2, Able: 2, Known: 3, Problems: 1, QuotaExhausted: 1}
	v := hiveHealthFor(e, rollup, okApp(), 21, now)
	if v.Reason != "1 agent(s) out of provider quota" {
		t.Fatalf("reason = %q, want per-agent quota rollup", v.Reason)
	}
}

func TestHiveHealthFor_StartFailureReasonBeatsGenericDown(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	reason := "starting failed ×2: copilot: no CLI prompt after launch (last 5m ago)"
	rollup := agentFleetRollup{Expected: 1, Known: 1, Problems: 1, StartFailures: 1, StartFailureReason: reason, DeadOrGone: 1}
	v := hiveHealthFor(RegistryEntry{Online: true, ACMMLevel: 4}, rollup, okApp(), 21, now)
	if v.Reason != reason {
		t.Fatalf("reason = %q, want precise start failure", v.Reason)
	}
}

// The verdict must band by ACMM level exactly as the operator defined:
// L1 no-output→green, L2 advisory-fresh→green, L3–L5 creates (unmerged is fine),
// L6 merges (unmerged+queued→red), with precondition + unknown gates on top.
func TestHiveHealthFor_ACMMBands(t *testing.T) {
	now := time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)
	rfc := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	recent := rfc(now.Add(-1 * time.Hour))      // within 12h
	oldTs := rfc(now.Add(-30 * time.Hour))      // outside 12h
	freshAdv := rfc(now.Add(-30 * time.Minute)) // within advisory freshness window

	base := func(level int) RegistryEntry {
		// Every base entry carries one on-duty agent with full write grants so
		// the freshness bands are actually exercised; the no-writers-on-duty
		// cases build their own agent sets.
		return RegistryEntry{Online: true, ACMMLevel: level, Agents: []AgentSummary{
			{Name: "quality", State: agentStateRunning, Enabled: true, ExpectedActive: true, Backend: "litellm",
				CanOpenIssue: true, CanOpenPR: true, CanMerge: true},
		}}
	}

	tests := []struct {
		name       string
		entry      RegistryEntry
		rollup     agentFleetRollup
		app        GitHubAppHealth
		queued     int
		wantState  string
		wantKind   string
		wantReason string // substring match, "" = don't check
	}{
		{
			name:      "L1 inception — no output ever, still green",
			entry:     base(1),
			rollup:    okRollup(),
			app:       okApp(),
			queued:    5,
			wantState: HealthStateGreen,
			wantKind:  "none",
		},
		{
			name:      "L1 inception — App broken is NOT a fault (no output to enable)",
			entry:     base(1),
			rollup:    okRollup(),
			app:       GitHubAppHealth{Bucket: ghAppBucketBroken},
			queued:    5,
			wantState: HealthStateGreen,
			wantKind:  "none",
		},
		{
			name: "L2 advisory fresh — green",
			entry: func() RegistryEntry {
				e := base(2)
				e.AdvisoryLastPostedAt = freshAdv
				return e
			}(),
			rollup:    okRollup(),
			app:       okApp(),
			queued:    3,
			wantState: HealthStateGreen,
			wantKind:  "advisory",
		},
		{
			name:      "L4 creates recent — green (unmerged is fine)",
			entry:     withActivity(base(4), ractivity("o/r", recent, recent, "", "")),
			rollup:    okRollup(),
			app:       okApp(),
			queued:    4,
			wantState: HealthStateGreen,
			wantKind:  "creates",
		},
		{
			name:      "L4 creates STALE with queued work — red",
			entry:     withActivity(base(4), ractivity("o/r", oldTs, oldTs, "", "")),
			rollup:    okRollup(),
			app:       okApp(),
			queued:    7,
			wantState: HealthStateRed,
			wantKind:  "creates",
		},
		{
			// Saturated-on-human: the write stream is stale ONLY because the
			// output is parked behind hold labels awaiting operator review —
			// agents produced, then stood down to avoid duplicating held work
			// (flashsystems/ess 2026-08-31: 14 held PRs covering all 28 queued
			// items read as "no write in 4d" solid red). Amber + explicit
			// reason, never red.
			name: "L4 creates stale, work queued, but PRs HELD for review — amber",
			entry: func() RegistryEntry {
				e := withActivity(base(4), ractivity("o/r", oldTs, oldTs, "", ""))
				held := 14
				e.HoldTotal = &held
				return e
			}(),
			rollup:     okRollup(),
			app:        okApp(),
			queued:     28,
			wantState:  HealthStateAmber,
			wantKind:   "creates",
			wantReason: "awaiting human review — 14 held for approval",
		},
		{
			name:      "L4 creates stale but queue EMPTY — green (idle, nothing to do)",
			entry:     withActivity(base(4), ractivity("o/r", oldTs, oldTs, "", "")),
			rollup:    okRollup(),
			app:       okApp(),
			queued:    0,
			wantState: HealthStateGreen,
			wantKind:  "creates",
		},
		{
			// The operator: "if it's writing comments then that is output".
			// An agent triaging a backlog — dismissing false positives in
			// comments, reviewing held PRs — is producing real output even on
			// a kick that creates nothing (live case: flashsystems/ess quality
			// read red while actively commenting through 28 queued items).
			name: "L4 creates stale but COMMENT recent, work queued — green",
			entry: func() RegistryEntry {
				r := ractivity("o/r", oldTs, oldTs, "", "")
				r.Comments = ActivityStatWire{Count: 3, NewestAt: recent}
				return withActivity(base(4), r)
			}(),
			rollup:    okRollup(),
			app:       okApp(),
			queued:    7,
			wantState: HealthStateGreen,
			wantKind:  "creates",
		},
		{
			name: "L4 creates stale but REVIEW recent, work queued — green",
			entry: func() RegistryEntry {
				r := ractivity("o/r", oldTs, oldTs, "", "")
				r.Reviews = ActivityStatWire{Count: 1, NewestAt: recent}
				return withActivity(base(4), r)
			}(),
			rollup:    okRollup(),
			app:       okApp(),
			queued:    7,
			wantState: HealthStateGreen,
			wantKind:  "creates",
		},
		{
			name:      "L6 merge recent — green",
			entry:     withActivity(base(6), ractivity("o/r", recent, recent, recent, "")),
			rollup:    okRollup(),
			app:       okApp(),
			queued:    2,
			wantState: HealthStateGreen,
			wantKind:  "merges",
		},
		{
			name:      "L6 created but NOT merged, work queued — red (this is what L6 catches)",
			entry:     withActivity(base(6), ractivity("o/r", recent, recent, oldTs, "")),
			rollup:    okRollup(),
			app:       okApp(),
			queued:    3,
			wantState: HealthStateRed,
			wantKind:  "merges",
		},
		{
			name:      "L4 App broken — red precondition (output impossible)",
			entry:     withActivity(base(4), ractivity("o/r", recent, recent, "", "")),
			rollup:    okRollup(),
			app:       GitHubAppHealth{Bucket: ghAppBucketBroken},
			queued:    3,
			wantState: HealthStateRed,
			wantKind:  "creates",
		},
		{
			name:      "L4 no agents running — red precondition",
			entry:     withActivity(base(4), ractivity("o/r", recent, recent, "", "")),
			rollup:    agentFleetRollup{Expected: 2, Running: 0, Known: 2},
			app:       okApp(),
			queued:    3,
			wantState: HealthStateRed,
			wantKind:  "creates",
		},
		{
			name:      "offline — unknown, never green",
			entry:     func() RegistryEntry { e := base(4); e.Online = false; return e }(),
			rollup:    okRollup(),
			app:       okApp(),
			queued:    3,
			wantState: HealthStateUnknown,
			wantKind:  "creates",
		},
		{
			name:      "legacy spoke (Known==0) — unknown, never green",
			entry:     withActivity(base(4), ractivity("o/r", recent, recent, "", "")),
			rollup:    agentFleetRollup{Expected: 2, Running: 2, Known: 0},
			app:       okApp(),
			queued:    3,
			wantState: HealthStateUnknown,
			wantKind:  "creates",
		},
		{
			// Live case (kellyaa/agent-newsletter): QUIET-mode L3 hive — every
			// create-granted agent paused, the one running agent holds no write
			// grants. It CANNOT create by configuration, so "no create output"
			// must not be a fault. Same spine as L1: absence of output the
			// configuration does not permit is never red.
			name: "L3 no create-capable agent on duty — green (quiet by design)",
			entry: func() RegistryEntry {
				e := base(3)
				e.Agents = []AgentSummary{
					// paused, HAS grants — off duty, doesn't count
					{Name: "sec-check", Enabled: false, ExpectedActive: false, CanOpenIssue: true, CanOpenPR: true},
					// on duty, NO write grants
					{Name: "scanner", State: agentStateRunning, Enabled: true, ExpectedActive: true},
				}
				return e
			}(),
			rollup:     okRollup(),
			app:        okApp(),
			queued:     4,
			wantState:  HealthStateGreen,
			wantKind:   "creates",
			wantReason: "create-capable agent(s) off: sec-check",
		},
		{
			// Live mcp-context-forge case: App installed and minting fine, but
			// the repo isn't ticked in the installation — spoke reports
			// githubAppState "repo-not-covered". The chip names it.
			name: "L2 GitHub App repo-not-covered — red names the state",
			entry: func() RegistryEntry {
				e := base(2)
				e.GitHubAppState = "repo-not-covered"
				return e
			}(),
			rollup:     okRollup(),
			app:        GitHubAppHealth{Bucket: ghAppBucketBroken, Status: "ok"},
			queued:     2,
			wantState:  HealthStateRed,
			wantKind:   "advisory",
			wantReason: "GitHub App: repo-not-covered",
		},
		{
			// Budget exhaustion outranks freshness banding: agents are halted,
			// so "no write in Nh" would bury the actual cause.
			name: "L4 budget exhausted — red names the cause",
			entry: func() RegistryEntry {
				e := withActivity(base(4), ractivity("o/r", oldTs, oldTs, "", ""))
				t := true
				e.BudgetExhausted = &t
				return e
			}(),
			rollup:     okRollup(),
			app:        okApp(),
			queued:     9,
			wantState:  HealthStateRed,
			wantKind:   "creates",
			wantReason: "budget exhausted",
		},
		{
			// Live jeejz/incubator-kie-drools case: the repo is a fork with the
			// Issues tab off, so the digest and every agent-filed issue 410.
			// The spoke's has_issues probe (#4329) reports it via AdvisoryError;
			// the chip must name the repo setting, not read "advisory stale".
			name: "L2 repo Issues disabled — red names the repo setting",
			entry: func() RegistryEntry {
				e := base(2)
				e.AdvisoryError = "no advisory issue resolved for incubator-kie-drools — digest not posted: Issues are disabled on jeejz/incubator-kie-drools (it is a fork, and GitHub disables Issues on forks by default)"
				return e
			}(),
			rollup:     okRollup(),
			app:        okApp(),
			queued:     2,
			wantState:  HealthStateRed,
			wantKind:   "advisory",
			wantReason: "repo Issues disabled",
		},
		{
			// Same condition at a create-judged level: agent-filed issues are
			// just as impossible, so the precondition outranks write banding.
			name: "L4 repo Issues disabled — red at create-judged levels too",
			entry: func() RegistryEntry {
				e := withActivity(base(4), ractivity("o/r", recent, "", "", ""))
				e.AdvisoryError = "digest not posted: Issues are disabled on o/r (common on forks)"
				return e
			}(),
			rollup:     okRollup(),
			app:        okApp(),
			queued:     3,
			wantState:  HealthStateRed,
			wantKind:   "creates",
			wantReason: "repo Issues disabled",
		},
		{
			// A generic advisory post error at L2 must not soften to "no
			// advisory yet" — the spoke proved the digest is wedged.
			name: "L2 advisory post error — red, not unknown",
			entry: func() RegistryEntry {
				e := base(2)
				e.AdvisoryError = "posting advisory digest to o/r#5: 502"
				return e
			}(),
			rollup:     okRollup(),
			app:        okApp(),
			queued:     2,
			wantState:  HealthStateRed,
			wantKind:   "advisory",
			wantReason: "advisory posting failing",
		},
		{
			// Onboarding exemption: an App never delivered can't post; that is
			// an install journey, not a fault (mirrors the staleness pill).
			name: "L2 advisory error while App awaiting delivery — not red",
			entry: func() RegistryEntry {
				e := base(2)
				e.AdvisoryError = "no advisory issue resolved for r — digest not posted"
				e.GitHubAppState = "not-installed"
				return e
			}(),
			rollup:     okRollup(),
			app:        okApp(),
			queued:     0,
			wantState:  HealthStateGreen,
			wantKind:   "advisory",
			wantReason: "queue empty — idle",
		},
		{
			// The real kellyaa wire shape: paused agents keep ExpectedActive
			// true (the governor still schedules them) and Enabled true — the
			// pause lives ONLY in State/Paused. The roster must read them as
			// off duty or a fully-paused hive shows a false red.
			name: "L3 grant-holders paused via state — green, reason names them",
			entry: func() RegistryEntry {
				e := base(3)
				e.Agents = []AgentSummary{
					{Name: "quality", State: agentStatePaused, Enabled: true, ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true},
					{Name: "scanner", State: agentStateRunning, Enabled: true, ExpectedActive: true},
				}
				return e
			}(),
			rollup:     okRollup(),
			app:        okApp(),
			queued:     4,
			wantState:  HealthStateGreen,
			wantKind:   "creates",
			wantReason: "create-capable agent(s) off: quality",
		},
		{
			// L6 twin: a merge-judged hive whose on-duty agents can create but
			// not merge is quiet-by-design for merges, not failing.
			name: "L6 no merge-capable agent on duty — green (quiet by design)",
			entry: func() RegistryEntry {
				e := base(6)
				e.Agents = []AgentSummary{
					{Name: "quality", State: agentStateRunning, Enabled: true, ExpectedActive: true,
						CanOpenIssue: true, CanOpenPR: true, CanMerge: false},
				}
				return e
			}(),
			rollup:     okRollup(),
			app:        okApp(),
			queued:     3,
			wantState:  HealthStateGreen,
			wantKind:   "merges",
			wantReason: "no merge-capable agent configured",
		},
		{
			// Correlation at L2: all agents paused → advisory staleness is
			// CAUSED by the pause, so the verdict names the off agents instead
			// of a bare "advisory stale" red.
			name: "L2 all agents off — green, reason names them",
			entry: func() RegistryEntry {
				e := base(2)
				e.Agents = []AgentSummary{
					{Name: "scanner", Enabled: false, ExpectedActive: false},
					{Name: "quality", Enabled: false, ExpectedActive: false},
				}
				return e
			}(),
			rollup:     agentFleetRollup{Expected: 0, Running: 0, Able: 0, Known: 2},
			app:        okApp(),
			queued:     2,
			wantState:  HealthStateGreen,
			wantKind:   "advisory",
			wantReason: "advisory-capable agent(s) off: scanner, quality",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := hiveHealthFor(tc.entry, tc.rollup, tc.app, tc.queued, now)
			if v.State != tc.wantState {
				t.Errorf("state = %q, want %q (reason: %q)", v.State, tc.wantState, v.Reason)
			}
			if v.OutputKind != tc.wantKind {
				t.Errorf("outputKind = %q, want %q", v.OutputKind, tc.wantKind)
			}
			if tc.wantReason != "" && !strings.Contains(v.Reason, tc.wantReason) {
				t.Errorf("reason = %q, want substring %q", v.Reason, tc.wantReason)
			}
		})
	}
}

func TestSanitizeRepoActivity(t *testing.T) {
	// nil in → nil out
	if got := sanitizeRepoActivity(nil); got != nil {
		t.Errorf("nil in should be nil out, got %+v", got)
	}
	// all-junk rows collapse to nil (not an empty "reported zero" summary)
	junk := []RepoActivityWire{{Repo: "   "}}
	if got := sanitizeRepoActivity(junk); got != nil {
		t.Errorf("all-junk should be nil, got %+v", got)
	}
	// negative counts clamp to 0; bad NewestAt → ""; good row survives
	in := []RepoActivityWire{{
		Repo:   "org/name",
		Issues: ActivityStatWire{Count: -5, NewestAt: "not-a-time"},
		PRs:    ActivityStatWire{Count: 3, NewestAt: "2026-08-22T10:00:00Z"},
		Agents: []AgentRepoActivityWire{{
			Agent:  " quality ",
			Merges: ActivityStatWire{Count: 2, NewestAt: "2026-08-22T11:00:00Z"},
		}, {Agent: "   "}},
	}}
	got := sanitizeRepoActivity(in)
	if len(got) != 1 {
		t.Fatalf("want 1 row, got %d", len(got))
	}
	if got[0].Issues.Count != 0 || got[0].Issues.NewestAt != "" {
		t.Errorf("negative count / bad ts not sanitized: %+v", got[0].Issues)
	}
	if got[0].PRs.Count != 3 || got[0].PRs.NewestAt == "" {
		t.Errorf("good PR stat mangled: %+v", got[0].PRs)
	}
	if len(got[0].Agents) != 1 || got[0].Agents[0].Agent != "quality" || got[0].Agents[0].Merges.Count != 2 {
		t.Errorf("agent activity not sanitized: %+v", got[0].Agents)
	}
}

func TestHiveHealthFor_OutputFreshnessTelemetryExplainsNoWrite(t *testing.T) {
	now := time.Date(2026, 9, 4, 15, 0, 0, 0, time.UTC)
	old := now.Add(-4 * 24 * time.Hour).UTC().Format(time.RFC3339)
	base := func() RegistryEntry {
		return withActivity(RegistryEntry{
			Online:    true,
			ACMMLevel: 4,
			Agents: []AgentSummary{{
				Name: "quality", State: agentStateRunning, Enabled: true,
				ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true,
			}},
		}, ractivity("o/r", old, old, "", ""))
	}
	tests := []struct {
		name       string
		mutate     func(*RegistryEntry)
		wantState  string
		wantReason string
	}{
		{
			name: "recent write-capable kick means pipeline broken",
			mutate: func(e *RegistryEntry) {
				e.LastKickDisposition = "kick-capable"
				e.LastWriteCapableKickAt = now.Add(-30 * time.Minute)
			},
			wantState:  HealthStateRed,
			wantReason: "pipeline broken — write-capable kick 30m ago but no writes (8 queued)",
		},
		{
			name: "governor idle means nothing due",
			mutate: func(e *RegistryEntry) {
				e.LastKickDisposition = "no-due-agents"
				e.LastKickSkipReason = "no agents due in the current governor mode"
				e.LastWriteCapableKickAt = now.Add(-4 * 24 * time.Hour)
			},
			wantState:  HealthStateAmber,
			wantReason: "nothing to write — governor idle since 2026-08-31T15:00:00Z (4d ago) because no agents due in the current governor mode",
		},
		{
			name: "advisory only band does not become pipeline red",
			mutate: func(e *RegistryEntry) {
				e.LastKickDisposition = "advisory-only"
				e.LastKickSkipReason = "ACMM advisory band produces advisory output, not writes"
			},
			wantState:  HealthStateAmber,
			wantReason: "advisory-only — ACMM advisory band produces advisory output, not writes",
		},
		{
			name: "not writable queued items explain stale stream",
			mutate: func(e *RegistryEntry) {
				e.LastKickDisposition = "agent-decided-not-writable"
				e.NotWritableQueued = 8
			},
			wantState:  HealthStateAmber,
			wantReason: "nothing writable — 8 queued deemed not writable",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := base()
			tt.mutate(&e)
			v := hiveHealthFor(e, okRollup(), okApp(), 8, now)
			if v.State != tt.wantState || v.Reason != tt.wantReason {
				t.Fatalf("verdict = %s/%q, want %s/%q", v.State, v.Reason, tt.wantState, tt.wantReason)
			}
		})
	}
}

func TestHiveHealthFor_OutputFreshnessLegacyKeepsNoWriteRed(t *testing.T) {
	now := time.Date(2026, 9, 4, 15, 0, 0, 0, time.UTC)
	old := now.Add(-4 * 24 * time.Hour).UTC().Format(time.RFC3339)
	e := withActivity(RegistryEntry{
		Online:    true,
		ACMMLevel: 4,
		Agents: []AgentSummary{{
			Name: "quality", State: agentStateRunning, Enabled: true,
			ExpectedActive: true, CanOpenIssue: true, CanOpenPR: true,
		}},
	}, ractivity("o/r", old, old, "", ""))
	v := hiveHealthFor(e, okRollup(), okApp(), 8, now)
	if v.State != HealthStateRed || v.Reason != "no write in 4d (8 queued)" {
		t.Fatalf("legacy verdict = %s/%q, want red/no write in 4d", v.State, v.Reason)
	}
}

func TestHiveHealthFor_AvailablePlaceholderSuppressesBrokenGitHubApp(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	brokenApp := GitHubAppHealth{
		Bucket: ghAppBucketBroken,
		Host:   "github.ibm.com",
		Detail: "GitHub App not installed on github.ibm.com",
	}

	// Unassigned vllm-d placeholder (status available, no repos): broken App leg
	// for the cluster forge must not turn the slot red.
	avail := RegistryEntry{
		ID:                "hosted-available-vllmd-260806-6vax",
		Org:               placeholderOrgPrefix + "vllmd-260806-6vax",
		ClusterID:         "vllm-d",
		GitHubHost:        "github.ibm.com",
		ProvStatus:        statusAvailable,
		Online:            true,
		ACMMLevel:         2,
		GitHubAppRequired: true,
		GitHubAppState:    "not-installed",
	}
	v := hiveHealthFor(avail, okRollup(), brokenApp, 0, now)
	if v.State == HealthStateRed {
		t.Fatalf("available placeholder with no repos got red verdict: %+v", v)
	}
	if v.State != HealthStateGreen {
		t.Fatalf("available placeholder verdict = %+v, want green", v)
	}

	// Same cluster with ForgeUnreachable reported: still not red, and
	// forgeUnreachableLabel continues to drive the amber nudge.
	availUnreachable := avail
	availUnreachable.ForgeUnreachable = true
	vUnreachable := hiveHealthFor(availUnreachable, okRollup(), brokenApp, 0, now)
	if vUnreachable.State == HealthStateRed {
		t.Fatalf("forge-unreachable available placeholder got red verdict: %+v", vUnreachable)
	}
	if got := forgeUnreachableLabel(availUnreachable); got != "forge unreachable (github.ibm.com)" {
		t.Fatalf("forgeUnreachableLabel = %q, want %q", got, "forge unreachable (github.ibm.com)")
	}

	// Once the slot is assigned and has repositories on the same cluster, the
	// App check applies again and goes red.
	assigned := avail
	assigned.Org = "ibm-org"
	assigned.Repos = []string{"ibm-org/model-svc"}
	assigned.PrimaryRepo = "model-svc"
	assigned.ProvStatus = statusAssigned
	vAssigned := hiveHealthFor(assigned, okRollup(), brokenApp, 0, now)
	if vAssigned.State != HealthStateRed || vAssigned.cause != causeAppBroken {
		t.Fatalf("assigned hive on same cluster = %+v, want red %s", vAssigned, causeAppBroken)
	}

	// An available entry that already carries repos is not repo-less, so the App
	// check still applies.
	availWithRepo := avail
	availWithRepo.Repos = []string{"ibm-org/model-svc"}
	vWithRepo := hiveHealthFor(availWithRepo, okRollup(), brokenApp, 0, now)
	if vWithRepo.State != HealthStateRed || vWithRepo.cause != causeAppBroken {
		t.Fatalf("available hive with repos = %+v, want red %s", vWithRepo, causeAppBroken)
	}
}
