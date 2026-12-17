package hub

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// stubChannelImageProbe installs the two hooks channelPublishedImageTarget uses
// WITHOUT clearing the monotonic floor, so a single test can change what the
// registry answers between two resolutions. stubChannelImageSelection resets the
// floor on install, which is right for independent tests and wrong for a test
// that is deliberately re-resolving the same channel.
func stubChannelImageProbe(t *testing.T, commits *[]branchSHAInfo, exists *map[string]bool, verified *bool) {
	t.Helper()
	resetChannelTargetFloorsForTest()
	origList := listChannelBranchCommits
	origExists := channelSpokeImageTagExists
	listChannelBranchCommits = func(string, *slog.Logger) []branchSHAInfo {
		if !*verified {
			return nil
		}
		return *commits
	}
	channelSpokeImageTagExists = func(tag string, _ *slog.Logger) (bool, bool) {
		if !*verified {
			return false, false
		}
		return (*exists)[shortSHA(tag)], true
	}
	t.Cleanup(func() {
		listChannelBranchCommits = origList
		channelSpokeImageTagExists = origExists
		resetChannelTargetFloorsForTest()
	})
}

// The regression this file exists for: on 2026-12-17 the :candidate target
// offered to a hive moved 6507313 -> 4cc2e77 -> 54f676e -> 1579abc inside 13
// minutes, and 4cc2e77 is a strict ANCESTOR of 6507313. The older answer came
// from the verification-unavailable fallback to the channel's floating tag.
// Once the hub has resolved a newer target for a channel, a later, weaker answer
// must never replace it.
func TestChannelTargetFloorRefusesOlderBuildWhenVerificationFails(t *testing.T) {
	commits := []branchSHAInfo{{SHA: "new7777"}, {SHA: "mid6666"}, {SHA: "old1111"}}
	exists := map[string]bool{"new7777": true, "mid6666": true, "old1111": true}
	verified := true
	stubChannelImageProbe(t, &commits, &exists, &verified)

	first := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "old1111", targetingLogger())
	if first.SHA != "new7777" {
		t.Fatalf("first resolution = %+v, want the newest published image new7777", first)
	}

	// GHCR rate-limits the per-SHA probes: the resolver falls back to the
	// floating tag, which is two commits older than what the hub already offered.
	verified = false
	second := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "old1111", targetingLogger())
	if second.SHA != "new7777" {
		t.Fatalf("second resolution = %+v, want the floor new7777, not the older floating tag old1111", second)
	}
	if !second.VerificationUnavailable {
		t.Error("the floored answer must still carry the verification-unavailable hint")
	}
}

// A channel that genuinely advances must still advance: the floor is a floor,
// not a pin.
func TestChannelTargetFloorAdvancesWithTheChannel(t *testing.T) {
	commits := []branchSHAInfo{{SHA: "ccc3333"}, {SHA: "bbb2222"}, {SHA: "aaa1111"}}
	exists := map[string]bool{"ccc3333": true, "bbb2222": true, "aaa1111": true}
	verified := true
	stubChannelImageProbe(t, &commits, &exists, &verified)

	first := channelPublishedImageTarget("v6", ReleaseChannelEdge, "aaa1111", targetingLogger())
	if first.SHA != "ccc3333" {
		t.Fatalf("first resolution = %+v, want ccc3333", first)
	}

	commits = []branchSHAInfo{{SHA: "eee5555"}, {SHA: "ddd4444"}, {SHA: "ccc3333"}, {SHA: "bbb2222"}, {SHA: "aaa1111"}}
	exists = map[string]bool{"eee5555": true, "ddd4444": true, "ccc3333": true, "bbb2222": true, "aaa1111": true}
	second := channelPublishedImageTarget("v6", ReleaseChannelEdge, "ccc3333", targetingLogger())
	if second.SHA != "eee5555" {
		t.Fatalf("second resolution = %+v, want the advanced target eee5555", second)
	}

	// And a stale answer after that still cannot pull it back to ccc3333.
	verified = false
	third := channelPublishedImageTarget("v6", ReleaseChannelEdge, "ccc3333", targetingLogger())
	if third.SHA != "eee5555" {
		t.Fatalf("third resolution = %+v, want the advanced floor eee5555", third)
	}
}

