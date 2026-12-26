package spoke

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// Digest-verifiable deployment (#26127). ImageRef reports what the Deployment
// SPEC asks for; nothing reported what the kubelet actually pulled. This file
// closes that gap: the running pod's own status carries
// status.containerStatuses[].imageID — the registry digest of the image the
// container really runs — and that value rides the heartbeat beside ImageRef
// so the hub can verify a channel follower against the digest its channel
// resolves to instead of inferring health from a tag.

// selfPodDigestHexLen is the length of a sha256 manifest digest in hex, the
// same shape pkg/hub's digest_pin.go normalizes to.
const selfPodDigestHexLen = 64

var (
	selfPodDigestMu        sync.RWMutex
	selfPodDigestCached    string
	selfPodDigestFetched   time.Time
	selfPodDigestAttempted bool
)

// SelfPodImageDigest returns the manifest digest of the image this pod's hive
// container actually pulled and is running, cached like SelfDeploymentImage.
//
// It is exported for the SPOKE's heartbeat collector, which reports it as
// image_digest alongside image_ref. Empty (never an error) when this process
// is not running in-cluster, the pod cannot be read (a Role without pods get
// — the pre-#26127 hive-self-upgrade grant — answers 403), the runtime
// reports no digest for the container, or the read fails for any other
// reason. An empty value means "unknown", and every hub consumer must treat
// it as no-signal rather than drift. A failed read is cached the same as a
// successful one so an off-cluster process does not retry an API call it can
// never satisfy on every heartbeat.
func SelfPodImageDigest() string {
	selfPodDigestMu.RLock()
	if selfPodDigestAttempted && time.Since(selfPodDigestFetched) < selfImageCacheTTL {
		d := selfPodDigestCached
		selfPodDigestMu.RUnlock()
		return d
	}
	selfPodDigestMu.RUnlock()

	d := selfPodImageDigest()
	selfPodDigestMu.Lock()
	selfPodDigestCached = d
	selfPodDigestFetched = time.Now()
	selfPodDigestAttempted = true
	selfPodDigestMu.Unlock()
	return d
}

// selfPodImageDigest reads this pod's own status through the in-cluster API
// and extracts the hive container's imageID digest. The pod name is the pod's
// hostname — Kubernetes sets a pod's hostname to its name — and the namespace
// comes from the mounted ServiceAccount projection, exactly like the
// Deployment reads in self_upgrade.go.
func selfPodImageDigest() string {
	ns, err := os.ReadFile(k8sNamespacePath)
	if err != nil {
		return ""
	}
	namespace := strings.TrimSpace(string(ns))
	if namespace == "" {
		return ""
	}
	hostname, err := os.Hostname()
	if err != nil {
		return ""
	}
	pod := strings.TrimSpace(hostname)
	if pod == "" {
		return ""
	}
	body, err := k8sAPIGet(fmt.Sprintf("/api/v1/namespaces/%s/pods/%s", namespace, pod))
	if err != nil {
		return ""
	}
	return podImageDigestFromJSON(body)
}

// podImageDigestFromJSON extracts the imageID digest of the pod's first spec
// container (the hive container — the same container selfDeploymentImageInfo
// reads the image of) from a Pod object's JSON. Empty when the status carries
// no usable digest for that container: a container that has not pulled yet,
// a runtime that reports a bare image ID, or an unparseable body.
func podImageDigestFromJSON(body []byte) string {
	var pod struct {
		Spec struct {
			Containers []struct {
				Name string `json:"name"`
			} `json:"containers"`
		} `json:"spec"`
		Status struct {
			ContainerStatuses []struct {
				Name    string `json:"name"`
				ImageID string `json:"imageID"`
			} `json:"containerStatuses"`
		} `json:"status"`
	}
	if err := json.Unmarshal(body, &pod); err != nil {
		return ""
	}
	if len(pod.Spec.Containers) == 0 {
		return ""
	}
	want := pod.Spec.Containers[0].Name
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name != want {
			continue
		}
		return imageIDDigest(cs.ImageID)
	}
	return ""
}

// imageIDDigest normalizes a container status imageID into the canonical
// "sha256:<64 hex>" form, or "" when the value carries no digest. Runtimes
// report a pullable reference ("ghcr.io/repo@sha256:…", optionally with a
// "docker-pullable://" scheme) or — for runtimes with no registry digest — a
// local image ID ("sha256:<64 hex>", "docker://sha256:<64 hex>"). The local
// form is the image CONFIG-blob digest, not a manifest digest, so it can never
// equal the channel's registry digest; only a value with a repository@ part is
// a manifest digest, and everything else must read as unknown, not be mistaken
// for one.
func imageIDDigest(imageID string) string {
	ref := strings.TrimSpace(imageID)
	if ref == "" {
		return ""
	}
	// Cut a runtime scheme ("docker-pullable://") so the reference parses.
	if _, rest, ok := strings.Cut(ref, "://"); ok {
		ref = rest
	}
	// Require repository@digest: a bare sha256:<hex> (with or without a
	// scheme) is a local image config ID, not a registry manifest digest.
	repo, digest, ok := strings.Cut(ref, "@")
	if !ok || strings.TrimSpace(repo) == "" {
		return ""
	}
	digest = strings.ToLower(strings.TrimSpace(digest))
	if !strings.HasPrefix(digest, "sha256:") {
		return ""
	}
	hex := strings.TrimPrefix(digest, "sha256:")
	if len(hex) != selfPodDigestHexLen {
		return ""
	}
	for i := 0; i < len(hex); i++ {
		c := hex[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return digest
}
