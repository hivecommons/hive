package hub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// seedSelfServiceRegistry puts the registry entry a self-hosted hive's
// heartbeats would have created, so the list handler can read its build.
func seedSelfServiceRegistry(env *selfServiceTestEnv, e RegistryEntry) {
	env.s.mu.Lock()
	defer env.s.mu.Unlock()
	env.s.registry.Hives = append(env.s.registry.Hives, e)
}

func listOneSelfServiceHive(t *testing.T, env *selfServiceTestEnv) selfServiceHiveView {
	t.Helper()
	views := decodeList(t, env.list(t, selfServiceTestUser))
	if len(views) != 1 {
		t.Fatalf("list returned %d hives, want 1", len(views))
	}
	return views[0]
}

// #24914 test 1: a byo- hive whose heartbeat reports a version and a
// :candidate image shows the commit, the channel and how far it is behind
// the candidate tip, measured the way hosted rows measure it.
func TestSelfServiceListShowsBuildChannelAndBehind(t *testing.T) {
	env := newSelfServiceTestEnv(t)
	id, _ := env.registerHappy(t)

	resetCommitBehindState(t)
	stubBranchHead(t, "v6", "87b2b02")
	stubChannelRevisions(t, map[string]string{"candidate": "21b30e8"})
	stubChannelImageVerificationUnavailable(t)
	if sha := channelRevisionSHA("candidate", env.s.logger); sha != "21b30e8" {
		t.Fatalf("channel prime = %q", sha)
	}
	commitBehindMu.Lock()
	commitBehindCache[commitBehindKey{base: "df9b867", head: "21b30e8"}] = commitBehindValue{count: 4, known: true}
	commitBehindMu.Unlock()

	seedSelfServiceRegistry(env, RegistryEntry{
		ID: id, Online: true, Version: "v6.3.0",
		GitHash: "df9b8671234567890abcdef1234567890abcdef1", GitBranch: "v6",
		ImageRef: "ghcr.io/hivecommons/hive:candidate", SpokeAutoUpgrade: true,
	})

	b := listOneSelfServiceHive(t, env).Build
	if b == nil {
		t.Fatal("build is missing for a hive that reported its version")
	}
	if b.GitHash != "df9b867" || b.Version != "v6.3.0" {
		t.Errorf("commit/version = %q/%q, want df9b867/v6.3.0", b.GitHash, b.Version)
	}
	if b.Channel != "candidate" || b.ImageTag != "" {
		t.Errorf("channel/tag = %q/%q, want candidate and no tag", b.Channel, b.ImageTag)
	}
	if !b.AutoUpgrade {
		t.Error("auto_upgrade from the heartbeat is not shown")
	}
	if b.CommitsBehind == nil || *b.CommitsBehind != 4 {
		t.Errorf("commits_behind = %v, want 4 behind the candidate tip", b.CommitsBehind)
	}
	if b.BehindRef != ":candidate" {
		t.Errorf("behind_ref = %q, want :candidate", b.BehindRef)
	}
}

// A pinned or branch tag is not a channel: the entry names the tag instead.
func TestSelfServiceBuildNamesNonChannelTag(t *testing.T) {
	s := &HubServer{logger: targetingLogger()}
	b := s.selfServiceBuildFor(&RegistryEntry{Version: "v6.3.0", ImageRef: "ghcr.io/hivecommons/hive:526ef71"})
	if b == nil || b.Channel != "" || b.ImageTag != "526ef71" {
		t.Fatalf("build = %+v, want no channel and image_tag 526ef71", b)
	}
}

// #24914 test 2: a reported upgrade failure shows on the entry with its error.
func TestSelfServiceListShowsUpgradeFailure(t *testing.T) {
	env := newSelfServiceTestEnv(t)
	id, _ := env.registerHappy(t)
	failedAt := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	seedSelfServiceRegistry(env, RegistryEntry{
		ID: id, Online: true, Version: "v6.3.0",
		UpgradeFailed: true, UpgradeError: "image pull failed: manifest unknown", UpgradeFailedAt: failedAt,
	})

	b := listOneSelfServiceHive(t, env).Build
	if b == nil || !b.UpgradeFailed {
		t.Fatalf("build = %+v, want upgrade_failed", b)
	}
	if b.UpgradeError != "image pull failed: manifest unknown" {
		t.Errorf("upgrade_error = %q", b.UpgradeError)
	}
	if b.UpgradeFailedAt == nil || !b.UpgradeFailedAt.Equal(failedAt) {
		t.Errorf("upgrade_failed_at = %v, want %v", b.UpgradeFailedAt, failedAt)
	}
}

// An upgrade finishing through a process restart shows as pending restart,
// with the spoke's reason; the restart reason never shows outside an upgrade.
func TestSelfServiceBuildPendingRestart(t *testing.T) {
	s := &HubServer{logger: targetingLogger()}
	b := s.selfServiceBuildFor(&RegistryEntry{Upgrading: true, UpgradeTarget: "candidate", UpgradeRestartFallback: "deployment not patchable"})
	if b == nil || !b.Upgrading || b.UpgradeTarget != "candidate" || !b.UpgradePendingRestart || b.RestartReason != "deployment not patchable" {
		t.Fatalf("build = %+v, want upgrading to candidate with a pending restart", b)
	}
	if b := s.selfServiceBuildFor(&RegistryEntry{Version: "v6.3.0", UpgradeRestartFallback: "stale"}); b == nil || b.UpgradePendingRestart || b.RestartReason != "" {
		t.Fatalf("build = %+v, want no pending restart when not upgrading", b)
	}
}