// A channel tag that itself moves BACKWARDS is a deliberate channel rollback by
// the release process. Honouring it is the difference between "monotonic" and
// "the fleet can never be rolled back"; the floor must yield.
func TestChannelTargetFloorHonoursDeliberateChannelRollback(t *testing.T) {
	commits := []branchSHAInfo{{SHA: "ccc3333"}, {SHA: "bbb2222"}, {SHA: "aaa1111"}}
	exists := map[string]bool{"ccc3333": true, "bbb2222": true, "aaa1111": true}
	verified := true
	stubChannelImageProbe(t, &commits, &exists, &verified)

	first := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "ccc3333", targetingLogger())
	if first.SHA != "ccc3333" {
		t.Fatalf("first resolution = %+v, want ccc3333", first)
	}

	// The release manager re-points :candidate at the older aaa1111 build, and
	// the ccc3333/bbb2222 per-SHA images are gone with the line they came from.
	exists = map[string]bool{"aaa1111": true}
	rolled := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "aaa1111", targetingLogger())
	if rolled.SHA != "aaa1111" {
		t.Fatalf("resolution after a channel re-point = %+v, want aaa1111 (the channel's own rollback)", rolled)
	}
}

// Repeated resolutions of unchanged inputs must produce the same target, however
// many times the registry is asked. This is the "target stability" property the
// dashboard and the heartbeat both rely on.
func TestChannelTargetIsStableAcrossRepeatedResolutions(t *testing.T) {
	commits := []branchSHAInfo{{SHA: "new7777"}, {SHA: "mid6666"}, {SHA: "old1111"}}
	exists := map[string]bool{"new7777": true, "mid6666": true, "old1111": true}
	verified := true
	stubChannelImageProbe(t, &commits, &exists, &verified)

	var want string
	for i := 0; i < 10; i++ {
		got := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "mid6666", targetingLogger())
		if got.SHA == "" {
			t.Fatalf("iteration %d: no target resolved", i)
		}
		if i == 0 {
			want = got.SHA
			continue
		}
		if got.SHA != want {
			t.Fatalf("iteration %d: target = %q, want the stable answer %q", i, got.SHA, want)
		}
		// Alternate a failed verification in: it must not perturb the answer.
		verified = !verified
	}
}

// An empty resolution (no per-SHA image published at all) must also keep the
// floor rather than blanking the target the dashboard and the arm path were
// already using.
func TestChannelTargetFloorHoldsThroughAnEmptyResolution(t *testing.T) {
	commits := []branchSHAInfo{{SHA: "new7777"}, {SHA: "old1111"}}
	exists := map[string]bool{"new7777": true, "old1111": true}
	verified := true
	stubChannelImageProbe(t, &commits, &exists, &verified)

	first := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "old1111", targetingLogger())
	if first.SHA != "new7777" {
		t.Fatalf("first resolution = %+v, want new7777", first)
	}

	// Every image probe now answers "not published", with a nil logger: the
	// resolver finds no target, and the floor must still answer.
	exists = map[string]bool{}
	second := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "old1111", nil)
	if second.SHA != "new7777" {
		t.Fatalf("resolution with no published image = %+v, want the floor new7777", second)
	}
}

