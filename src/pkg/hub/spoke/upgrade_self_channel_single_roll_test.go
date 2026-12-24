package spoke

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// ============================================================
// UpgradeSelfToSHA on a release-channel follower pins the roll (#26212)
//
// The hub says, via UpgradeChannelTag, when the spoke's channel tag already
// carries the upgrade target. The spoke still lands the upgrade on the
// target's immutable per-SHA image, never on the moving channel tag: a roll
// on the tag re-resolves it on every kubelet retry, so tag churn faster than
// a pull cycle livelocked rollouts (#26212). The hub leaves a pin matching
// the target it sent alone (#17978), so the pin stays until the next upgrade
// patches SHA → SHA in the same single roll.
// ============================================================

// fakeSelfDeployment serves GETs of a Deployment running image and records
// every PATCH body.
func fakeSelfDeployment(t *testing.T, image string) *[]string {
	t.Helper()
	var mu sync.Mutex
	var patches []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"spec":{"template":{"spec":{"containers":[{"name":"hive","image":"` + image + `"}]}}}}`))
		case http.MethodPatch:
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			patches = append(patches, string(body))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
	t.Cleanup(srv.Close)
	withFakeK8sAPI(t, srv)
	return &patches
}

func withUpgradeChannelHint(t *testing.T, target, channel string) {
	t.Helper()
	setUpgradeChannelTag(target, channel)
	t.Cleanup(func() { upgradeChannel.Store(nil) })
}

// #26212: even when the hub vouches that the channel tag already carries the
// target, the roll must not reference the moving tag — every kubelet retry
// would re-resolve it, and churn faster than a pull cycle livelocks the
// rollout. The image is pinned to the target's per-SHA tag instead.
func TestUpgradeSelfToSHA_ChannelCarriesTarget_PinsToImmutableSHA(t *testing.T) {
	patches := fakeSelfDeployment(t, "ghcr.io/hivecommons/hive:candidate")
	withUpgradeChannelHint(t, "bf3c61a", "candidate")

	needsRestart, err := UpgradeSelfToSHA(slog.Default(), "bf3c61a")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if needsRestart {
		t.Fatal("the image patch rolls the deployment itself; needsRestart = true")
	}
	if len(*patches) != 1 {
		t.Fatalf("got %d patches, want exactly one (one roll): %v", len(*patches), *patches)
	}
	p := (*patches)[0]
	if !strings.Contains(p, "ghcr.io/hivecommons/hive:bf3c61a") {
		t.Errorf("patch = %s, want the image pinned to the target's immutable SHA tag", p)
	}
	if strings.Contains(p, `"image":"ghcr.io/hivecommons/hive:candidate"`) {
		t.Errorf("patch = %s, must not leave the deployment referencing the moving channel tag", p)
	}
}

func TestUpgradeSelfToSHA_ChannelLags_PinsToSHATag(t *testing.T) {
	patches := fakeSelfDeployment(t, "ghcr.io/hivecommons/hive:edge")
	// The hub said nothing about the channel carrying this target.
	withUpgradeChannelHint(t, "bf3c61a", "")

	if _, err := UpgradeSelfToSHA(slog.Default(), "bf3c61a"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(*patches, "\n")
	if !strings.Contains(joined, "ghcr.io/hivecommons/hive:bf3c61a") {
		t.Errorf("patches = %s, want the #10719 pin to the immutable SHA image", joined)
	}
	if strings.Contains(joined, selfUpgradeTargetAnnotation) {
		t.Errorf("patches = %s, a lagging channel must pin, not annotate the channel tag", joined)
	}
}

// A hint sent with a different UpgradeTo must not steer this upgrade.
func TestUpgradeSelfToSHA_ChannelHintForOtherTarget_Ignored(t *testing.T) {
	patches := fakeSelfDeployment(t, "ghcr.io/hivecommons/hive:edge")
	withUpgradeChannelHint(t, "0000000", "edge")

	if _, err := UpgradeSelfToSHA(slog.Default(), "bf3c61a"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if joined := strings.Join(*patches, "\n"); !strings.Contains(joined, "ghcr.io/hivecommons/hive:bf3c61a") {
		t.Errorf("patches = %s, want the SHA pin when the hint names another target", joined)
	}
}

// A follower left on a SHA tag by an earlier upgrade patches SHA → SHA to the
// next target: returning to the channel tag would roll the pod onto a moving
// tag again (#26212). Still one roll per upgrade.
func TestUpgradeSelfToSHA_PinnedFollower_PinsToNextSHA(t *testing.T) {
	patches := fakeSelfDeployment(t, "ghcr.io/hivecommons/hive:bf3c61a")
	withUpgradeChannelHint(t, "e242050", "edge")

	needsRestart, err := UpgradeSelfToSHA(slog.Default(), "e242050")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if needsRestart {
		t.Fatal("the image patch rolls the deployment itself; needsRestart = true")
	}
	joined := strings.Join(*patches, "\n")
	if !strings.Contains(joined, "ghcr.io/hivecommons/hive:e242050") {
		t.Errorf("patches = %s, want the SHA-to-SHA pin to the new target", joined)
	}
	if strings.Contains(joined, "ghcr.io/hivecommons/hive:edge") {
		t.Errorf("patches = %s, must not roll onto the moving channel tag", joined)
	}
}

// Without a hint a pinned follower keeps today's SHA-to-SHA patch.
func TestUpgradeSelfToSHA_PinnedFollowerChannelLags_StaysPinned(t *testing.T) {
	patches := fakeSelfDeployment(t, "ghcr.io/hivecommons/hive:bf3c61a")
	withUpgradeChannelHint(t, "e242050", "")

	if _, err := UpgradeSelfToSHA(slog.Default(), "e242050"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if joined := strings.Join(*patches, "\n"); !strings.Contains(joined, "ghcr.io/hivecommons/hive:e242050") {
		t.Errorf("patches = %s, want the SHA-to-SHA pin while the channel lags", joined)
	}
}

// The hub re-sends the same UpgradeTo on every heartbeat while the old pod is
// still reporting through an in-flight rollout. A follower already on the
// target's SHA tag must not be re-stamped with a fresh restart-at (a new pod
// template each time is the 18-ReplicaSet livelock) nor moved back to the
// channel tag.
func TestUpgradeSelfToSHA_AlreadyPinnedToTarget_ResendIsNoop(t *testing.T) {
	patches := fakeSelfDeployment(t, "ghcr.io/hivecommons/hive:e242050")
	withUpgradeChannelHint(t, "e242050", "edge")

	for i := 0; i < 2; i++ {
		if _, err := UpgradeSelfToSHA(slog.Default(), "e242050"); err != nil {
			t.Fatalf("send %d: unexpected error: %v", i, err)
		}
	}
	joined := strings.Join(*patches, "\n")
	if strings.Contains(joined, "restart-at") {
		t.Errorf("patches = %s, a re-send must not re-stamp restart-at", joined)
	}
	if strings.Contains(joined, "hive:edge") {
		t.Errorf("patches = %s, a re-send must not return to the channel tag", joined)
	}
}

// A hint naming something that is not a release channel is ignored.
func TestUpgradeChannelTagFor_RejectsNonChannel(t *testing.T) {
	withUpgradeChannelHint(t, "bf3c61a", "v4-latest")
	if got := upgradeChannelTagFor("bf3c61a"); got != "" {
		t.Errorf("upgradeChannelTagFor = %q, want empty for a non-channel tag", got)
	}
	setUpgradeChannelTag("bf3c61a", "edge")
	if got := upgradeChannelTagFor("bf3c61a"); got != "edge" {
		t.Errorf("upgradeChannelTagFor = %q, want edge", got)
	}
}

// A target that is not a per-SHA tag cannot be pinned. A follower on the
// channel tag keeps the historical annotate-on-channel-tag roll; a follower
// on a SHA tag is left to the caller (handled=false).
func TestUpgradeSelfOnChannelTag_NonSHATarget(t *testing.T) {
	t.Run("channel tag annotates", func(t *testing.T) {
		patches := fakeSelfDeployment(t, "ghcr.io/hivecommons/hive:stable")
		handled, _, err := upgradeSelfChannelFollower(slog.Default(), "ghcr.io/hivecommons/hive:stable", "stable", "not-a-sha")
		if err != nil || !handled {
			t.Fatalf("handled=%v err=%v, want handled with no error", handled, err)
		}
		if joined := strings.Join(*patches, "\n"); !strings.Contains(joined, selfUpgradeTargetAnnotation) {
			t.Errorf("patches = %s, want the target annotation on the channel-tag roll", joined)
		}
	})
	t.Run("sha tag falls through", func(t *testing.T) {
		patches := fakeSelfDeployment(t, "ghcr.io/hivecommons/hive:bf3c61a")
		handled, needsRestart, err := upgradeSelfChannelFollower(slog.Default(), "ghcr.io/hivecommons/hive:bf3c61a", "stable", "not-a-sha")
		if err != nil || handled || needsRestart {
			t.Fatalf("handled=%v needsRestart=%v err=%v, want unhandled", handled, needsRestart, err)
		}
		if len(*patches) != 0 {
			t.Errorf("patches = %v, want none", *patches)
		}
	})
}
