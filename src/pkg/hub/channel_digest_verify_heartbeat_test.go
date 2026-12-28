package hub

// server.go — the heartbeat side of digest-verifiable deployment (#26127):
//
//   - image_digest is normalized (sanitizeImageDigest) into the registry
//     entry, so the My Hives verdict and the switch completion both compare
//     a canonical digest and a mangled value reads as unreported;
//   - a release-channel switch is settled by a digest MATCH even while the
//     beat still reports the old tag (the old pod answers mid-rollout with a
//     cached ImageRef), and — the control — a digest that does NOT match
//     keeps the switch armed exactly as the tag check alone would;
//   - the sent record a digest-only settle retains (to throttle re-delivery
//     while the reported tag lags) is dropped once that tag converges, so it
//     cannot vouch for a later switch through switchInstructionSent.

import (
	"net/http"
	"strings"
	"testing"
)

func registryImageDigest(s *HubServer, id string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.registry.Hives {
		if s.registry.Hives[i].ID == id {
			return s.registry.Hives[i].ImageDigest, true
		}
	}
	return "", false
}

func TestHeartbeatStoresNormalizedImageDigest(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()

	good := digestFor("a1b2c3d")
	rec := postHeartbeat(t, s, `{
		"hive_id":"dhive","primary_repo":"r",
		"image_digest":"ghcr.io/hivecommons/hive@`+good+`",
		"git_hash":"abc1234"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got, ok := registryImageDigest(s, "dhive"); !ok || got != good {
		t.Fatalf("registry ImageDigest = (%q, %v), want the normalized %q", got, ok, good)
	}

	// A mangled digest must be dropped to empty, not stored as truth.
	rec = postHeartbeat(t, s, `{
		"hive_id":"dhive","primary_repo":"r",
		"image_digest":"sha256:truncated",
		"git_hash":"abc1234"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got, ok := registryImageDigest(s, "dhive"); !ok || got != "" {
		t.Fatalf("a mangled digest must read as unreported, got (%q, %v)", got, ok)
	}
}

// A switch to a release channel is complete when the spoke reports RUNNING
// the channel's current digest, even though its ImageRef still names the old
// tag — the beat that carries the match comes from the pod that already runs
// the channel image while its Deployment ref (or the beat's cached copy)
// lags. The latch must clear and no switch_to_tag may be re-sent.
func TestHeartbeatSwitchSettledByDigestMatch(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()
	seedTrackedChannelHive(t, "chanhive")
	stableDigest := digestFor("feedbee")
	stubChannelTargets(t, []ChannelTarget{{Channel: ReleaseChannelStable, Digest: stableDigest}})

	// First beat: old tag, no digest — the switch arms (positive control for
	// the mechanism the digest check settles).
	rec := postHeartbeat(t, s, `{
		"hive_id":"chanhive","primary_repo":"r",
		"image_ref":"ghcr.io/hivecommons/hive:v4-latest",
		"git_branch":"v4","git_hash":"abc1234","upgrading":false
	}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"switch_to_tag":"stable"`) {
		t.Fatalf("expected the switch to arm, status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Second beat: still the old tag, but the pod runs the channel digest.
	rec = postHeartbeat(t, s, `{
		"hive_id":"chanhive","primary_repo":"r",
		"image_ref":"ghcr.io/hivecommons/hive:v4-latest",
		"image_digest":"`+stableDigest+`",
		"git_branch":"v4","git_hash":"abc1234","upgrading":false
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "switch_to_tag") {
		t.Errorf("a digest match must settle the switch, got %s", rec.Body.String())
	}
	if got := armedSwitchTag(s, "chanhive"); got != "" {
		t.Errorf("heartbeatSwitchTag = %q, want cleared by the digest match", got)
	}
}

// The control for the test above: a reported digest that does NOT match the
// channel keeps the switch armed — a stale pod running an older build is the
// exact drift this feature exists to notice, not to paper over.
func TestHeartbeatSwitchNotSettledByDigestMismatch(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()
	seedTrackedChannelHive(t, "chanhive")
	stubChannelTargets(t, []ChannelTarget{{Channel: ReleaseChannelStable, Digest: digestFor("feedbee")}})

	rec := postHeartbeat(t, s, `{
		"hive_id":"chanhive","primary_repo":"r",
		"image_ref":"ghcr.io/hivecommons/hive:v4-latest",
		"image_digest":"`+digestFor("a1b2c3d")+`",
		"git_branch":"v4","git_hash":"abc1234","upgrading":false
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := armedSwitchTag(s, "chanhive"); got != ReleaseChannelStable {
		t.Fatalf("heartbeatSwitchTag = %q, want the switch to stay armed on a digest mismatch", got)
	}
}

// A digest match is completion evidence only for a switch the spoke has
// been told to make. A pod that already runs the channel's digest under
// another tag must still be handed switch_to_tag, or its Deployment stays
// on the old tag while the hub records it as following the channel (#26127).
func TestHeartbeatSwitchNotSettledByDigestBeforeInstructionSent(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()
	seedTrackedChannelHive(t, "chanhive")
	stableDigest := digestFor("feedbee")
	stubChannelTargets(t, []ChannelTarget{{Channel: ReleaseChannelStable, Digest: stableDigest}})

	rec := postHeartbeat(t, s, `{
		"hive_id":"chanhive","primary_repo":"r",
		"image_ref":"ghcr.io/hivecommons/hive:v4-latest",
		"image_digest":"`+stableDigest+`",
		"git_branch":"v4","git_hash":"abc1234","upgrading":false
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"switch_to_tag":"stable"`) {
		t.Fatalf("the first beat must deliver switch_to_tag even when the digest already matches, got %s", rec.Body.String())
	}
	if got := armedSwitchTag(s, "chanhive"); got != ReleaseChannelStable {
		t.Fatalf("heartbeatSwitchTag = %q, want the switch to stay armed until it has been sent", got)
	}
}

// A digest-only settle retains the sent record (so switchRecentlySent
// throttles re-delivery while the reported tag lags the settled digest), but
// that retention is bounded: once the spoke's reported tag has CONVERGED onto
// the sent tag, the record must be dropped — a retained record could
// otherwise vouch for a later switch to the same channel through
// switchInstructionSent (#26127).
func TestHeartbeatDropsRetainedSwitchSentOnTagConvergence(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()
	seedTrackedChannelHive(t, "chanhive")
	stableDigest := digestFor("feedbee")
	stubChannelTargets(t, []ChannelTarget{{Channel: ReleaseChannelStable, Digest: stableDigest}})

	// First beat: old tag, no digest — arms the switch and puts "stable" on
	// the wire, recording the delivery in heartbeatSwitchSent.
	rec := postHeartbeat(t, s, `{
		"hive_id":"chanhive","primary_repo":"r",
		"image_ref":"ghcr.io/hivecommons/hive:v4-latest",
		"git_branch":"v4","git_hash":"abc1234","upgrading":false
	}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"switch_to_tag":"stable"`) {
		t.Fatalf("expected the switch to arm and be sent, status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !s.switchInstructionSent("chanhive", ReleaseChannelStable) {
		t.Fatalf("the sent record must exist once the instruction is on the wire")
	}

	// Second beat: still the old tag, but the pod runs the channel digest —
	// a digest-only settle clears the latch and RETAINS the sent record.
	rec = postHeartbeat(t, s, `{
		"hive_id":"chanhive","primary_repo":"r",
		"image_ref":"ghcr.io/hivecommons/hive:v4-latest",
		"image_digest":"`+stableDigest+`",
		"git_branch":"v4","git_hash":"abc1234","upgrading":false
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := armedSwitchTag(s, "chanhive"); got != "" {
		t.Fatalf("heartbeatSwitchTag = %q, want cleared by the digest match", got)
	}
	if !s.switchInstructionSent("chanhive", ReleaseChannelStable) {
		t.Fatalf("a digest-only settle must retain the sent record while the reported tag lags")
	}

	// Third beat: the reported tag has converged onto "stable" — the retained
	// record must be dropped, and a converged hive must not be re-instructed.
	rec = postHeartbeat(t, s, `{
		"hive_id":"chanhive","primary_repo":"r",
		"image_ref":"ghcr.io/hivecommons/hive:stable",
		"image_digest":"`+stableDigest+`",
		"git_branch":"v4","git_hash":"abc1234","upgrading":false
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if s.switchInstructionSent("chanhive", ReleaseChannelStable) {
		t.Fatalf("the sent record must be dropped once the reported tag converged onto it")
	}
	if strings.Contains(rec.Body.String(), "switch_to_tag") {
		t.Errorf("a converged hive must not be re-instructed, got %s", rec.Body.String())
	}
}

// An unresolved channel (cold cache) must leave the tag check fully in
// charge: the digest path yields, it never blocks a switch on a registry it
// cannot reach.
func TestHeartbeatSwitchDigestCheckYieldsOnUnresolvedChannel(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()
	seedTrackedChannelHive(t, "chanhive")
	stubChannelTargets(t, nil)

	rec := postHeartbeat(t, s, `{
		"hive_id":"chanhive","primary_repo":"r",
		"image_ref":"ghcr.io/hivecommons/hive:v4-latest",
		"image_digest":"`+digestFor("a1b2c3d")+`",
		"git_branch":"v4","git_hash":"abc1234","upgrading":false
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := armedSwitchTag(s, "chanhive"); got != ReleaseChannelStable {
		t.Fatalf("heartbeatSwitchTag = %q, want the switch to stay armed when the channel is unresolved", got)
	}
}
