package hub

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func targetingLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func resetChannelRevisionCache(t *testing.T) {
	t.Helper()
	channelRevisionMu.Lock()
	channelRevisionCache = map[string]channelRevisionEntry{}
	channelRevisionMu.Unlock()
}

// stubChannelRevisions points ghcrTagRevision at a fixed channel→SHA table and
// clears the cache on both sides, so a resolved answer cannot leak between
// tests. Returns a counter of how many times the (uncached) resolver ran.
func stubChannelRevisions(t *testing.T, byTag map[string]string) *int32 {
	t.Helper()
	resetChannelRevisionCache(t)
	// Any floor remembered from a previous test's channel→SHA table is stale by
	// construction; drop it with the table it was derived from.
	resetChannelTargetFloorsForTest()
	var calls int32
	orig := ghcrTagRevision
	ghcrTagRevision = func(repo, tag string, _ *slog.Logger) string {
		atomic.AddInt32(&calls, 1)
		if repo != ghcrRepoSpoke {
			t.Errorf("channel revision must read the SPOKE repo, got %q", repo)
		}
		return byTag[tag]
	}
	t.Cleanup(func() {
		waitChannelTargetRefreshes(t)
		ghcrTagRevision = orig
		resetChannelRevisionCache(t)
	})
	return &calls
}

// stubBranchHead seeds the image-verified latest-SHA cache for one branch.
func stubBranchHead(t *testing.T, branch, sha string) {
	t.Helper()
	latestSHAMu.Lock()
	saved := latestSHAByBranch
	latestSHAByBranch = map[string]branchSHAInfo{branch: {SHA: sha}}
	latestSHAMu.Unlock()
	t.Cleanup(func() {
		latestSHAMu.Lock()
		latestSHAByBranch = saved
		latestSHAMu.Unlock()
	})
}

func stubChannelImageSelection(t *testing.T, commits []branchSHAInfo, exists map[string]bool, verified bool) {
	t.Helper()
	// The monotonic target floor is package state keyed by branch|channel, so a
	// target remembered under one test's stubbed commit list would otherwise
	// constrain the next test's.
	resetChannelTargetFloorsForTest()
	origList := listChannelBranchCommits
	origExists := channelSpokeImageTagExists
	listChannelBranchCommits = func(string, *slog.Logger) []branchSHAInfo {
		return commits
	}
	channelSpokeImageTagExists = func(tag string, _ *slog.Logger) (bool, bool) {
		if !verified {
			return false, false
		}
		return exists[shortSHA(tag)], true
	}
	t.Cleanup(func() {
		listChannelBranchCommits = origList
		channelSpokeImageTagExists = origExists
	})
}

func stubChannelImageVerificationUnavailable(t *testing.T) {
	t.Helper()
	resetChannelTargetFloorsForTest()
	origList := listChannelBranchCommits
	listChannelBranchCommits = func(string, *slog.Logger) []branchSHAInfo { return nil }
	t.Cleanup(func() { listChannelBranchCommits = origList })
}

func TestSpokeReleaseChannel(t *testing.T) {
	cases := []struct {
		name     string
		imageRef string
		tracked  string
		want     string
	}{
		{"channel tag", "ghcr.io/hivecommons/hive:stable", "", "stable"},
		{"candidate tag", "ghcr.io/hivecommons/hive:candidate", "", "candidate"},
		{"branch moving tag is not a channel", "ghcr.io/hivecommons/hive:v4-latest", "", ""},
		{"sha pin is not a channel", "ghcr.io/hivecommons/hive:526ef71", "", ""},
		{"digest pin is not a channel", "ghcr.io/hivecommons/hive@sha256:abc", "", ""},
		// The REPORTED tag leads. A hive whose tracked_channel says "stable"
		// while its Deployment is still on v4-latest has a switch in flight;
		// targeting stable there aims at a channel it is not on yet.
		{"reported tag wins over intent", "ghcr.io/hivecommons/hive:v4-latest", "stable", ""},
		{"reported channel wins over a different intent", "ghcr.io/hivecommons/hive:candidate", "stable", "candidate"},
		{"immutable sha tag keeps tracked channel", "ghcr.io/hivecommons/hive:526ef71", "stable", "stable"},
		// Spokes too old to report an image ref fall back to intent.
		{"no image ref falls back to tracked channel", "", "stable", "stable"},
		{"no image ref, no channel", "", "", ""},
		{"no image ref, tracked branch is not a channel", "", "v4", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := spokeReleaseChannel(tc.imageRef, tc.tracked); got != tc.want {
				t.Errorf("spokeReleaseChannel(%q, %q) = %q, want %q",
					tc.imageRef, tc.tracked, got, tc.want)
			}
		})
	}
}

