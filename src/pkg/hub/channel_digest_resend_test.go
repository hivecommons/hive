package hub

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// A switch the spoke was told to make but failed to apply must be sent again
// after switchResendInterval, even while the pod happens to run the channel's
// digest under its old tag. Inside the interval the hub stays quiet: the
// digest match settles the switch and nothing re-arms it (#26127).
func TestHeartbeatFailedSwitchIsResentWhileDigestMatches(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()
	seedTrackedChannelHive(t, "chanhive")
	stableDigest := digestFor("feedbee")
	stubChannelTargets(t, []ChannelTarget{{Channel: ReleaseChannelStable, Digest: stableDigest}})

	beat := func() string {
		t.Helper()
		rec := postHeartbeat(t, s, `{
			"hive_id":"chanhive","primary_repo":"r",
			"image_ref":"ghcr.io/hivecommons/hive:v4-latest",
			"image_digest":"`+stableDigest+`",
			"git_branch":"v4","git_hash":"abc1234","upgrading":false
		}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	if body := beat(); !strings.Contains(body, `"switch_to_tag":"stable"`) {
		t.Fatalf("the first beat must deliver switch_to_tag, got %s", body)
	}
	for i := 2; i <= 3; i++ {
		if body := beat(); strings.Contains(body, "switch_to_tag") {
			t.Fatalf("beat %d is inside the resend interval and must not re-send, got %s", i, body)
		}
		if got := armedSwitchTag(s, "chanhive"); got != "" {
			t.Fatalf("beat %d: heartbeatSwitchTag = %q, want settled by the digest match", i, got)
		}
	}

	s.mu.Lock()
	s.heartbeatSwitchSent["chanhive"] = switchSend{Tag: ReleaseChannelStable, At: time.Now().Add(-switchResendInterval - time.Second)}
	s.mu.Unlock()
	if body := beat(); !strings.Contains(body, `"switch_to_tag":"stable"`) {
		t.Fatalf("the Deployment still follows the old tag after the resend interval: switch_to_tag must be sent again, got %s", body)
	}
}