// A floor older than its TTL is forgotten, so a channel that legitimately moved
// to a different line is not pinned forward by an answer from another era.
func TestChannelTargetFloorExpires(t *testing.T) {
	commits := []branchSHAInfo{{SHA: "new7777"}, {SHA: "old1111"}}
	exists := map[string]bool{"old1111": true}
	verified := true
	stubChannelImageProbe(t, &commits, &exists, &verified)

	channelTargetFloorMu.Lock()
	channelTargetFloor[channelTargetFloorKey("v6", ReleaseChannelCandidate)] = channelTargetFloorEntry{
		floating: "old1111",
		target:   "new7777",
		at:       time.Now().Add(-2 * channelTargetFloorTTL),
	}
	channelTargetFloorMu.Unlock()

	got := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "old1111", targetingLogger())
	if got.SHA != "old1111" {
		t.Fatalf("target = %+v, want the expired floor to be ignored and old1111 returned", got)
	}
}

// :stable is promotion-gated: its target is the channel tag's own commit, and
// the branch-position walk (which the floor orders by) does not apply.
func TestChannelTargetFloorLeavesPromotionGatedChannelsAlone(t *testing.T) {
	commits := []branchSHAInfo{{SHA: "new7777"}, {SHA: "old1111"}}
	exists := map[string]bool{"new7777": true, "old1111": true}
	verified := true
	stubChannelImageProbe(t, &commits, &exists, &verified)

	first := channelPublishedImageTarget("v6", ReleaseChannelStable, "new7777", targetingLogger())
	if first.SHA != "new7777" || !first.PromotionGated {
		t.Fatalf("stable target = %+v, want the promotion-gated channel commit new7777", first)
	}
	// A promotion cannot move backwards in practice, but if it did, the
	// promotion gate — not the floor — decides.
	second := channelPublishedImageTarget("v6", ReleaseChannelStable, "old1111", targetingLogger())
	if second.SHA != "old1111" || !second.PromotionGated {
		t.Fatalf("stable target after re-point = %+v, want the channel's own commit old1111", second)
	}
}

// An upgrade instruction must be gated on PROOF, not on the absence of an
// answer: commitAtOrAheadOfTarget collapses "not at or ahead" and "not resolved
// yet" into one false, and reading the second as permission to roll is how a
// hive gets moved backwards.
func TestCommitOrderProvenNewerDistinguishesUnknownFromOlder(t *testing.T) {
	resetCommitOrderState(t)

	if commitOrderProvenNewer("aaaaaaa", "bbbbbbb", targetingLogger()) {
		t.Error("an unresolved pair must not read as proven newer")
	}
	seedCommitOrder("aaaaaaa", "bbbbbbb", false)
	if !commitOrderProvenNewer("aaaaaaa", "bbbbbbb", targetingLogger()) {
		t.Error("a pair resolved as 'running is behind' must read as proven newer")
	}
	seedCommitOrder("ccccc11", "bbbbbbb", true)
	if commitOrderProvenNewer("ccccc11", "bbbbbbb", targetingLogger()) {
		t.Error("a running build at or ahead of the target must not read as proven newer")
	}
	if commitOrderProvenNewer("bbbbbbb", "bbbbbbb", targetingLogger()) {
		t.Error("the same commit is not a newer target")
	}
}

// The heartbeat must not deliver a channel target whose ancestry is still
// unknown, and must deliver it as soon as the answer is known. Before this, the
// first beat after a hub restart (cold ancestry cache) armed whatever the
// channel resolved to, older or not.
func TestHeartbeatWithholdsChannelUpgradeUntilAncestryIsKnown(t *testing.T) {
	resetCommitOrderState(t)
	resetChannelTargetFloorsForTest()
	stubBranchHead(t, "v6", "526ef71")
	stubChannelRevisions(t, map[string]string{ReleaseChannelCandidate: "77ba848"})
	srv := newHubServerForTest(t)
	srv.setHubSecret("")

	payload := `{"hive_id":"cold-cache","git_hash":"old1111","git_branch":"v6","auto_upgrade":true,` +
		`"image_ref":"ghcr.io/hivecommons/hive:candidate"}`

	if resp := postChannelHeartbeat(t, srv, payload); resp.UpgradeTo != "" {
		t.Fatalf("first beat upgrade_to = %q, want empty while the ancestry is unresolved", resp.UpgradeTo)
	}
	// The compare resolves in the background; here we state the answer directly.
	seedCommitOrder("old1111", "77ba848", false)
	if resp := postChannelHeartbeat(t, srv, payload); resp.UpgradeTo != "77ba848" {
		t.Fatalf("second beat upgrade_to = %q, want the proven-newer target 77ba848", resp.UpgradeTo)
	}
}