// TestResolveSpokeReleaseChannel pins the exported, read-only companion the
// spoke dashboard uses (#7092): it must agree with spokeReleaseChannel on the
// resolved name, AND additionally report the resolved flag and the observed
// image tag so the dashboard can render an honest "unknown (tag: …)" instead of
// a fabricated default.
func TestResolveSpokeReleaseChannel(t *testing.T) {
	cases := []struct {
		name         string
		imageRef     string
		tracked      string
		wantChannel  string
		wantResolved bool
		wantTag      string
	}{
		{"channel tag", "ghcr.io/hivecommons/hive:stable", "", "stable", true, "stable"},
		{"branch tag resolves unknown, tag preserved", "ghcr.io/hivecommons/hive:v4-latest", "", "", false, "v4-latest"},
		{"sha pin resolves unknown, tag preserved", "ghcr.io/hivecommons/hive:526ef71", "", "", false, "526ef71"},
		{"no image ref falls back to tracked channel", "", "candidate", "candidate", true, ""},
		{"no image ref, no channel resolves unknown", "", "", "", false, ""},
		{"reported tag wins over intent, unknown with tag", "ghcr.io/hivecommons/hive:v4-latest", "stable", "", false, "v4-latest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch, resolved, tag := ResolveSpokeReleaseChannel(tc.imageRef, tc.tracked)
			if ch != tc.wantChannel || resolved != tc.wantResolved || tag != tc.wantTag {
				t.Errorf("ResolveSpokeReleaseChannel(%q, %q) = (%q, %v, %q), want (%q, %v, %q)",
					tc.imageRef, tc.tracked, ch, resolved, tag, tc.wantChannel, tc.wantResolved, tc.wantTag)
			}
			// The exported wrapper and the internal helper must never disagree
			// on the resolved name.
			if got := spokeReleaseChannel(tc.imageRef, tc.tracked); got != ch {
				t.Errorf("ResolveSpokeReleaseChannel channel %q disagrees with spokeReleaseChannel %q", ch, got)
			}
		})
	}
}

// TestReachableUpgradeTargetPrefersChannelOverBranchHead is the regression test
// for #5994: a spoke tracking :stable must be targeted at the commit :stable
// carries, never at the newer branch head the soak policy is withholding.
func TestReachableUpgradeTargetPrefersChannelOverBranchHead(t *testing.T) {
	stubBranchHead(t, "v4", "526ef71")
	stubChannelRevisions(t, map[string]string{"stable": "77ba848"})
	stubChannelImageVerificationUnavailable(t)
	s := &HubServer{logger: targetingLogger()}

	got := s.reachableUpgradeTarget("v4", "ghcr.io/hivecommons/hive:stable", "stable")
	if !got.Resolved {
		t.Fatalf("channel resolved to a commit but Resolved is false: %+v", got)
	}
	if got.SHA != "77ba848" {
		t.Errorf("target = %q, want the stable channel's commit 77ba848 (branch head is 526ef71)", got.SHA)
	}
	if got.Channel != ReleaseChannelStable {
		t.Errorf("Channel = %q, want %q", got.Channel, ReleaseChannelStable)
	}
}

// A branch-tracking spoke must be unaffected: branch head is exactly what its
// moving tag delivers.
func TestReachableUpgradeTargetBranchSpokeUsesBranchHead(t *testing.T) {
	stubBranchHead(t, "v4", "526ef71")
	calls := stubChannelRevisions(t, map[string]string{"stable": "77ba848"})
	s := &HubServer{logger: targetingLogger()}

	got := s.reachableUpgradeTarget("v4", "ghcr.io/hivecommons/hive:v4-latest", "")
	if !got.Resolved || got.SHA != "526ef71" || got.Channel != "" {
		t.Errorf("reachableUpgradeTarget = %+v, want {SHA:526ef71 Channel: Resolved:true}", got)
	}
	if n := atomic.LoadInt32(calls); n != 0 {
		t.Errorf("a branch-tracking spoke must not cost a registry round-trip, got %d", n)
	}
}

// An unresolvable channel must SUPPRESS the instruction, not fall back to
// branch head — the fallback is the bug.
func TestReachableUpgradeTargetUnresolvedChannelSuppresses(t *testing.T) {
	stubBranchHead(t, "v4", "526ef71")
	stubChannelRevisions(t, map[string]string{}) // nothing resolves
	stubChannelImageVerificationUnavailable(t)
	s := &HubServer{logger: targetingLogger()}

	got := s.reachableUpgradeTarget("v4", "ghcr.io/hivecommons/hive:stable", "stable")
	if got.Resolved {
		t.Errorf("unresolvable channel reported Resolved: %+v", got)
	}
	if got.SHA != "" {
		t.Errorf("SHA = %q, want empty — branch head must never stand in for a channel", got.SHA)
	}
	if got.Channel != ReleaseChannelStable {
		t.Errorf("Channel = %q, want %q so the refusal can name the channel", got.Channel, ReleaseChannelStable)
	}
}

func TestReachableUpgradeTargetWalksChannelBranchForNewestPublishedImage(t *testing.T) {
	stubBranchHead(t, "v5", "head999")
	stubChannelRevisions(t, map[string]string{ReleaseChannelCandidate: "old1111"})
	stubChannelImageSelection(t, []branchSHAInfo{
		{SHA: "head999"},
		{SHA: "gap8888"},
		{SHA: "new7777"},
		{SHA: "old1111"},
	}, map[string]bool{"new7777": true, "old1111": true}, true)
	s := &HubServer{logger: targetingLogger()}

	got := s.reachableUpgradeTarget("v5", "ghcr.io/hivecommons/hive:candidate", ReleaseChannelCandidate)
	if !got.Resolved || got.SHA != "new7777" || got.Channel != ReleaseChannelCandidate {
		t.Fatalf("reachable target = %+v, want newest published per-SHA image new7777 on candidate", got)
	}
}