// #24914 test 4: an older spoke that reports none of the build fields, and a
// hive that has not heartbeated at all, still list, with no build part.
func TestSelfServiceListWithoutBuildFields(t *testing.T) {
	env := newSelfServiceTestEnv(t)
	id, _ := env.registerHappy(t)

	if v := listOneSelfServiceHive(t, env); v.Build != nil {
		t.Fatalf("a hive with no heartbeat shows a build: %+v", v.Build)
	}
	seedSelfServiceRegistry(env, RegistryEntry{ID: id, Online: true})
	v := listOneSelfServiceHive(t, env)
	if !v.Online {
		t.Error("the entry is not online after its heartbeat")
	}
	if v.Build != nil {
		t.Fatalf("an older spoke that reported no build fields shows a build: %+v", v.Build)
	}
}

func TestSelfServiceUpgradeReportSurvivesMinimalHeartbeat(t *testing.T) {
	env := newSelfServiceTestEnv(t)
	// Authenticate with the hive's own key: blanking the hub secret instead
	// would also invalidate the owner's session cookie the list call uses.
	id, key := env.registerHappy(t)
	beat := func(fields string) {
		t.Helper()
		body := `{"hive_id":"` + id + `","org":"alice",` + fields + `}`
		req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		env.s.handleHeartbeat(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("heartbeat status %d: %s", w.Code, w.Body.String())
		}
	}
	beat(`"self_service_upgrade":{"runtime":"podman-quadlet","schedule":"external","last_outcome":{"target":"1234567","outcome":"done","endedAt":"2026-12-17T12:00:00Z"}}`)
	beat(`"stats_stale":true`)
	b := listOneSelfServiceHive(t, env).Build
	if b == nil || b.UpgradeDetails == nil || b.UpgradeDetails.Runtime != "podman-quadlet" || b.UpgradeDetails.Schedule != "external" {
		t.Fatalf("want the reported runtime and schedule after a minimal heartbeat, got %+v", b)
	}
	if history := b.UpgradeDetails.History; len(history) != 1 || history[0].Target != "1234567" || history[0].Outcome != "done" {
		t.Fatalf("want one successful upgrade in history, got %+v", history)
	}
	if views := decodeList(t, env.list(t, "bob")); len(views) != 0 {
		t.Fatal("another user can see the self-hosted hive's upgrade report")
	}
	beat(`"version":"old-spoke"`)
	if b := listOneSelfServiceHive(t, env).Build; b == nil || b.UpgradeDetails != nil {
		t.Fatalf("full older-spoke heartbeat should omit upgrade details, got %+v", b)
	}
}

// A reported failed attempt keeps its history row but stops driving the
// "upgrade failed" badge once the hive runs a different commit: an external
// upgrade rewrites neither spoke record, so the row would otherwise stay red.
func TestSelfServiceBuildReportedFailureClearsAfterRecovery(t *testing.T) {
	s := &HubServer{logger: targetingLogger()}
	failed := &spoke.UpgradeAttempt{Target: "bbbbbbb", From: "aaaaaaa", Outcome: "failed",
		EndedAt: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)}
	report := &spoke.SelfServiceUpgradeReport{Runtime: "docker-compose", Schedule: "external", LastOutcome: failed}

	b := s.selfServiceBuildFor(&RegistryEntry{GitHash: "aaaaaaa0123456789", SelfServiceUpgrade: report})
	if b == nil || !b.UpgradeFailed {
		t.Fatalf("still on the starting commit: want upgrade_failed, got %+v", b)
	}
	for name, running := range map[string]string{"moved externally": "ccccccc0123456789", "landed on target": "bbbbbbb0123456789"} {
		b := s.selfServiceBuildFor(&RegistryEntry{GitHash: running, SelfServiceUpgrade: report})
		if b == nil || b.UpgradeFailed || b.UpgradeFailedAt != nil {
			t.Errorf("%s: a recovered hive still shows upgrade failed: %+v", name, b)
		}
		if b == nil || b.UpgradeDetails == nil || len(b.UpgradeDetails.History) != 1 || b.UpgradeDetails.History[0].Outcome != "failed" {
			t.Errorf("%s: want the failed attempt kept in history, got %+v", name, b)
		}
	}
}

// The registry latch and a current reported failure are the same attempt:
// one history row carrying the latch's cause, and the error is not blanked,
// even though their timestamps come from different clocks.
func TestSelfServiceBuildFailureListedOnce(t *testing.T) {
	s := &HubServer{logger: targetingLogger()}
	spokeEnded := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	hubLatched := spokeEnded.Add(-3 * time.Second) // hub clock behind the spoke's
	b := s.selfServiceBuildFor(&RegistryEntry{
		GitHash: "aaaaaaa0123456789", UpgradeFailed: true, UpgradeError: "image pull failed", UpgradeFailedAt: hubLatched,
		SelfServiceUpgrade: &spoke.SelfServiceUpgradeReport{LastOutcome: &spoke.UpgradeAttempt{
			Target: "bbbbbbb", From: "aaaaaaa", Outcome: "failed", EndedAt: spokeEnded}},
	})
	if b == nil || !b.UpgradeFailed || b.UpgradeError != "image pull failed" {
		t.Fatalf("want upgrade_failed with the registry cause kept, got %+v", b)
	}
	h := b.UpgradeDetails.History
	if len(h) != 1 || h[0].Target != "bbbbbbb" || h[0].Reason != "image pull failed" {
		t.Fatalf("want one failed row with target and cause, got %+v", h)
	}
}