// A hub-managed hive armed at one target, then found running AHEAD of its
// channel's commit, must be drained rather than re-aimed backwards. This is the
// explicit form of the rollback refusal: the hub says so instead of silently
// rolling the hive and leaving the dashboard to infer "rolled externally".
func TestHeartbeatDrainsAnArmedUpgradeWhenTheSpokeIsAheadOfItsChannel(t *testing.T) {
	resetCommitOrderState(t)
	resetChannelTargetFloorsForTest()
	stubBranchHead(t, "v6", "0056109")
	// Both channels are stubbed because armHubManagedUpgrade registers the hive
	// through a heartbeat that still reports the old :stable image.
	stubChannelRevisions(t, map[string]string{ReleaseChannelCandidate: "55bd2bc", ReleaseChannelStable: "55bd2bc"})
	seedCommitOrder("ahead11", "55bd2bc", true) // the spoke already passed the channel
	srv := newHubServerForTest(t)
	srv.setHubSecret("")
	armHubManagedUpgrade(t, srv, "ahead-managed", "ahead11", "0056109")

	resp := postChannelHeartbeat(t, srv,
		`{"hive_id":"ahead-managed","git_hash":"ahead11","git_branch":"v6","auto_upgrade":false,`+
			`"image_ref":"ghcr.io/hivecommons/hive:candidate"}`)

	if resp.UpgradeTo != "" {
		t.Fatalf("upgrade_to = %q, want empty — the armed target would roll the hive backwards", resp.UpgradeTo)
	}
	srv.mu.RLock()
	_, armed := srv.heartbeatUpgrade["ahead-managed"]
	srv.mu.RUnlock()
	if armed {
		t.Error("the armed upgrade was not drained for a spoke ahead of its channel")
	}
}

// The manual Upgrade button must never arm a rollback. With the target proven
// older than the running build the request is the ordinary already-current
// no-op: nothing is latched, nothing is armed, and the reason names both
// commits so the operator sees why.
func TestHandleUpgradeHiveNeverArmsAnOlderTarget(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	resetCommitOrderState(t)
	stubChannelRevisions(t, map[string]string{ReleaseChannelCandidate: "aaaaaaa"})
	seedLatestSHA(t, "v6", "aaaaaaa")
	// running bbbbbbb is a descendant of the channel's commit aaaaaaa.
	seedCommitOrder("bbbbbbb", "aaaaaaa", true)

	mkUser(t, "alice")
	if err := saveSaaSHive(&SaaSHive{
		ID:             "h-rollback",
		Owner:          "alice",
		ClusterID:      "vllm-d",
		TrackedChannel: ReleaseChannelCandidate,
	}); err != nil {
		t.Fatalf("save hive: %v", err)
	}
	s := &HubServer{
		hubSecret: testHubSecret,
		logger:    slog.Default(),
		clusters:  map[string]ClusterConfig{"vllm-d": {ID: "vllm-d"}},
	}
	s.registry.Hives = []RegistryEntry{{
		ID:            "h-rollback",
		GitBranch:     "v6",
		GitHash:       "bbbbbbb",
		ImageRef:      "ghcr.io/hivecommons/hive:candidate",
		LastHeartbeat: time.Now().UTC().Format(time.RFC3339),
	}}

	rec := httptest.NewRecorder()
	req := setPathValue(reqWithUser("POST", "/up", "", "alice"), "id", "h-rollback")
	s.handleUpgradeHive(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var body upgradeNoopResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %s: %v", rec.Body.String(), err)
	}
	if body.Status != upgradeStatusCurrent {
		t.Errorf("status = %q, want %q", body.Status, upgradeStatusCurrent)
	}
	if !strings.Contains(body.Message, "bbbbbbb") || !strings.Contains(body.Message, "aaaaaaa") {
		t.Errorf("the reason must name the running build and the older target, got %q", body.Message)
	}
	s.mu.Lock()
	armed := s.heartbeatUpgrade["h-rollback"]
	var latched bool
	for i := range s.registry.Hives {
		if s.registry.Hives[i].ID == "h-rollback" {
			latched = s.registry.Hives[i].Upgrading || s.registry.Hives[i].UpgradeTarget != ""
		}
	}
	s.mu.Unlock()
	if armed != "" {
		t.Errorf("heartbeat fallback armed with %q, want nothing armed", armed)
	}
	if latched {
		t.Error("the upgrade latch was set for a refused rollback")
	}
}