func TestChannelPublishedImageTargetReportsFloatingLagAndPendingImages(t *testing.T) {
	stubChannelImageSelection(t, []branchSHAInfo{
		{SHA: "head999"},
		{SHA: "new7777"},
		{SHA: "old1111"},
	}, map[string]bool{"new7777": true, "old1111": true}, true)

	got := channelPublishedImageTarget("v5", ReleaseChannelCandidate, "old1111", targetingLogger())
	if got.SHA != "new7777" || got.FloatingSHA != "old1111" || got.PendingImageCommits != 1 || got.VerificationUnavailable {
		t.Fatalf("channel target = %+v, want SHA new7777, floating old1111, one pending image commit", got)
	}
}

func TestChannelPublishedImageTargetFallsBackWhenNoNewerImageExists(t *testing.T) {
	stubChannelImageSelection(t, []branchSHAInfo{
		{SHA: "head999"},
		{SHA: "old1111"},
	}, map[string]bool{"old1111": true}, true)

	got := channelPublishedImageTarget("v5", ReleaseChannelCandidate, "old1111", targetingLogger())
	if got.SHA != "old1111" || got.PendingImageCommits != 1 || got.VerificationUnavailable {
		t.Fatalf("channel target = %+v, want floating SHA old1111 with one newer commit awaiting image", got)
	}
}

func TestChannelPublishedImageTargetSkipsUnpublishedFloatingSHA(t *testing.T) {
	stubChannelImageSelection(t, []branchSHAInfo{
		{SHA: "head999"},
		{SHA: "tip2222"},
		{SHA: "old1111"},
	}, map[string]bool{"old1111": true}, true)

	got := channelPublishedImageTarget("v5", ReleaseChannelCandidate, "tip2222", targetingLogger())
	if got.SHA != "old1111" || got.PendingImageCommits != 2 || got.VerificationUnavailable {
		t.Fatalf("channel target = %+v, want newest published ancestor old1111 when floating tip image is unpublished", got)
	}
}

func TestChannelPublishedImageTargetSuppressesWhenNoPublishedImageExists(t *testing.T) {
	stubChannelImageSelection(t, []branchSHAInfo{
		{SHA: "head999"},
		{SHA: "tip2222"},
	}, map[string]bool{}, true)

	got := channelPublishedImageTarget("v5", ReleaseChannelCandidate, "tip2222", targetingLogger())
	if got.SHA != "" || got.FloatingSHA != "tip2222" || got.VerificationUnavailable {
		t.Fatalf("channel target = %+v, want no reachable SHA while tip image is unpublished", got)
	}
}

func TestChannelPublishedImageTargetFallsBackWhenVerificationUnavailable(t *testing.T) {
	stubChannelImageSelection(t, []branchSHAInfo{
		{SHA: "head999"},
		{SHA: "old1111"},
	}, nil, false)

	got := channelPublishedImageTarget("v5", ReleaseChannelCandidate, "old1111", targetingLogger())
	if got.SHA != "old1111" || !got.VerificationUnavailable {
		t.Fatalf("channel target = %+v, want floating SHA with verification-unavailable hint", got)
	}
}

func TestChannelPublishedImageTargetDoesNotUseBranchUnlessFloatingSHAIsInHistory(t *testing.T) {
	stubChannelImageSelection(t, []branchSHAInfo{
		{SHA: "new7777"},
		{SHA: "head999"},
	}, map[string]bool{"new7777": true}, true)

	got := channelPublishedImageTarget("old-line", ReleaseChannelCandidate, "old1111", targetingLogger())
	if got.SHA != "old1111" || !got.VerificationUnavailable {
		t.Fatalf("channel target = %+v, want floating SHA and unavailable hint when branch history does not contain it", got)
	}
}

func TestChannelRevisionSHACaches(t *testing.T) {
	calls := stubChannelRevisions(t, map[string]string{"stable": "77ba848"})
	log := targetingLogger()

	for i := 0; i < 3; i++ {
		if got := channelRevisionSHA(ReleaseChannelStable, log); got != "77ba848" {
			t.Fatalf("call %d = %q, want 77ba848", i, got)
		}
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Errorf("resolver ran %d times, want 1 — the answer must be cached for channelDigestTTL", n)
	}
}

