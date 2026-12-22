package hub

import (
	"fmt"
	"strings"
)

// Digest-verifiable deployment (#26127). A channel switch used to be judged
// complete when the heartbeat reported a matching TAG, and the version pill
// derived "pinned"/"floating" from the Deployment's image REF — what the
// Deployment says it runs, not what the running pod pulled. The hub already
// resolves every channel tag to a digest (release_channels.go); comparing
// that against the digest the spoke's pod actually runs (heartbeat
// image_digest) makes "what this hive runs" provable rather than inferred.

const (
	// ChannelDigestVerified marks a channel-following hive whose reported
	// running digest equals the digest its tracked channel currently resolves
	// to: the pod is running the channel's exact image.
	ChannelDigestVerified = "verified"
	// ChannelDigestDrifted marks a hive whose reported running digest and
	// tracked-channel digest are both known and differ: the pod is running a
	// build the channel no longer carries (stale pod, a partially rolled
	// deployment, or a registry retag mid-switch).
	ChannelDigestDrifted = "drifted"
)

// channelDigestVerdict compares the digest a spoke reports RUNNING against
// the digest its tracked channel currently resolves to.
//
// Returns the verdict (ChannelDigestVerified / ChannelDigestDrifted) and a
// reason, or ("", reason) for every state that must read as UNKNOWN:
//
//   - the hive tracks no release channel (a plain-branch hive has no channel
//     digest to compare against);
//   - the hive is digest-pinned (digest_pin.go already compares the reported
//     ref against the pin — a second verdict from a different source would
//     only disagree with it, and the pin is an operator's deliberate choice);
//   - the spoke reported no running digest (too old, no pod-read RBAC, or not
//     in-cluster) — old spokes keep today's behaviour, never drift;
//   - the channel itself is unresolved (tag absent or GHCR unreachable) — an
//     unknown channel digest is not evidence about the spoke.
//
// The reason is empty exactly when there is nothing to explain; for a drifted
// verdict it names both digests so the pill's hover can say why.
func channelDigestVerdict(trackedChannel, reportedDigest string, pin *DigestPin, targets []ChannelTarget) (verdict, reason string) {
	if !isReleaseChannel(trackedChannel) {
		return "", ""
	}
	if pin != nil && pin.Digest != "" {
		return "", ""
	}
	reportedDigest = strings.TrimSpace(reportedDigest)
	if reportedDigest == "" {
		return "", "the spoke does not report a running image digest"
	}
	channelDigest := ""
	for _, t := range targets {
		if t.Channel == trackedChannel {
			channelDigest = t.Digest
			break
		}
	}
	if channelDigest == "" {
		return "", fmt.Sprintf("the %s channel is not currently resolved to a digest", trackedChannel)
	}
	if reportedDigest == channelDigest {
		return ChannelDigestVerified, ""
	}
	return ChannelDigestDrifted, fmt.Sprintf(
		"running digest %s does not match the %s channel digest %s — the pod is not running the channel's current image",
		shortDigestForDisplay(reportedDigest), trackedChannel, shortDigestForDisplay(channelDigest))
}

// shortDigestForDisplay renders a "sha256:<64 hex>" digest as its first 7 hex
// characters for operator-facing text, the same width a short git SHA uses.
// The full digest stays in the underlying field for copy/verify.
func shortDigestForDisplay(d string) string {
	hex := strings.TrimPrefix(strings.TrimSpace(d), "sha256:")
	if len(hex) > 7 {
		return hex[:7]
	}
	return hex
}

// channelTargetDigest returns the digest a release channel currently resolves
// to from the last successful resolve, "" when the channel is unknown or was
// never resolved. Callers on the heartbeat path must use this (via
// peekChannelTargets) rather than getChannelTargets: a beat must never wait
// on a GHCR round-trip, and the dashboard/SHA poller keeps the cache warm.
func channelTargetDigest(channel string) string {
	if !isReleaseChannel(channel) {
		return ""
	}
	for _, t := range peekChannelTargets() {
		if t.Channel == channel {
			return t.Digest
		}
	}
	return ""
}
