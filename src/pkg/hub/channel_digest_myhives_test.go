package hub

// saas_hives_api.go — the verdict must reach the My Hives payload computed
// from the SAME channel targets the pill renders (#26127): a verified
// channel follower answers channelDigestVerdict "verified", a drifted one
// "drifted" with its reason, and an old spoke (no imageDigest reported)
// answers nothing at all.

import (
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"testing"
)

func TestMyHivesCarriesChannelDigestVerdict(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	waitChannelTargetRefreshes(t)

	// Hermetic surroundings for the read loop: the row enrichment resolves
	// reachable targets and commit distances, which must stay off the network.
	stubBranchHead(t, "v5", "5193426")
	stubChannelRevisions(t, map[string]string{ReleaseChannelStable: "5193426"})
	commitBehindMu.Lock()
	origFetch := fetchCommitBehindCount
	fetchCommitBehindCount = func(base, head string, _ *slog.Logger) (int, bool, error) {
		return 0, false, nil
	}
	commitBehindMu.Unlock()
	t.Cleanup(func() {
		commitBehindMu.Lock()
		fetchCommitBehindCount = origFetch
		commitBehindMu.Unlock()
	})

	stableDigest := digestFor("feedbee")
	stubChannelTargets(t, []ChannelTarget{{Channel: ReleaseChannelStable, Digest: stableDigest}})

	saveSaaSUser(&SaaSUser{GitHubUsername: "alice", Hives: map[string]string{"good": "owner", "bad": "owner", "old": "owner"}})
	for _, id := range []string{"good", "bad", "old"} {
		if err := saveSaaSHive(&SaaSHive{ID: id, Owner: "alice", Org: "acme", Status: "running", TrackedChannel: ReleaseChannelStable}); err != nil {
			t.Fatalf("saveSaaSHive(%s): %v", id, err)
		}
	}

	s := &HubServer{logger: testChannelLogger(), hubSecret: testHubSecret}
	s.registry.Hives = []RegistryEntry{
		{ID: "good", Owner: "alice", Org: "acme", Online: true, ImageDigest: stableDigest},
		{ID: "bad", Owner: "alice", Org: "acme", Online: true, ImageDigest: digestFor("a1b2c3d")},
		// An old spoke reports no running digest: no verdict, never drift.
		{ID: "old", Owner: "alice", Org: "acme", Online: true},
	}

	rec := httptest.NewRecorder()
	s.handleMyHives(rec, reqWithUser("GET", "/api/saas/my-hives", "", "alice"))
	if rec.Code != 200 {
		t.Fatalf("my-hives status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Hives []struct {
			ID                   string `json:"id"`
			ImageDigest          string `json:"imageDigest"`
			ChannelDigestVerdict string `json:"channelDigestVerdict"`
			ChannelDigestReason  string `json:"channelDigestReason"`
		} `json:"hives"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal my-hives: %v", err)
	}
	got := map[string]struct{ verdict, reason string }{}
	for _, h := range resp.Hives {
		got[h.ID] = struct{ verdict, reason string }{h.ChannelDigestVerdict, h.ChannelDigestReason}
	}
	if v := got["good"]; v.verdict != ChannelDigestVerified {
		t.Errorf("good hive verdict = %q, want %q", v.verdict, ChannelDigestVerified)
	}
	if v := got["bad"]; v.verdict != ChannelDigestDrifted || v.reason == "" {
		t.Errorf("bad hive verdict = (%q, %q), want drifted with a reason", v.verdict, v.reason)
	}
	if v := got["old"]; v.verdict != "" {
		t.Errorf("old-spoke hive verdict = %q, want none (unknown must render as nothing)", v.verdict)
	}
}