// A failed refresh serves the last good answer while it is young, and stops
// serving it once it is older than the grace.
func TestChannelRevisionSHAServesStaleWithinGrace(t *testing.T) {
	stubChannelRevisions(t, map[string]string{}) // every refresh fails
	log := targetingLogger()

	channelRevisionMu.Lock()
	channelRevisionCache[ReleaseChannelStable] = channelRevisionEntry{
		sha: "77ba848",
		at:  time.Now().Add(-(channelDigestTTL + time.Minute)),
	}
	channelRevisionMu.Unlock()
	if got := channelRevisionSHA(ReleaseChannelStable, log); got != "77ba848" {
		t.Errorf("within grace: got %q, want the previous answer 77ba848", got)
	}

	channelRevisionMu.Lock()
	channelRevisionCache[ReleaseChannelStable] = channelRevisionEntry{
		sha: "77ba848",
		at:  time.Now().Add(-(channelRevisionStaleGrace + time.Minute)),
	}
	channelRevisionMu.Unlock()
	if got := channelRevisionSHA(ReleaseChannelStable, log); got != "" {
		t.Errorf("past grace: got %q, want \"\" so the caller suppresses instead of guessing", got)
	}
}

// A failed refresh must not overwrite the cache with the failure: the next call
// has to retry rather than latch "unknown" for a whole TTL.
func TestChannelRevisionSHARetriesAfterFailure(t *testing.T) {
	resetChannelRevisionCache(t)
	var calls int32
	answer := ""
	orig := ghcrTagRevision
	ghcrTagRevision = func(_, _ string, _ *slog.Logger) string {
		atomic.AddInt32(&calls, 1)
		return answer
	}
	t.Cleanup(func() {
		waitChannelTargetRefreshes(t)
		ghcrTagRevision = orig
		resetChannelRevisionCache(t)
	})
	log := targetingLogger()

	if got := channelRevisionSHA(ReleaseChannelStable, log); got != "" {
		t.Fatalf("cold failure = %q, want empty", got)
	}
	answer = "77ba848"
	if got := channelRevisionSHA(ReleaseChannelStable, log); got != "77ba848" {
		t.Errorf("retry after failure = %q, want 77ba848", got)
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Errorf("resolver ran %d times, want 2 — a failure must not be cached", n)
	}
}

// ghcrTagRevision must walk index → linux/amd64 manifest → config blob, and
// must not mistake buildx's unknown/unknown attestation descriptor for the
// image.
func TestGhcrTagRevisionWalksIndexToRevisionLabel(t *testing.T) {
	const (
		amd64Digest = "sha256:amd64manifest"
		attDigest   = "sha256:attestation"
		cfgDigest   = "sha256:config"
		fullSHA     = "77ba848f0e1d2c3b4a596877ba848f0e1d2c3b4a"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/token":
			_, _ = io.WriteString(w, `{"token":"t"}`)
		case r.URL.Path == "/v2/"+ghcrRepoSpoke+"/manifests/stable":
			_, _ = io.WriteString(w, `{"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[
			  {"digest":"`+attDigest+`","platform":{"architecture":"unknown","os":"unknown"}},
			  {"digest":"`+amd64Digest+`","platform":{"architecture":"amd64","os":"linux"}}]}`)
		case r.URL.Path == "/v2/"+ghcrRepoSpoke+"/manifests/"+amd64Digest:
			_, _ = io.WriteString(w, `{"config":{"digest":"`+cfgDigest+`"}}`)
		case r.URL.Path == "/v2/"+ghcrRepoSpoke+"/blobs/"+cfgDigest:
			_, _ = io.WriteString(w, `{"config":{"Labels":{"`+revisionLabel+`":"`+fullSHA+`"}}}`)
		default:
			t.Errorf("unexpected registry request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	savedBase := ghcrBase
	ghcrBase = srv.URL
	t.Cleanup(func() { waitChannelTargetRefreshes(t); ghcrBase = savedBase })

	got := ghcrTagRevision(ghcrRepoSpoke, ReleaseChannelStable, targetingLogger())
	if got != shortSHA(fullSHA) {
		t.Errorf("ghcrTagRevision = %q, want %q", got, shortSHA(fullSHA))
	}
}

// A single-platform manifest (no index) must resolve without the extra hop.
func TestGhcrTagRevisionHandlesSinglePlatformManifest(t *testing.T) {
	const cfgDigest = "sha256:config"
	const fullSHA = "526ef71f0e1d2c3b4a5968526ef71f0e1d2c3b4a"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			_, _ = io.WriteString(w, `{"token":"t"}`)
		case strings.HasSuffix(r.URL.Path, "/manifests/candidate"):
			_, _ = io.WriteString(w, `{"config":{"digest":"`+cfgDigest+`"}}`)
		case strings.HasSuffix(r.URL.Path, "/blobs/"+cfgDigest):
			_, _ = io.WriteString(w, `{"config":{"Labels":{"`+revisionLabel+`":"`+fullSHA+`"}}}`)
		default:
			t.Errorf("unexpected registry request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	savedBase := ghcrBase
	ghcrBase = srv.URL
	t.Cleanup(func() { waitChannelTargetRefreshes(t); ghcrBase = savedBase })

	if got := ghcrTagRevision(ghcrRepoSpoke, ReleaseChannelCandidate, targetingLogger()); got != shortSHA(fullSHA) {
		t.Errorf("ghcrTagRevision = %q, want %q", got, shortSHA(fullSHA))
	}
}

// An image published without the revision label must resolve to "", so the
// caller suppresses rather than inventing a target.
func TestGhcrTagRevisionMissingLabelResolvesEmpty(t *testing.T) {
	const cfgDigest = "sha256:config"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			_, _ = io.WriteString(w, `{"token":"t"}`)
		case strings.HasSuffix(r.URL.Path, "/manifests/stable"):
			_, _ = io.WriteString(w, `{"config":{"digest":"`+cfgDigest+`"}}`)
		default:
			_, _ = io.WriteString(w, `{"config":{"Labels":{"org.opencontainers.image.title":"hive"}}}`)
		}
	}))
	t.Cleanup(srv.Close)

	savedBase := ghcrBase
	ghcrBase = srv.URL
	t.Cleanup(func() { waitChannelTargetRefreshes(t); ghcrBase = savedBase })

	if got := ghcrTagRevision(ghcrRepoSpoke, ReleaseChannelStable, targetingLogger()); got != "" {
		t.Errorf("ghcrTagRevision = %q, want \"\" when the revision label is absent", got)
	}
}