// runningBuildAheadOfTarget is the predicate behind the manual guard. A compare
// failure is not evidence of a downgrade, so it must not block a real upgrade.
func TestRunningBuildAheadOfTargetFailsOpenOnlyOnErrors(t *testing.T) {
	resetCommitOrderState(t)
	s := &HubServer{logger: targetingLogger()}

	if s.runningBuildAheadOfTarget("", "aaaaaaa") || s.runningBuildAheadOfTarget("aaaaaaa", "") {
		t.Error("empty inputs must not read as a downgrade")
	}
	if !s.runningBuildAheadOfTarget("aaaaaaa", "aaaaaaa") {
		t.Error("the same commit is not an upgrade")
	}
	// Unknown pair, and the compare API (stubbed offline in TestMain) fails:
	// allow, having logged.
	if s.runningBuildAheadOfTarget("bbbbbbb", "aaaaaaa") {
		t.Error("an unresolvable compare must not be reported as a proven downgrade")
	}
	seedCommitOrder("bbbbbbb", "aaaaaaa", true)
	if !s.runningBuildAheadOfTarget("bbbbbbb", "aaaaaaa") {
		t.Error("a running build proven at or ahead of the target is a downgrade")
	}
}

// A genuine forward upgrade must never be read as a downgrade. The compare
// stub answers like GitHub: compare base...head is "ahead" only when head is a
// strict descendant of base. Here the target bbbbbbb descends from the running
// build aaaaaaa, so neither the inline resolve nor the cached answer it leaves
// behind may refuse the upgrade, and the heartbeat predicate must permit it.
func TestForwardUpgradeIsNeverReadAsADowngrade(t *testing.T) {
	resetCommitOrderState(t)
	stubCommitCompare(func(base, head string, _ *slog.Logger) (string, error) {
		if base == "aaaaaaa" && head == "bbbbbbb" {
			return "ahead", nil
		}
		if base == "bbbbbbb" && head == "aaaaaaa" {
			return "behind", nil
		}
		return "", fmt.Errorf("unexpected compare %s...%s", base, head)
	})
	s := &HubServer{logger: targetingLogger()}

	// Cold cache: resolved inline.
	if s.runningBuildAheadOfTarget("aaaaaaa", "bbbbbbb") {
		t.Fatal("a target that descends from the running build was refused as a downgrade (cold cache)")
	}
	// Warm cache: the answer the inline resolve stored must agree.
	if s.runningBuildAheadOfTarget("aaaaaaa", "bbbbbbb") {
		t.Fatal("a target that descends from the running build was refused as a downgrade (cached)")
	}
	// The reverse move is a real rollback.
	if !s.runningBuildAheadOfTarget("bbbbbbb", "aaaaaaa") {
		t.Fatal("moving from bbbbbbb back to its ancestor aaaaaaa must be refused")
	}

	resetCommitOrderState(t)
	seedCommitOrder("aaaaaaa", "bbbbbbb", false) // running aaaaaaa is behind target bbbbbbb
	seedCommitOrder("bbbbbbb", "aaaaaaa", true)  // running bbbbbbb is ahead of target aaaaaaa
	if !commitOrderProvenNewer("aaaaaaa", "bbbbbbb", targetingLogger()) {
		t.Error("a forward move must read as proven newer")
	}
	if commitOrderProvenNewer("bbbbbbb", "aaaaaaa", targetingLogger()) {
		t.Error("a rollback must not read as proven newer")
	}
}

