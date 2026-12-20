package dashboard

import (
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// Detecting a hive GitHub cannot deliver webhooks to (hivecommons/hive#23269).
//
// github.webhooks.polling_only (#23188) silences the webhook banners, but only
// once the owner finds and sets it. Most hives that cannot receive webhooks
// can tell for themselves: they have never accepted a delivery, and the
// payload URL GitHub would have to call names a host GitHub cannot reach (a
// private, loopback, link-local or CGNAT address, or a tailnet, mDNS,
// private-network or single-label name). Such a hive polls by design: no
// banner, and the status names the reason. A hive that HAS accepted a delivery before, or that sees
// rejected deliveries arrive, can be reached, so the #22441 banner stays.

// webhookNotReachablePrefix starts the mode_reason of a hive detected as
// unreachable; the detected cause and a closing parenthesis follow.
const webhookNotReachablePrefix = "polling (webhooks not reachable from GitHub: "

// webhookCGNATPrefix is the shared address space of RFC 6598, which Tailscale
// assigns tailnet addresses from.
var webhookCGNATPrefix = netip.MustParsePrefix("100.64.0.0/10")

// webhookDeliveredState remembers, across restarts, that this hive has
// accepted at least one webhook delivery: the marker file on the data volume
// exists from the first observed delivery on. A hive that once received
// deliveries and stopped is the fixable #22441 case, never "not reachable".
var webhookDeliveredState = struct {
	mu        sync.Mutex
	path      string
	loaded    bool
	delivered bool
}{path: "/data/github-webhook-delivered"}

// setWebhookDeliveredMarkerPathForTest points the marker at path, forgets
// what was loaded, and returns a func that restores the previous state.
func setWebhookDeliveredMarkerPathForTest(path string) func() {
	st := &webhookDeliveredState
	st.mu.Lock()
	prevPath, prevLoaded, prevDelivered := st.path, st.loaded, st.delivered
	st.path, st.loaded, st.delivered = path, false, false
	st.mu.Unlock()
	return func() {
		st.mu.Lock()
		st.path, st.loaded, st.delivered = prevPath, prevLoaded, prevDelivered
		st.mu.Unlock()
	}
}

// webhookEverDelivered reports whether this hive has ever accepted a webhook
// delivery: one is in the live snapshot, or the marker file says an earlier
// process saw one. The first delivery seen writes the marker; a failed write
// is logged once and the fact is still kept for this process.
func (s *Server) webhookEverDelivered(snap github.WebhookHealth) bool {
	st := &webhookDeliveredState
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.delivered {
		return true
	}
	if !st.loaded {
		st.loaded = true
		if _, err := os.Stat(st.path); err == nil {
			st.delivered = true
			return true
		}
	}
	if snap.LastEventAt == nil {
		return false
	}
	st.delivered = true
	stamp := snap.LastEventAt.UTC().Format(time.RFC3339) + "\n"
	if err := os.WriteFile(st.path, []byte(stamp), 0o600); err != nil && s.logger != nil {
		s.logger.Warn("cannot persist the first accepted webhook delivery; after a restart an unreachable payload host is taken as never delivered", "path", st.path, "error", err)
	}
	return true
}

// webhookNotReachableReason returns why GitHub cannot deliver webhooks to this
// hive, or "" when it can or the hive cannot tell. It is non-empty only while
// polling, with no delivery ever accepted, no rejected delivery seen, and a
// payload URL that is missing or whose host GitHub cannot reach.
func (s *Server) webhookNotReachableReason(snap github.WebhookHealth, payloadURL string) string {
	if s.webhookEverDelivered(snap) {
		return ""
	}
	if snap.Mode != github.WebhookModePolling || snap.LastRejectedAt != nil || snap.Rejected1h > 0 {
		return ""
	}
	if strings.TrimSpace(payloadURL) == "" {
		// Relayed deliveries come through the hub, so a missing URL says
		// nothing there; without a config nothing can be judged.
		if s.deps == nil || s.deps.Config == nil || snap.Verification == github.WebhookVerificationRelay {
			return ""
		}
		return "this hive has no public URL configured; set dashboard.public_url if GitHub can reach it"
	}
	return webhookPayloadUnreachableReason(payloadURL)
}

// webhookPayloadUnreachableReason classifies the payload URL's host by its
// literal form only (no DNS lookup: what this host resolves a name to says
// nothing about what GitHub resolves it to). It returns "" for a host that
// may be public, and for an empty or unparsable URL. A *.ts.net name counts
// as unreachable (the #23269 evidence case), but see
// webhookPayloadHostMayBeFunnel: one-click hook creation stays offered for it.
func webhookPayloadUnreachableReason(payloadURL string) string {
	u, err := url.Parse(strings.TrimSpace(payloadURL))
	if err != nil {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return ""
	}
	kind := ""
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		switch {
		case ip.IsLoopback():
			kind = "a loopback address"
		case ip.IsUnspecified():
			kind = "an unspecified address"
		case ip.IsLinkLocalUnicast():
			kind = "a link-local address"
		case ip.IsPrivate():
			kind = "a private address"
		case webhookCGNATPrefix.Contains(ip):
			kind = "a CGNAT address (100.64.0.0/10, used by Tailscale)"
		}
	} else {
		switch {
		case host == "localhost" || strings.HasSuffix(host, ".localhost"):
			kind = "a loopback name"
		case strings.HasSuffix(host, ".ts.net"):
			kind = "a Tailscale tailnet name (*.ts.net; if Tailscale Funnel serves it publicly, create the webhook to receive deliveries)"
		case strings.HasSuffix(host, ".local"):
			kind = "a multicast DNS name (*.local)"
		case strings.HasSuffix(host, ".internal"), strings.HasSuffix(host, ".home.arpa"):
			kind = "a private-network name"
		case !strings.Contains(host, "."):
			kind = "a single-label name with no public DNS"
		}
	}
	if kind == "" {
		return ""
	}
	return "payload URL host " + host + " is " + kind
}

// webhookPayloadHostMayBeFunnel reports whether the payload URL's host is a
// *.ts.net name. A Tailscale Funnel host is public under the same name a
// tailnet-only host has, so the literal host cannot tell them apart: such a
// hive is classified not_reachable (no banner), yet one-click hook creation
// stays offered, since its first delivery proves it reachable and clears the
// classification.
func webhookPayloadHostMayBeFunnel(payloadURL string) bool {
	u, err := url.Parse(strings.TrimSpace(payloadURL))
	if err != nil {
		return false
	}
	return strings.HasSuffix(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), ".ts.net")
}