func TestGhcrManifestBodyFailureModes(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"non-OK", http.StatusServiceUnavailable, `{"config":{"digest":"sha256:config"}}`},
		{"invalid JSON", http.StatusOK, `<html>not a manifest</html>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v2/"+ghcrRepoSpoke+"/manifests/stable" {
					t.Errorf("unexpected registry request: %s", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)

			savedBase := ghcrBase
			ghcrBase = srv.URL
			t.Cleanup(func() { waitChannelTargetRefreshes(t); ghcrBase = savedBase })

			if got := ghcrManifestBody(srv.Client(), "t", ghcrRepoSpoke, ReleaseChannelStable, targetingLogger()); got != nil {
				t.Errorf("ghcrManifestBody() = %+v, want nil", got)
			}
		})
	}
}

func TestGhcrTagRevisionBlobFailureModes(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"blob non-OK", http.StatusForbidden, `{}`},
		{"blob invalid JSON", http.StatusOK, `<html>not a config</html>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const cfgDigest = "sha256:config"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/token":
					_, _ = io.WriteString(w, `{"token":"t"}`)
				case strings.HasSuffix(r.URL.Path, "/manifests/stable"):
					_, _ = io.WriteString(w, `{"config":{"digest":"`+cfgDigest+`"}}`)
				case strings.HasSuffix(r.URL.Path, "/blobs/"+cfgDigest):
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				default:
					t.Errorf("unexpected registry request: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)

			savedBase := ghcrBase
			ghcrBase = srv.URL
			t.Cleanup(func() { waitChannelTargetRefreshes(t); ghcrBase = savedBase })

			if got := ghcrTagRevision(ghcrRepoSpoke, ReleaseChannelStable, targetingLogger()); got != "" {
				t.Errorf("ghcrTagRevision = %q, want \"\" when config blob cannot be read", got)
			}
		})
	}
}

// ============================================================
// The heartbeat path, end to end
// ============================================================

func postChannelHeartbeat(t *testing.T, srv *HubServer, payload string) HeartbeatResponse {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/heartbeat", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("heartbeat: got %d, want 200: %s", w.Code, w.Body.String())
	}
	var resp HeartbeatResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("heartbeat: decoding response: %v", err)
	}
	return resp
}

// The live failure from #5994: a spoke-managed hive whose Deployment tracks
// :stable was answered with branch HEAD, a commit its tag withholds, on every
// beat forever. It must now be told to reach what :stable carries.
func TestHeartbeatTargetsTheSpokesChannelNotBranchHead(t *testing.T) {
	resetCommitOrderState(t)
	stubBranchHead(t, "v2", "526ef71")
	stubChannelRevisions(t, map[string]string{"stable": "77ba848"})
	// An instruction is gated on the target being PROVEN newer than the running
	// build, so the ancestry answer has to be known for the beat to deliver.
	seedCommitOrder("old1111", "77ba848", false)
	srv := newHubServerForTest(t)
	srv.setHubSecret("")

	resp := postChannelHeartbeat(t, srv,
		`{"hive_id":"chan-spoke","git_hash":"old1111","git_branch":"v2","auto_upgrade":true,`+
			`"image_ref":"ghcr.io/hivecommons/hive:stable"}`)

	if resp.UpgradeTo != "77ba848" {
		t.Errorf("upgrade_to = %q, want the stable channel's commit 77ba848, not branch head 526ef71", resp.UpgradeTo)
	}
	// latest_sha still answers "how far has the branch moved" — the behind-count
	// the dashboard renders is a different question from what a spoke can reach.
	if resp.LatestSHA != "526ef71" {
		t.Errorf("latest_sha = %q, want the branch head 526ef71", resp.LatestSHA)
	}
}