// The floor has to survive the CALLER, not just the resolver. reachableUpgradeTarget
// used to replace the resolved target with the channel tag's own commit whenever
// verification was unavailable, which is precisely the rate-limited-GHCR or
// failed-listing case the floor exists for: the resolver held the floor and the
// caller threw it away, so the 6507313 -> 4cc2e77 drift still reached every
// upgrade decision.
func TestReachableTargetKeepsTheFloorWhenVerificationUnavailable(t *testing.T) {
	resetCommitOrderState(t)
	stubChannelRevisions(t, map[string]string{ReleaseChannelCandidate: "old1111"})
	commits := []branchSHAInfo{{SHA: "new7777"}, {SHA: "mid6666"}, {SHA: "old1111"}}
	exists := map[string]bool{"new7777": true, "mid6666": true, "old1111": true}
	verified := true
	stubChannelImageProbe(t, &commits, &exists, &verified)
	s := &HubServer{logger: targetingLogger()}

	first := s.reachableUpgradeTarget("v6", "ghcr.io/hivecommons/hive:candidate", ReleaseChannelCandidate)
	if first.SHA != "new7777" || first.ChannelSHA != "old1111" || !first.Resolved {
		t.Fatalf("verified reachable target = %+v, want SHA new7777, channel commit old1111, resolved", first)
	}

	// GHCR now rate-limits every per-SHA probe. The channel tag still carries
	// old1111, two commits behind the newest build the hub already resolved.
	verified = false
	second := s.reachableUpgradeTarget("v6", "ghcr.io/hivecommons/hive:candidate", ReleaseChannelCandidate)
	if second.SHA != "new7777" {
		t.Fatalf("unverified reachable target = %+v, want the floored new7777, not the older channel commit old1111", second)
	}
	if second.ChannelSHA != "old1111" {
		t.Errorf("ChannelSHA = %q, want old1111 so the caller still knows the tag lags the target", second.ChannelSHA)
	}
	if !second.Resolved {
		t.Error("a floored answer is a real target and must stay Resolved")
	}
	// The channel tag does not carry the target, so the hub must pin the SHA
	// rather than instructing a re-pull of :candidate.
	if tag := channelTagCarryingTarget(second, second.SHA, targetingLogger()); tag != "" {
		t.Errorf("channelTagCarryingTarget = %q, want empty — the tag lags the floored target", tag)
	}
}

// A deliberate channel rollback that happens to coincide with a failed listing
// must still be honoured once the listing recovers. A hold therefore may not
// overwrite the stored floating commit, or the evidence that the tag moved
// backwards is gone and the withdrawn build is offered until the hub restarts.
func TestChannelTargetFloorKeepsRollbackEvidenceThroughAFailedListing(t *testing.T) {
	commits := []branchSHAInfo{{SHA: "ccc3333"}, {SHA: "bbb2222"}, {SHA: "aaa1111"}}
	exists := map[string]bool{"ccc3333": true, "bbb2222": true, "aaa1111": true}
	verified := true
	stubChannelImageProbe(t, &commits, &exists, &verified)

	first := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "ccc3333", targetingLogger())
	if first.SHA != "ccc3333" {
		t.Fatalf("first resolution = %+v, want ccc3333", first)
	}

	// The release manager re-points :candidate back at aaa1111, and the listing
	// fails in the same window.
	verified = false
	held := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "aaa1111", targetingLogger())
	if held.SHA != "ccc3333" {
		t.Fatalf("resolution during the failed listing = %+v, want the floor ccc3333", held)
	}

	// The listing recovers and shows the re-point: only aaa1111 is still
	// published. The rollback is genuine and must win.
	verified = true
	exists = map[string]bool{"aaa1111": true}
	rolled := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "aaa1111", targetingLogger())
	if rolled.SHA != "aaa1111" {
		t.Fatalf("resolution after the listing recovered = %+v, want the channel's rollback target aaa1111", rolled)
	}
}

