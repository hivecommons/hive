package spoke

// self_pod_digest.go — the running pod's image digest (#26127). The heartbeat
// reports it as image_digest beside image_ref so the hub can verify a channel
// follower against the digest its channel resolves to. These tests pin:
//
//   - imageIDDigest: every shape a runtime reports for container status
//     imageID normalizes to the canonical "sha256:<64 hex>", and every
//     non-digest shape (bare local image ID, truncated digest, junk) reads
//     as "" — unknown, never a value that could be mistaken for a digest;
//   - podImageDigestFromJSON: the digest comes from the FIRST spec
//     container's status (the hive container, the same container
//     selfDeploymentImageInfo reads the ref of), not from an init container
//     or a differently-named sidecar;
//   - SelfPodImageDigest: the in-cluster read is cached like
//     SelfDeploymentImage, a failed read (403 from a Role without pods get)
//     caches "" instead of retrying every beat, and off-cluster processes
//     never issue a request at all.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// digest64 renders a canonical sha256 digest with the given 7-char prefix.
func digest64(prefix string) string {
	return "sha256:" + prefix + repeatTo64(prefix)
}

func repeatTo64(prefix string) string {
	out := ""
	for len(prefix)+len(out) < 64 {
		out += "0"
	}
	return out[:64-len(prefix)]
}

// resetSelfPodDigestCache clears the memoised pod digest so each test starts
// from a cold cache and restores the previous state afterwards.
func resetSelfPodDigestCache(t *testing.T) {
	t.Helper()
	selfPodDigestMu.Lock()
	pc, pf, pa := selfPodDigestCached, selfPodDigestFetched, selfPodDigestAttempted
	selfPodDigestCached, selfPodDigestFetched, selfPodDigestAttempted = "", time.Time{}, false
	selfPodDigestMu.Unlock()
	t.Cleanup(func() {
		selfPodDigestMu.Lock()
		selfPodDigestCached, selfPodDigestFetched, selfPodDigestAttempted = pc, pf, pa
		selfPodDigestMu.Unlock()
	})
}

func TestImageIDDigestNormalizesRuntimeShapes(t *testing.T) {
	good := digest64("a1b2c3d")
	cases := []struct {
		name, in, want string
	}{
		{"pullable reference", "ghcr.io/hivecommons/hive@" + good, good},
		{"registry with port", "registry:5000/repo@" + good, good},
		{"docker-pullable", "docker-pullable://ghcr.io/hivecommons/hive@" + good, good},
		{"docker local config id (64 hex)", "docker://" + good, ""},
		{"bare local config id (64 hex)", good, ""},
		{"uppercase hex normalizes", "repo@sha256:" + "A1B2C3D" + repeatTo64("A1B2C3D"), good},
		{"whitespace", "  repo@" + good + "\n", good},
		{"empty", "", ""},
		{"bare local image id", "sha256:deadbeef", ""},
		{"truncated digest", "sha256:a1b2c3d", ""},
		{"non-hex body", "sha256:" + repeatTo64("zzzzzzz"), ""},
		{"other algorithm", "sha512:" + repeatTo64("a1b2c3d"), ""},
		{"bare repo without digest", "ghcr.io/hivecommons/hive:v4-latest", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := imageIDDigest(tc.in); got != tc.want {
				t.Fatalf("imageIDDigest(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// pullable renders a registry-pullable imageID for a digest.
func pullable(digest string) string { return "ghcr.io/hivecommons/hive@" + digest }

// podJSON renders a Pod whose first spec container is the hive container.
func podJSON(hiveImageID string, extra ...string) string {
	statuses := fmt.Sprintf(`{"name":"hive","imageID":%q}`, hiveImageID)
	for i, id := range extra {
		statuses += fmt.Sprintf(`,{"name":"sidecar-%d","imageID":%q}`, i, id)
	}
	return fmt.Sprintf(
		`{"spec":{"containers":[{"name":"hive"},{"name":"sidecar-0"}]},`+
			`"status":{"containerStatuses":[%s]}}`, statuses)
}

func TestPodImageDigestFromJSONPicksHiveContainer(t *testing.T) {
	hive := digest64("a1b2c3d")
	sidecar := digest64("ffffff0")
	got := podImageDigestFromJSON([]byte(podJSON(pullable(hive), pullable(sidecar))))
	if got != hive {
		t.Fatalf("digest = %q, want the first spec container's digest %q (not the sidecar's %q)", got, hive, sidecar)
	}
}

func TestPodImageDigestFromJSONShapes(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"docker-pullable imageID", podJSON("docker-pullable://" + pullable(digest64("feedbee"))), digest64("feedbee")},
		{"docker local config id", podJSON("docker://" + digest64("feedbee")), ""},
		{"no digest reported", podJSON("sha256:deadbeef"), ""},
		{"no statuses", `{"spec":{"containers":[{"name":"hive"}]},"status":{}}`, ""},
		{"hive container missing from statuses", `{"spec":{"containers":[{"name":"hive"}]},"status":{"containerStatuses":[{"name":"other","imageID":"x"}]}}`, ""},
		{"no spec containers", `{"spec":{"containers":[]},"status":{"containerStatuses":[{"name":"hive","imageID":"x"}]}}`, ""},
		{"unparseable body", `{`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := podImageDigestFromJSON([]byte(tc.body)); got != tc.want {
				t.Fatalf("podImageDigestFromJSON = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSelfPodImageDigestReadsOwnPod(t *testing.T) {
	resetSelfPodDigestCache(t)
	want := digest64("a1b2c3d")
	var paths atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths.Store(r.URL.Path)
		w.Write([]byte(podJSON(pullable(want))))
	}))
	defer srv.Close()
	withFakeK8sAPI(t, srv)

	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if got := SelfPodImageDigest(); got != want {
		t.Fatalf("SelfPodImageDigest = %q, want %q", got, want)
	}
	if p, _ := paths.Load().(string); p != "/api/v1/namespaces/hive-hosted-test/pods/"+hostname {
		t.Fatalf("requested %q, want the spoke's own pod path", p)
	}
}

// A Role without pods get (every hive provisioned before #26127) answers 403;
// the digest must read as unknown and the failed read must be CACHED so the
// spoke does not hammer the API on every heartbeat.
func TestSelfPodImageDigestCachesFailedRead(t *testing.T) {
	resetSelfPodDigestCache(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer srv.Close()
	withFakeK8sAPI(t, srv)

	if got := SelfPodImageDigest(); got != "" {
		t.Fatalf("a 403 must read as no digest, got %q", got)
	}
	if got := SelfPodImageDigest(); got != "" {
		t.Fatalf("cached failed read must stay empty, got %q", got)
	}
	if n := requests.Load(); n != 1 {
		t.Fatalf("the failed read must be cached, but %d requests were issued", n)
	}
}

// Off-cluster (no namespace file) no request is issued at all — same contract
// as SelfDeploymentImage, and the assertion pins the guard rather than a
// stub's refusal.
func TestSelfPodImageDigestIssuesNoRequestOffCluster(t *testing.T) {
	resetSelfPodDigestCache(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Write([]byte(podJSON(pullable(digest64("a1b2c3d")))))
	}))
	defer srv.Close()
	withFakeK8sAPI(t, srv)

	old := k8sNamespacePath
	k8sNamespacePath = filepath.Join(t.TempDir(), "absent")
	t.Cleanup(func() { k8sNamespacePath = old })

	if got := SelfPodImageDigest(); got != "" {
		t.Fatalf("off-cluster must read as no digest, got %q", got)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("no request may be issued without a namespace, got %d", n)
	}
}