// A spoke already at its channel's commit is up to date, however far the branch
// has run ahead. This is the state the 41 alerting spokes were actually in.
func TestHeartbeatNoUpgradeWhenSpokeIsAtItsChannel(t *testing.T) {
	resetCommitOrderState(t)
	stubBranchHead(t, "v2", "526ef71")
	stubChannelRevisions(t, map[string]string{"stable": "77ba848"})
	srv := newHubServerForTest(t)
	srv.setHubSecret("")

	resp := postChannelHeartbeat(t, srv,
		`{"hive_id":"at-chan","git_hash":"77ba848","git_branch":"v2","auto_upgrade":true,`+
			`"image_ref":"ghcr.io/hivecommons/hive:stable"}`)

	if resp.UpgradeTo != "" {
		t.Errorf("upgrade_to = %q, want empty — the spoke is at everything its tag offers", resp.UpgradeTo)
	}
}

// An unresolvable channel must produce silence, not a branch-head fallback.
func TestHeartbeatWithholdsWhenChannelDoesNotResolve(t *testing.T) {
	resetCommitOrderState(t)
	stubBranchHead(t, "v2", "526ef71")
	stubChannelRevisions(t, map[string]string{}) // stable resolves to nothing
	srv := newHubServerForTest(t)
	srv.setHubSecret("")

	resp := postChannelHeartbeat(t, srv,
		`{"hive_id":"unres-chan","git_hash":"old1111","git_branch":"v2","auto_upgrade":true,`+
			`"image_ref":"ghcr.io/hivecommons/hive:stable"}`)

	if resp.UpgradeTo != "" {
		t.Errorf("upgrade_to = %q, want empty — branch head must never stand in for an unresolved channel", resp.UpgradeTo)
	}
}

// A spoke AHEAD of its channel must not be handed the channel's older commit:
// that is a downgrade instruction, a failure mode the branch-head path never had.
func TestHeartbeatNoDowngradeWhenSpokeIsAheadOfItsChannel(t *testing.T) {
	resetCommitOrderState(t)
	stubBranchHead(t, "v2", "526ef71")
	stubChannelRevisions(t, map[string]string{"stable": "77ba848"})
	seedCommitOrder("ahead11", "77ba848", true)
	srv := newHubServerForTest(t)
	srv.setHubSecret("")

	resp := postChannelHeartbeat(t, srv,
		`{"hive_id":"ahead-chan","git_hash":"ahead11","git_branch":"v2","auto_upgrade":true,`+
			`"image_ref":"ghcr.io/hivecommons/hive:stable"}`)

	if resp.UpgradeTo != "" {
		t.Errorf("upgrade_to = %q, want empty — instructing the channel commit here is a downgrade", resp.UpgradeTo)
	}
}

// A branch-tracking spoke is untouched by all of the above: branch head is
// exactly what its moving tag delivers.
func TestHeartbeatBranchTrackingSpokeStillGetsBranchHead(t *testing.T) {
	resetCommitOrderState(t)
	stubBranchHead(t, "v2", "526ef71")
	stubChannelRevisions(t, map[string]string{"stable": "77ba848"})
	srv := newHubServerForTest(t)
	srv.setHubSecret("")

	resp := postChannelHeartbeat(t, srv,
		`{"hive_id":"branch-spoke","git_hash":"old1111","git_branch":"v2","auto_upgrade":true,`+
			`"image_ref":"ghcr.io/hivecommons/hive:v2-latest"}`)

	if resp.UpgradeTo != "526ef71" {
		t.Errorf("upgrade_to = %q, want the branch head 526ef71", resp.UpgradeTo)
	}
}

// A spoke that reports no image ref at all (an older build) keeps the historical
// branch-head behaviour — there is nothing to resolve a channel from.
func TestHeartbeatSpokeWithoutImageRefKeepsBranchHead(t *testing.T) {
	resetCommitOrderState(t)
	stubBranchHead(t, "v2", "526ef71")
	stubChannelRevisions(t, map[string]string{"stable": "77ba848"})
	srv := newHubServerForTest(t)
	srv.setHubSecret("")

	resp := postChannelHeartbeat(t, srv,
		`{"hive_id":"no-ref-spoke","git_hash":"old1111","git_branch":"v2","auto_upgrade":true}`)

	if resp.UpgradeTo != "526ef71" {
		t.Errorf("upgrade_to = %q, want the branch head 526ef71", resp.UpgradeTo)
	}
}

// A registry that does not carry the tag at all, and an index with no
// linux/amd64 image in it, must both resolve to "" rather than to a guess.
func TestGhcrTagRevisionFailsClosed(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"tag absent", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				_, _ = io.WriteString(w, `{"token":"t"}`)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}},
		{"index carries only an attestation", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				_, _ = io.WriteString(w, `{"token":"t"}`)
				return
			}
			_, _ = io.WriteString(w, `{"manifests":[{"digest":"sha256:att","platform":{"architecture":"unknown","os":"unknown"}}]}`)
		}},
		{"manifest has no config descriptor", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				_, _ = io.WriteString(w, `{"token":"t"}`)
				return
			}
			_, _ = io.WriteString(w, `{"config":{}}`)
		}},
		{"token response is not JSON", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `<html>rate limited</html>`)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			t.Cleanup(srv.Close)
			savedBase := ghcrBase
			ghcrBase = srv.URL
			t.Cleanup(func() { waitChannelTargetRefreshes(t); ghcrBase = savedBase })

			if got := ghcrTagRevision(ghcrRepoSpoke, ReleaseChannelStable, targetingLogger()); got != "" {
				t.Errorf("ghcrTagRevision = %q, want \"\" — an unresolvable channel must never produce a target", got)
			}
		})
	}
}