// A hold must not refresh the floor's timestamp, or a withdrawn build is offered
// for ever instead of ageing out per channelTargetFloorTTL.
func TestChannelTargetFloorHoldDoesNotRefreshTheTTL(t *testing.T) {
	commits := []branchSHAInfo{{SHA: "new7777"}, {SHA: "old1111"}}
	exists := map[string]bool{"new7777": true, "old1111": true}
	verified := true
	stubChannelImageProbe(t, &commits, &exists, &verified)

	if got := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "old1111", targetingLogger()); got.SHA != "new7777" {
		t.Fatalf("first resolution = %+v, want new7777", got)
	}
	// Age the floor to just inside its TTL, then hold repeatedly.
	channelTargetFloorMu.Lock()
	entry := channelTargetFloor[channelTargetFloorKey("v6", ReleaseChannelCandidate)]
	entry.at = time.Now().Add(-channelTargetFloorTTL + time.Minute)
	channelTargetFloor[channelTargetFloorKey("v6", ReleaseChannelCandidate)] = entry
	channelTargetFloorMu.Unlock()

	verified = false
	for i := 0; i < 3; i++ {
		if got := channelPublishedImageTarget("v6", ReleaseChannelCandidate, "old1111", targetingLogger()); got.SHA != "new7777" {
			t.Fatalf("hold %d = %+v, want the floor new7777", i, got)
		}
	}
	channelTargetFloorMu.Lock()
	aged := channelTargetFloor[channelTargetFloorKey("v6", ReleaseChannelCandidate)].at
	channelTargetFloorMu.Unlock()
	if time.Since(aged) < channelTargetFloorTTL-time.Minute {
		t.Error("a hold refreshed the floor timestamp; the floor would never age out")
	}
}

// The floor decision is read-decide-write under one lock because heartbeat
// handlers resolve concurrently. Split across two lock acquisitions, a goroutine
// that read the floor before a newer target landed could write an older target
// back afterwards, transiently lowering it.
func TestChannelTargetFloorConcurrentUpdatesCannotLowerIt(t *testing.T) {
	resetChannelTargetFloorsForTest()
	commits := []branchSHAInfo{
		{SHA: "eee5555"}, {SHA: "ddd4444"}, {SHA: "ccc3333"}, {SHA: "bbb2222"}, {SHA: "aaa1111"},
	}
	const channel = ReleaseChannelCandidate
	// Every concurrent resolution reports the SAME floating commit, so the
	// deliberate-rollback branch cannot fire and the only thing under test is
	// whether a weaker answer can overwrite a stronger one.
	resolve := func(sha string) behindTarget {
		return applyChannelTargetFloor("v6", channel,
			behindTarget{SHA: sha, Ref: ":" + channel, Channel: true, FloatingSHA: "ccc3333"}, commits, nil)
	}
	if got := resolve("ccc3333"); got.SHA != "ccc3333" {
		t.Fatalf("floor established at %q, want ccc3333", got.SHA)
	}

	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				resolve("eee5555") // the newest reachable build
				return
			}
			resolve("bbb2222") // an older build, e.g. from a partial listing
		}(i)
	}
	wg.Wait()

	if got := resolve("aaa1111"); got.SHA != "eee5555" {
		t.Fatalf("floor after concurrent updates = %q, want the newest eee5555 (a weaker answer lowered it)", got.SHA)
	}
	channelTargetFloorMu.Lock()
	stored := channelTargetFloor[channelTargetFloorKey("v6", channel)].target
	channelTargetFloorMu.Unlock()
	if stored != "eee5555" {
		t.Fatalf("stored floor = %q, want eee5555", stored)
	}
}