// ============================================================
// Hub-managed fallback: the armed target must be reachable too
// ============================================================

// armHubManagedUpgrade registers hive id (via one heartbeat) and then arms the
// hub-managed heartbeat fallback at target, the way manual/bulk/stale-recovery
// arming did before they became channel-aware.
func armHubManagedUpgrade(t *testing.T, srv *HubServer, id, gitHash, target string) {
	t.Helper()
	postChannelHeartbeat(t, srv,
		`{"hive_id":"`+id+`","git_hash":"`+gitHash+`","git_branch":"v2","auto_upgrade":false,`+
			`"image_ref":"ghcr.io/hivecommons/hive:stable"}`)
	srv.mu.Lock()
	if srv.heartbeatUpgrade == nil {
		srv.heartbeatUpgrade = map[string]string{}
	}
	srv.heartbeatUpgrade[id] = target
	for i := range srv.registry.Hives {
		if srv.registry.Hives[i].ID == id {
			srv.beginUpgrade(i, target)
		}
	}
	srv.mu.Unlock()
}

// The 2026-09-09 wedge: 12 :stable spokes were armed at the v4 tip. Each one
// re-pulled :stable, came back on the channel's commit, and was told again on
// every beat to reach a commit its tag does not carry — "Upgrading" forever
// with a ✓ on the SHA. A spoke already at its channel's commit must drain the
// fallback and clear the latch, whatever was armed.
func TestHeartbeatDrainsHubManagedTargetWhenSpokeIsAtItsChannel(t *testing.T) {
	resetCommitOrderState(t)
	stubBranchHead(t, "v2", "0056109")
	stubChannelRevisions(t, map[string]string{"stable": "55bd2bc"})
	srv := newHubServerForTest(t)
	srv.setHubSecret("")
	armHubManagedUpgrade(t, srv, "wedged", "55bd2bc", "0056109")

	resp := postChannelHeartbeat(t, srv,
		`{"hive_id":"wedged","git_hash":"55bd2bc","git_branch":"v2","auto_upgrade":false,`+
			`"image_ref":"ghcr.io/hivecommons/hive:stable"}`)

	if resp.UpgradeTo != "" {
		t.Errorf("upgrade_to = %q, want empty — the spoke is at everything :stable carries", resp.UpgradeTo)
	}
	srv.mu.RLock()
	_, armed := srv.heartbeatUpgrade["wedged"]
	var latched bool
	for _, h := range srv.registry.Hives {
		if h.ID == "wedged" {
			latched = h.Upgrading || h.UpgradeTarget != ""
		}
	}
	srv.mu.RUnlock()
	if armed {
		t.Error("heartbeat fallback still armed for a spoke at its channel's commit")
	}
	if latched {
		t.Error("Upgrading latch still set for a spoke at its channel's commit")
	}
}

// A hub-managed :stable spoke that is genuinely behind its channel but was
// armed at the branch tip must be re-aimed at the channel's commit, not told
// to reach the tip.
func TestHeartbeatReaimsHubManagedTargetAtTheSpokesChannel(t *testing.T) {
	resetCommitOrderState(t)
	stubBranchHead(t, "v2", "0056109")
	stubChannelRevisions(t, map[string]string{"stable": "55bd2bc"})
	// The re-aim is gated on the channel's commit being proven newer than what
	// the hive runs, so seed that answer.
	seedCommitOrder("df9b867", "55bd2bc", false)
	srv := newHubServerForTest(t)
	srv.setHubSecret("")
	armHubManagedUpgrade(t, srv, "behind", "df9b867", "0056109")

	resp := postChannelHeartbeat(t, srv,
		`{"hive_id":"behind","git_hash":"df9b867","git_branch":"v2","auto_upgrade":false,`+
			`"image_ref":"ghcr.io/hivecommons/hive:stable"}`)

	if resp.UpgradeTo != "55bd2bc" {
		t.Errorf("upgrade_to = %q, want the channel's commit 55bd2bc, not the armed tip 0056109", resp.UpgradeTo)
	}
	srv.mu.RLock()
	got := srv.heartbeatUpgrade["behind"]
	var target string
	for _, h := range srv.registry.Hives {
		if h.ID == "behind" {
			target = h.UpgradeTarget
		}
	}
	srv.mu.RUnlock()
	if got != "55bd2bc" || target != "55bd2bc" {
		t.Errorf("armed = %q, registry target = %q, want both re-aimed to 55bd2bc", got, target)
	}
}

// A branch-tracking hub-managed spoke is unaffected by the guard: the armed
// branch tip IS reachable for it.
func TestHeartbeatHubManagedBranchSpokeKeepsArmedTip(t *testing.T) {
	resetCommitOrderState(t)
	stubBranchHead(t, "v2", "0056109")
	stubChannelRevisions(t, map[string]string{"stable": "55bd2bc"})
	srv := newHubServerForTest(t)
	srv.setHubSecret("")
	postChannelHeartbeat(t, srv,
		`{"hive_id":"br","git_hash":"df9b867","git_branch":"v2","auto_upgrade":false,`+
			`"image_ref":"ghcr.io/hivecommons/hive:v2-latest"}`)
	srv.mu.Lock()
	if srv.heartbeatUpgrade == nil {
		srv.heartbeatUpgrade = map[string]string{}
	}
	srv.heartbeatUpgrade["br"] = "0056109"
	srv.mu.Unlock()

	resp := postChannelHeartbeat(t, srv,
		`{"hive_id":"br","git_hash":"df9b867","git_branch":"v2","auto_upgrade":false,`+
			`"image_ref":"ghcr.io/hivecommons/hive:v2-latest"}`)

	if resp.UpgradeTo != "0056109" {
		t.Errorf("upgrade_to = %q, want the armed branch tip 0056109 for a branch-tracking spoke", resp.UpgradeTo)
	}
}

// An unresolvable channel withholds the hub-managed target rather than
// delivering one the hub cannot vouch for.
func TestHeartbeatWithholdsHubManagedTargetWhenChannelDoesNotResolve(t *testing.T) {
	resetCommitOrderState(t)
	stubBranchHead(t, "v2", "0056109")
	stubChannelRevisions(t, map[string]string{})
	srv := newHubServerForTest(t)
	srv.setHubSecret("")
	armHubManagedUpgrade(t, srv, "dark", "df9b867", "0056109")

	resp := postChannelHeartbeat(t, srv,
		`{"hive_id":"dark","git_hash":"df9b867","git_branch":"v2","auto_upgrade":false,`+
			`"image_ref":"ghcr.io/hivecommons/hive:stable"}`)

	if resp.UpgradeTo != "" {
		t.Errorf("upgrade_to = %q, want empty when the channel cannot be resolved", resp.UpgradeTo)
	}
}

func TestCachedListChannelBranchCommitsCoalescesConcurrentCalls(t *testing.T) {
	resetChannelBranchCommitsCacheForTest()
	origFetch := fetchChannelBranchCommits
	defer func() {
		fetchChannelBranchCommits = origFetch
		resetChannelBranchCommitsCacheForTest()
	}()

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls int32
	want := []branchSHAInfo{{SHA: "abc1234", Message: "tip"}}
	fetchChannelBranchCommits = func(branch string, _ *slog.Logger) []branchSHAInfo {
		if branch != "v5" {
			t.Errorf("branch = %q, want v5", branch)
		}
		atomic.AddInt32(&calls, 1)
		started <- struct{}{}
		<-release
		return want
	}

	const waiters = 6
	results := make(chan []branchSHAInfo, waiters)
	for i := 0; i < waiters; i++ {
		go func() { results <- cachedListChannelBranchCommits("v5", targetingLogger()) }()
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("fetch did not start")
	}
	close(release)
	for i := 0; i < waiters; i++ {
		select {
		case got := <-results:
			if len(got) != 1 || got[0].SHA != want[0].SHA {
				t.Fatalf("result = %#v, want %#v", got, want)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for coalesced result")
		}
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("fetch calls = %d, want 1", got)
	}
}

func TestCachedListChannelBranchCommitsUsesPositiveTTL(t *testing.T) {
	resetChannelBranchCommitsCacheForTest()
	origFetch := fetchChannelBranchCommits
	defer func() {
		fetchChannelBranchCommits = origFetch
		resetChannelBranchCommitsCacheForTest()
	}()

	var calls int32
	fetchChannelBranchCommits = func(branch string, _ *slog.Logger) []branchSHAInfo {
		atomic.AddInt32(&calls, 1)
		return []branchSHAInfo{{SHA: "abc1234", Message: branch}}
	}
	first := cachedListChannelBranchCommits("v5", targetingLogger())
	second := cachedListChannelBranchCommits("v5", targetingLogger())
	if len(first) != 1 || len(second) != 1 || first[0].SHA != second[0].SHA {
		t.Fatalf("cached results differ: first=%#v second=%#v", first, second)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("fetch calls = %d, want 1", got)
	}
}

func TestCachedListChannelBranchCommitsDoesNotCacheNil(t *testing.T) {
	resetChannelBranchCommitsCacheForTest()
	origFetch := fetchChannelBranchCommits
	defer func() {
		fetchChannelBranchCommits = origFetch
		resetChannelBranchCommitsCacheForTest()
	}()

	var calls int32
	fetchChannelBranchCommits = func(branch string, _ *slog.Logger) []branchSHAInfo {
		if atomic.AddInt32(&calls, 1) == 1 {
			return nil
		}
		return []branchSHAInfo{{SHA: "def5678", Message: branch}}
	}
	if got := cachedListChannelBranchCommits("v5", targetingLogger()); got != nil {
		t.Fatalf("first result = %#v, want nil", got)
	}
	if got := cachedListChannelBranchCommits("v5", targetingLogger()); len(got) != 1 || got[0].SHA != "def5678" {
		t.Fatalf("second result = %#v, want fetched commit", got)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("fetch calls = %d, want 2", got)
	}
}
