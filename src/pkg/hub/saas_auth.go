package hub

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/mailin/wire"
)

func (s *HubServer) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isCSRFSafe(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"CSRF check failed"}`))
			return
		}
		if s.blockIfImpersonatingWrite(w, r) {
			return
		}
		username := s.getAuthUser(r)
		if username == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"not authenticated"}`))
			return
		}
		user := loadSaaSUser(username)
		if user == nil {
			ensureSaaSUser(username)
			user = loadSaaSUser(username)
		}
		if user == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unknown user — please log in again"}`))
			return
		}
		if user.Blocked {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"account blocked"}`))
			return
		}
		next(w, r)
	}
}

// requireAuthOrSpokeSelfService accepts the normal hub session for hub-dashboard
// clicks and, for a hosted spoke dashboard, the spoke's server-to-server proof
// plus the already-authenticated owner role injected by that spoke. The proof
// is verified against the hive ID in the path, so a spoke can only operate on
// its own hub record.
func (s *HubServer) requireAuthOrSpokeSelfService(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isCSRFSafe(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"CSRF check failed"}`))
			return
		}
		if s.blockIfImpersonatingWrite(w, r) {
			return
		}
		username := s.getAuthUser(r)
		if username == "" {
			spokeUser, reason := s.trustedSpokeSelfServiceUser(r, r.PathValue("id"))
			if spokeUser != "" {
				next(w, r)
				return
			}
			// Honest-error standard (#4446): every rejection on the spoke lane
			// names WHICH credential failed and what to do about it, because the
			// spoke dashboard relays this body verbatim into the operator's
			// toast — a bare "not authenticated" told a logged-in owner nothing.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
			return
		}
		user := loadSaaSUser(username)
		if user == nil {
			ensureSaaSUser(username)
			user = loadSaaSUser(username)
		}
		if user == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unknown user — please log in again"}`))
			return
		}
		if user.Blocked {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"account blocked"}`))
			return
		}
		next(w, r)
	}
}

// requireAuthOrSpokeUpgrade is retained for tests and old call sites; new
// self-service spoke actions should use requireAuthOrSpokeSelfService.
func (s *HubServer) requireAuthOrSpokeUpgrade(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuthOrSpokeSelfService(next)
}

// trustedSpokeSelfServiceUser authenticates the spoke-relayed self-service lane.
// It returns the user to attribute the action to and an empty reason on success,
// or ("", reason) on failure, where reason is an operator-facing explanation of
// exactly which credential failed (the spoke shows it verbatim in a toast).
//
// The proof (X-Hive-Proxy-Auth = the hive's own dashboard token) is the
// load-bearing credential: possession of that per-hive secret already grants
// owner on the spoke dashboard itself, so a proof-verified request is the
// spoke's authenticated operator by construction. X-Hive-User is attribution,
// not authentication — gateway-fronted spokes (the Node auth proxy on :3001)
// authenticate the operator with the shared token, strip per-user identity
// headers, and therefore relay NO X-Hive-User even for a legitimate logged-in
// owner. Rejecting that shape was the "Upgrade failed: not authenticated" bug:
// a proof-verified request with no user identity is now attributed to the
// hive's registered owner instead of being turned away.
func (s *HubServer) trustedSpokeSelfServiceUser(r *http.Request, hiveID string) (string, string) {
	username := r.Header.Get("X-Hive-User")
	proof := r.Header.Get(proxyAuthHeader)
	if hiveID == "" {
		return "", "not authenticated — spoke self-service request named no hive"
	}
	if username == "" && proof == "" {
		// Nothing to verify at all. Old spoke builds (pre proof-forwarding)
		// relay the upgrade click with no credentials whatsoever; tell the
		// operator how to upgrade past that build instead of a dead end.
		return "", "not authenticated — this spoke self-service request reached the hub with no hub session and no spoke credentials; if it came from a spoke dashboard, that spoke build is too old to relay its upgrade credentials — trigger this hive's upgrade from the hub dashboard (or enable auto-upgrade), after which the spoke button will work"
	}
	if r.Header.Get("X-Hive-Role") != saasRoleOwner {
		return "", "not authenticated — spoke self-service requests must carry the owner role"
	}
	if proof == "" {
		return "", "not authenticated — spoke self-service proof missing: the spoke sent no dashboard-token proof (X-Hive-Proxy-Auth); set DASHBOARD_AUTH_TOKEN on the spoke to its hive-secrets/dashboard-token value"
	}
	switch s.verifySpokeUpgradeProof(hiveID, proof) {
	case spokeProofOK:
		// verified — fall through to attribution below
	case spokeProofUnverifiable:
		return "", "not authenticated — the hub has no stored dashboard-token record for this hive and could not read its hive-secrets/dashboard-token secret (the hive's cluster is unreachable from the hub, e.g. push-reported); a spoke on a current build reports its token over the authenticated heartbeat — trigger this hive's upgrade from the hub dashboard once, and the spoke's Upgrade button will verify against the stored record from then on"
	default: // spokeProofMismatch
		return "", "not authenticated — spoke self-service proof rejected: the spoke's DASHBOARD_AUTH_TOKEN does not match this hive's dashboard-token secret; re-sync the spoke's token"
	}
	if username == "" {
		// Proof verified but no per-user identity (shared-token gateway
		// topology): attribute the upgrade to the hive's registered owner.
		if h := loadSaaSHive(hiveID); h != nil {
			username = h.Owner
		}
		if username == "" {
			return "", "not authenticated — spoke upgrade request carried no user identity and this hive has no registered owner to attribute it to"
		}
	}
	user := loadSaaSUser(username)
	if user == nil {
		return "", fmt.Sprintf("not authenticated — the hub has no record of user %q; log in to the hub once, then retry", username)
	}
	if user.Blocked {
		return "", "not authenticated — this account is blocked on the hub"
	}
	return username, ""
}

// spokeProofVerdict is the outcome of verifying a spoke's dashboard-token
// upgrade proof. The three-way split exists for the honest-error chain:
// "your token is wrong" and "the hub cannot check any token" demand different
// operator actions and must never share one message.
type spokeProofVerdict int

const (
	spokeProofOK spokeProofVerdict = iota
	// spokeProofMismatch: at least one reference credential was available and
	// the presented proof matched none of them.
	spokeProofMismatch
	// spokeProofUnverifiable: the hub has NO reference to check against — no
	// stored DashboardTokenHash record and no readable secret (push-reported or
	// otherwise unreachable cluster).
	spokeProofUnverifiable
)

// verifySpokeUpgradeProof checks a spoke-relayed upgrade proof against, in
// order:
//
//  1. The hub's OWN stored record (SaaSHive.DashboardTokenHash — written at
//     provisioning when the hub mints the token, refreshed from the spoke's
//     authenticated heartbeat). This needs no cluster access at all, which is
//     the point: hosted spokes on push-reported clusters (e.g. fmaas) are reached
//     only by their outbound heartbeat, and requiring a live kubectl secret
//     read there made every proof unverifiable by design.
//  2. A live read of the hive's hive-secrets/dashboard-token secret
//     (spokeProxyAuthToken, cached) — the pre-existing lane, kept as fallback
//     for hives that predate the stored record on clusters the hub CAN reach.
//     A successful live read that matches also backfills the stored record, so
//     the next verification (and a later loss of cluster access) no longer
//     depends on the cluster. A rotation the stored record missed is adopted
//     the same way: stale hash, live read matches, record refreshed.
func (s *HubServer) verifySpokeUpgradeProof(hiveID, proof string) spokeProofVerdict {
	verifiable := false
	if h := loadSaaSHive(hiveID); h != nil && h.DashboardTokenHash != "" {
		verifiable = true
		if secureCompareHub(HashDashboardToken(proof), h.DashboardTokenHash) {
			return spokeProofOK
		}
	}
	if expected := s.spokeProxyAuthToken(hiveID); expected != "" {
		verifiable = true
		if secureCompareHub(proof, expected) {
			if h := loadSaaSHive(hiveID); h != nil {
				if hash := HashDashboardToken(expected); h.DashboardTokenHash != hash {
					h.DashboardTokenHash = hash
					_ = saveSaaSHive(h)
				}
			}
			return spokeProofOK
		}
	}
	if !verifiable {
		return spokeProofUnverifiable
	}
	return spokeProofMismatch
}

// adoptSpokeDashboardTokenHash folds a heartbeat-reported dashboard-token hash
// into the hive's stored record (see HeartbeatPayload.DashboardTokenHash for
// why the spoke reports it, and verifySpokeUpgradeProof for what reads it).
// Callers must have authenticated the beat's per-hive bearer first. An empty
// or malformed value changes nothing: old spokes and token-less spokes report
// nothing, and the hub must keep whatever record it already has.
//
// The hive-secrets Secret outranks the report whenever the hub can read it
// (see detectDashboardTokenDrift): the record is the hub's cached copy of the
// Secret, not of the spoke's config, so a stuck spoke cannot drag it stale.
func (s *HubServer) adoptSpokeDashboardTokenHash(payload *HeartbeatPayload) {
	reported := payload.DashboardTokenHash
	if reported == "" || !isHexSHA256(reported) {
		return
	}
	if !strings.HasPrefix(payload.HiveID, "hosted-") && !strings.HasPrefix(payload.HiveID, "saas-") {
		return
	}
	h := loadSaaSHive(payload.HiveID)
	if h == nil {
		return
	}
	// The hive-secrets Secret is the SINGLE SOURCE OF TRUTH. When the hub can
	// read it, record ITS hash — never the beat's report alone — so a spoke
	// still running a stale config token cannot overwrite a correct record
	// with a stale one. That overwrite is exactly the second half of the
	// "invalid proxy proof header" drift: a rotated Secret updates the record
	// via the live read, then the next beat (whose hash comes from the stale
	// hive.yaml token) put the old hash back. On a push-reported cluster the
	// Secret is unreadable; there the authenticated beat remains the only
	// source, as before.
	drift := s.detectDashboardTokenDrift(payload.HiveID, reported)
	if drift.Drifted() {
		s.logger.Warn("dashboard token drift: spoke's reported token does not match its hive-secrets Secret — the spoke is running a stale config token; reload or upgrade it to converge",
			"hive_id", payload.HiveID)
	}
	target := reported
	if drift.SecretReadable {
		target = drift.SecretHash
	}
	if h.DashboardTokenHash == target {
		return
	}
	h.DashboardTokenHash = target
	if err := saveSaaSHive(h); err != nil {
		s.logger.Warn("failed to store heartbeat-reported dashboard token hash", "hive_id", payload.HiveID, "error", err)
	}
}

// dashboardTokenDrift is the detection half of the dashboard-token reconcile:
// it compares a spoke's heartbeat-reported hash (its EFFECTIVE config token)
// against the hive-secrets Secret the hub reads. A hosted spoke resolves its
// token from that Secret (src/pkg/config applyBootstrapEnv), so on a reachable
// cluster a disagreement means the spoke is still running a stale static
// dashboard.auth_token — the value that makes it reject the hub's proxy proof.
// SecretReadable false (push-reported/unreachable cluster) means there is no
// reference to compare against and the report is accepted as-is.
type dashboardTokenDrift struct {
	SecretReadable bool
	SecretHash     string
	ReportedHash   string
}

// Drifted reports whether a readable Secret and a reported hash disagree.
// An empty ReportedHash is "spoke too old to report", never drift.
func (d dashboardTokenDrift) Drifted() bool {
	return d.SecretReadable && d.ReportedHash != "" && d.ReportedHash != d.SecretHash
}

// detectDashboardTokenDrift resolves the hive's live dashboard token and
// compares it with the reported hash. The live read goes through
// spokeProxyAuthToken (memoized, bounded), and only when the hive's cluster is
// kubectl-reachable: a push-reported cluster has no readable Secret, and
// attempting a kubectl there would burn a timeout per interval for nothing.
func (s *HubServer) detectDashboardTokenDrift(hiveID, reported string) dashboardTokenDrift {
	d := dashboardTokenDrift{ReportedHash: strings.ToLower(strings.TrimSpace(reported))}
	clusterID := ""
	s.mu.RLock()
	for i := range s.registry.Hives {
		if s.registry.Hives[i].ID == hiveID {
			clusterID = s.registry.Hives[i].ClusterID
			break
		}
	}
	s.mu.RUnlock()
	if clusterID == "" {
		return d
	}
	if c, ok := s.clusters[clusterID]; !ok || !c.KubectlReachable() {
		return d
	}
	if secret := s.spokeProxyAuthToken(hiveID); secret != "" {
		d.SecretReadable = true
		d.SecretHash = HashDashboardToken(secret)
	}
	return d
}

// isHexSHA256 reports whether s is a well-formed lowercase-or-uppercase hex
// SHA-256 digest — 64 hex characters, the only shape adoptSpokeDashboardTokenHash
// will persist.
func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// isCSRFSafe reports whether a request may be allowed to MUTATE state.
//
// AUDIT F4 (replay half). This used to end with
//
//	return strings.Contains(ct, "application/json")
//
// which meant a mutation carrying NEITHER Origin NOR Referer was treated as
// safe as long as it said `Content-Type: application/json`. That fails OPEN, and
// the Content-Type is not a defence: it is fully attacker-controlled, and — the
// part that actually matters — Origin is absent in exactly the cases CSRF cares
// about. A browser omits Origin on plenty of navigations and redirect-issued
// requests, and Referer is routinely stripped by
// `Referrer-Policy: no-referrer`, privacy extensions, and corporate proxies. So
// "no headers" was never a reliable signal of "not a browser"; it was a signal
// of "we cannot tell", and the old code resolved that ambiguity in the
// attacker's favour on every requireAuth and requireAdmin write.
//
// It now fails CLOSED: a mutation must positively demonstrate it is either
// same-origin or not-a-browser. There are exactly two ways to do that.
//
//  1. Origin (preferred) or Referer matches the hub. Browsers attach Origin to
//     every cross-origin mutation and cannot forge it from script, which is what
//     makes it load-bearing.
//
//  2. The request authenticates with `Authorization: Bearer …` and sends NO
//     session cookie. This is the explicit non-browser lane, and it is safe for
//     a structural reason rather than a stylistic one: CSRF is an AMBIENT
//     credential attack. A cross-site request rides the cookie the browser
//     attaches automatically; it cannot attach an Authorization header, because
//     setting one from script requires CORS permission the hub never grants. A
//     request whose ONLY credential is a bearer token therefore cannot be
//     cross-site forged — the attacker would need the token itself, at which
//     point CSRF is irrelevant.
//
//     The "no session cookie" half is not optional. If a request carrying the
//     ambient cookie could opt out of the CSRF check merely by ALSO presenting a
//     header, then an attacker who can get any header set (or a stale token
//     lying in a client) re-opens the hole. Cookie present ⇒ ambient credential
//     ⇒ Origin must be proven.
//
// See getRealAuthUser: Bearer is already a first-class authentication path here,
// so this is not a new trust surface, only an explicit statement of which lane a
// caller is using.
func isCSRFSafe(r *http.Request) bool {
	if r.Method == "GET" || r.Method == "HEAD" || r.Method == "OPTIONS" {
		return true
	}
	// Origin first: it is present on cross-origin browser mutations and cannot
	// be spoofed by page script.
	if origin := r.Header.Get("Origin"); origin != "" {
		return isSameOriginAsHub(origin)
	}
	if referer := r.Header.Get("Referer"); referer != "" {
		return isSameOriginAsHub(referer)
	}
	// No origin information. The ONLY remaining way to be safe is to prove this
	// is not an ambient-credential browser request.
	return isNonBrowserAPIRequest(r)
}

// isNonBrowserAPIRequest reports whether a request authenticates purely with a
// bearer token and carries no ambient session cookie — the one shape that is
// structurally immune to CSRF. See isCSRFSafe for why both halves are required.
func isNonBrowserAPIRequest(r *http.Request) bool {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return false
	}
	// Any hub session cookie means an ambient credential is in play, and the
	// request must prove its origin like any other browser mutation. Checked by
	// presence, not by validity: an INVALID cookie still means a browser sent
	// one, and letting a bogus cookie value re-enable the bearer bypass would be
	// a trivially attacker-satisfiable condition.
	if c, err := r.Cookie("hive_hub_user"); err == nil && c.Value != "" {
		return false
	}
	return true
}

const (
	defaultHubPublicURL          = "https://hive.hivecommons.dev"
	defaultHubCanonicalHost      = "hive.hivecommons.dev"
	defaultHubSpokeDomain        = "hive.hivecommons.dev"
	defaultLegacyHubCookieDomain = ".kubestellar.io"
)

// hubPublicURL is the canonical public origin used to build absolute URLs.
func hubPublicURL() string {
	if v := strings.TrimSpace(os.Getenv("HIVE_HUB_PUBLIC_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return defaultHubPublicURL
}

// oauthRedirectURI is the single OAuth/OIDC callback registered on every
// provider's side. All providers share one callback path; the state parameter
// carries which provider to complete against.
func oauthRedirectURI() string {
	return hubPublicURL() + "/api/auth/callback"
}

// hubCanonicalHost is the ONE host that serves the hub's own dashboard and API.
// Every legitimate browser mutation against the hub is issued by a document
// loaded from this host — tenant spokes are separate origins that talk to the
// hub through their own proxy, never by scripting a cross-origin POST at it.
func hubCanonicalHost() string {
	u, err := url.Parse(hubPublicURL())
	if err != nil || u.Hostname() == "" {
		return defaultHubCanonicalHost
	}
	return strings.ToLower(u.Hostname())
}

// hubSpokeDomain is the shared parent domain the hosted tenants live under
// (<id>.hive.hivecommons.dev by default). It is a REDIRECT-trust boundary only
// — see isTrustedRedirectTarget — and deliberately NOT a CSRF or CORS boundary.
func hubSpokeDomain() string {
	if v := strings.TrimSpace(os.Getenv("HIVE_HUB_SPOKE_DOMAIN")); v != "" {
		return strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(v), "."), ".")
	}
	return defaultHubSpokeDomain
}

func hubDomainSuffix() string {
	return "." + hubSpokeDomain()
}

func legacyHubCookieDomain() string {
	v := strings.TrimSpace(os.Getenv("HIVE_HUB_LEGACY_COOKIE_DOMAIN"))
	if v == "" {
		return ""
	}
	return "." + strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(v), "."), ".")
}

// legacySessionCookieDomains lists the scopes whose stale hive_hub_user copy is
// expired next to the live one. When HIVE_HUB_SESSION_COOKIE_DOMAIN narrows the
// scope, the registrable-domain copy minted before the override is one of them:
// it is a separate jar entry that would otherwise keep reaching every service on
// that domain until it expired.
func legacySessionCookieDomains(liveDomain string) []string {
	var domains []string
	if liveDomain != "" && liveDomain != defaultLegacyHubCookieDomain {
		domains = append(domains, defaultLegacyHubCookieDomain)
	}
	if legacy := legacyHubCookieDomain(); legacy != "" && legacy != liveDomain && legacy != defaultLegacyHubCookieDomain {
		domains = append(domains, legacy)
	}
	if wide := "." + registrableSessionCookieDomain(hubCanonicalHost()); liveDomain != "" && wide != liveDomain && !slices.Contains(domains, wide) {
		domains = append(domains, wide)
	}
	return domains
}

// sessionCookieParentDomain is the registrable parent domain the hub session
// cookie is scoped to, so first-party sibling products on other subdomains of it
// (dibs) receive the cookie and can SSO against the hub via GET /api/saas/whoami.
// Derived from hubCanonicalHost (its parent domain) rather than spelled out so
// the two can never disagree.
//
// That derivation is also the sibling bridge's precondition: the hub and the
// sibling must share a REGISTRABLE DOMAIN, whichever one it is. Moving the hub
// across registrable domains — from the previous hub host to hive.hivecommons.dev —
// therefore signs users out of every sibling left behind on the old one, and no
// configuration rescues those siblings, because a browser ignores a Set-Cookie
// whose Domain does not cover the sending host (RFC 6265 5.3). The old sibling
// host has to REDIRECT to the new one; dual-serving both cannot work (#5925).
// Pinned by sibling_host_migration_test.go, explained in
// src/docs/hivecommons-migration.md.
//
// HIVE_HUB_SESSION_COOKIE_DOMAIN narrows the scope for an operator whose
// registrable domain also hosts services that must not receive the cookie. A
// sibling outside the narrowed scope is signed out, exactly as one on another
// registrable domain is.
func sessionCookieParentDomain() string {
	host := hubCanonicalHost()
	raw := os.Getenv("HIVE_HUB_SESSION_COOKIE_DOMAIN")
	domain, err := resolveSessionCookieParentDomain(raw, host)
	if err != nil {
		if _, logged := invalidSessionCookieDomainLogged.LoadOrStore(raw, true); !logged {
			slog.Error("HIVE_HUB_SESSION_COOKIE_DOMAIN ignored; scoping the hub session cookie to the hub host",
				"value", raw, "hub_host", host, "error", err)
		}
	} else if spoke := hubSpokeDomain(); strings.TrimSpace(raw) != "" && sessionCookieExcludesSpokes(domain, spoke) {
		key := domain + "|" + spoke
		if _, logged := spokeExclusionLogged.LoadOrStore(key, true); !logged {
			slog.Warn("HIVE_HUB_SESSION_COOKIE_DOMAIN excludes the spoke domain; hosted spokes will not receive the hub session cookie",
				"value", domain, "spoke_domain", spoke, "spoke_hosts", "<id>."+spoke,
				"fix", "set HIVE_HUB_SESSION_COOKIE_DOMAIN to "+spoke+" or a parent of it, or set HIVE_HUB_SPOKE_DOMAIN under "+domain)
		}
	}
	return domain
}

// spokeExclusionLogged keeps the spoke-exclusion warning to one log line per
// (override, spoke domain) pair instead of one per request.
var spokeExclusionLogged sync.Map

// sessionCookieExcludesSpokes reports whether a cookie scoped to override
// would not reach hosted spokes at <id>.spokeDomain. An empty override means
// the default scope, which is never checked here. Case and surrounding dots
// are ignored.
func sessionCookieExcludesSpokes(override, spokeDomain string) bool {
	trim := func(s string) string {
		return strings.Trim(strings.ToLower(strings.TrimSpace(s)), ".")
	}
	override, spokeDomain = trim(override), trim(spokeDomain)
	if override == "" || spokeDomain == "" {
		return false
	}
	return spokeDomain != override && !strings.HasSuffix(spokeDomain, "."+override)
}

// invalidSessionCookieDomainLogged keeps an invalid override to one log line
// per value instead of one per request.
var invalidSessionCookieDomainLogged sync.Map

// resolveSessionCookieParentDomain returns the session cookie scope for the hub
// host. An empty or blank raw keeps the registrable-domain default. Any other
// value must name host or a parent of it no wider than the registrable domain.
// An invalid value returns host with an error: the cookie fails narrow, never
// back to the wide default and never to the unchecked value.
func resolveSessionCookieParentDomain(raw, host string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return registrableSessionCookieDomain(host), nil
	}
	v = strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(v), "."), ".")
	registrable, err := publicsuffix.EffectiveTLDPlusOne(host)
	switch {
	case err != nil:
		return host, fmt.Errorf("hub host %q has no registrable domain: %w", host, err)
	case v != host && !strings.HasSuffix(host, "."+v):
		return host, fmt.Errorf("%q does not cover the hub host", v)
	case v != registrable && !strings.HasSuffix(v, "."+registrable):
		return host, fmt.Errorf("%q is wider than the registrable domain %q", v, registrable)
	}
	if suffix, _ := publicsuffix.PublicSuffix(v); suffix == v {
		return host, fmt.Errorf("%q is a public suffix", v)
	}
	return v, nil
}

// registrableSessionCookieDomain is the default scope: the registrable domain of
// host, or its parent when it has none.
func registrableSessionCookieDomain(host string) string {
	if parent, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return parent
	}
	if _, parent, ok := strings.Cut(host, "."); ok {
		return parent
	}
	return host
}

// sessionCookieDomain returns the Domain attribute the hub session cookie
// (hive_hub_user) must carry for a request served on host, or "" for a
// host-only cookie.
//
// Production (any host under the hub's own registrable domain, including the
// hub itself) gets Domain=.<that domain> — .kubestellar.io by default, or
// .hivecommons.dev once HIVE_HUB_PUBLIC_URL moves the hub there, or the
// narrower scope HIVE_HUB_SESSION_COOKIE_DOMAIN names — so that BOTH
// consumers of the cookie receive it:
//   - every hosted spoke's Node proxy on <id>.hive.<domain>, which independently
//     verifies it for the tenant dashboard and terminal (the original reason the
//     cookie carried a hub-domain scope); and
//   - sibling first-party products such as dibs, which read it and call back to
//     /api/saas/whoami (#4171) — but ONLY while the sibling lives under the same
//     registrable domain (#5925; see sessionCookieParentDomain).
//
// Every other host — localhost, 127.0.0.1, and any host outside that domain,
// which includes a sibling stranded on the PREVIOUS registrable domain — gets a
// host-only cookie: a browser rejects a Set-Cookie whose Domain does not cover
// the request host, so widening there would emit a cookie no browser stores and
// would break local login outright.
func sessionCookieDomain(host string) string {
	h := host
	if hp, _, err := net.SplitHostPort(host); err == nil {
		h = hp
	}
	parent := sessionCookieParentDomain()
	if h == parent || strings.HasSuffix(h, "."+parent) {
		return "." + parent
	}
	return ""
}

// sessionCookieReaches reports whether the hub session cookie minted for a
// request served on hubHost is sent by the browser to target. Only a path
// ("/dashboard") stays on the hub; a protocol-relative "//host/..." is another
// origin to the browser, so it is judged by its host like an absolute URL —
// loginRedirectTarget keeps "//localhost..." (isTrustedRedirectTarget trusts
// localhost), and a production cookie never reaches localhost.
func sessionCookieReaches(hubHost, target string) bool {
	if strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//") {
		return true
	}
	host, ok := originHost(target)
	if !ok || host == "" {
		return false
	}
	if hp, _, err := net.SplitHostPort(hubHost); err == nil {
		hubHost = hp
	}
	hubHost = strings.ToLower(hubHost)
	return cookieDomainMatches(sessionCookieDomain(hubHost), hubHost, strings.ToLower(host))
}

// cookieDomainMatches reports whether a browser holding a cookie that was set
// on setHost with Domain=cookieDomain sends it to host: RFC 6265 §5.1.3
// domain-matching. An empty cookieDomain is a host-only cookie, which reaches
// only the exact host that set it. Ports do not scope cookies, so callers pass
// bare hostnames.
func cookieDomainMatches(cookieDomain, setHost, host string) bool {
	if cookieDomain == "" {
		return host == setHost
	}
	d := strings.TrimPrefix(cookieDomain, ".")
	return host == d || strings.HasSuffix(host, "."+d)
}

// hubSessionCookieValues returns every hive_hub_user value on the request, in
// jar order. During the .kubestellar.io domain-widening rollout (#4171) a
// browser may briefly hold TWO copies of the cookie — the legacy
// old hub-domain-scoped one and the new parent-scoped one — and it sends
// both under the same name. Callers must try each candidate rather than
// trusting whichever copy the jar happens to order first, or a stale legacy
// cookie would shadow a fresh session (and vice versa) until re-login.
func hubSessionCookieValues(r *http.Request) []string {
	var vals []string
	for _, c := range r.Cookies() {
		if c.Name == "hive_hub_user" && c.Value != "" {
			vals = append(vals, c.Value)
		}
	}
	return vals
}

// isSameOriginAsHub reports whether raw names the hub's own origin, i.e. the
// only origin permitted to drive a state-changing request or to receive a
// credentialed CORS response.
//
// SECURITY (audit F4): this used to be isTrustedOrigin, which accepted EVERY
// suffix match of .hive.hivecommons.dev. Because the hub session cookie is
// scoped Domain=.hive.hivecommons.dev, the browser attaches it to requests
// issued from any sibling tenant — so a hostile hive operator, serving script
// from their own <id>.hive.hivecommons.dev dashboard, could POST at the hub with
// the victim admin's ambient cookie and have the CSRF gate wave it through. The
// audit demonstrated exactly this by flipping another tenant's visibility from
// a sibling Origin. Suffix-matching a domain whose subdomains are handed out to
// untrusted third parties is not an origin check at all.
//
// localhost/127.0.0.1 stay trusted for local development, where the hub is
// served from those hosts and there is no multi-tenant sibling to speak of.
func isSameOriginAsHub(raw string) bool {
	host, ok := originHost(raw)
	if !ok {
		return false
	}
	return host == hubCanonicalHost() || host == "localhost" || host == "127.0.0.1"
}

// isTrustedRedirectTarget reports whether raw is a URL the hub may bounce a
// browser BACK to after login.
//
// This one MUST keep accepting sibling tenants, and that is not an oversight:
// every hosted hive's ingress carries
//
//	auth-signin: https://hive.hivecommons.dev/login?redirect=$scheme://$http_host$request_uri
//
// (see saas_provision.go), so the ordinary "open my hive" flow arrives at the
// hub with redirect=https://<id>.hive.hivecommons.dev/... and must be allowed to
// return there. Narrowing this to the exact hub origin would break sign-in for
// all hosted tenants.
//
// Sending a browser to a sibling is a far weaker capability than accepting a
// mutation FROM one: the tenant already controls that host and can navigate the
// user there unaided. The dangerous half — trusting a sibling to author a
// request — is what isSameOriginAsHub now refuses.
func isTrustedRedirectTarget(raw string) bool {
	host, ok := originHost(raw)
	if !ok {
		return false
	}
	return host == hubCanonicalHost() ||
		strings.HasSuffix(host, hubDomainSuffix()) ||
		host == "localhost" ||
		host == "127.0.0.1"
}

// originHost extracts the hostname from raw, rejecting values that do not parse.
// Shared by both trust predicates so they can never disagree about how a URL is
// decomposed.
func originHost(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	return u.Hostname(), true
}

// getRealAuthUser resolves the REAL authenticated user from the signed session
// cookie or a Bearer token, with NO impersonation applied. This is the identity
// the admin actually logged in as. Impersonation is layered on top of this by
// resolveIdentity — never inside it — so the write-block and the admin gate can
// always reason about who is really driving the request.
func (s *HubServer) getRealAuthUser(r *http.Request) string {
	// Every hive_hub_user copy is tried, not just the first (see
	// hubSessionCookieValues — the domain-widening rollout can leave two).
	for _, value := range hubSessionCookieValues(r) {
		// The cookie value is only trusted when its HMAC signature verifies
		// against the hub secret. A legacy unsigned cookie or a forged value
		// fails here and is treated as logged out, so the user re-authenticates
		// through the normal login flow (which re-mints a signed cookie).
		// N2: accept v2 (Ed25519) or, during rollout only, the legacy HMAC format.
		// F10: verifyHubUserCookie additionally enforces a v3 cookie's SIGNED
		// expiry and its revocation state, which MaxAge alone never did.
		if username, ok := s.verifyHubUserCookie(value); ok {
			if loadSaaSUser(username) != nil {
				return username
			}
		}
	}

	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") {
		token := strings.TrimPrefix(auth, "Bearer ")
		if username := s.validateGitHubToken(token); username != "" {
			return username
		}
	}

	return ""
}

// resolveIdentity is the single decision point for admin "View as user"
// impersonation. It returns the EFFECTIVE identity every per-user view should
// render as, the REAL admin login driving the request, and whether an
// impersonation grant is currently active.
//
// Impersonation is honored ONLY when every one of these holds (fail closed on
// any miss — the request is then simply the real user, not impersonating):
//
//   - a hive_hub_impersonate cookie is present AND its HMAC verifies AND it has
//     not expired (verifyImpersonateCookieValue);
//   - the grant's Admin field equals the REAL signed session user;
//   - that real user is a hub admin (isHubAdmin — only an admin may impersonate
//     — a stolen cookie replayed on a non-admin session is ignored);
//   - the target resolves to a real registered user on disk.
//
// The effective identity switches to the target ONLY for GET/HEAD requests.
// For any mutating method the effective identity stays the admin so no write is
// ever attributed to the target; the write itself is separately refused 403 by
// requireAuth/requireAdmin. This split means impersonation can never elevate:
// the target is always a normal user, and writes never run under it.
func (s *HubServer) resolveIdentity(r *http.Request) (effective, realUser string, impersonating bool) {
	realUser = s.getRealAuthUser(r)
	if realUser == "" || !isHubAdmin(realUser) {
		return realUser, realUser, false
	}
	cookie, err := r.Cookie(impersonateCookieName)
	if err != nil || cookie.Value == "" {
		return realUser, realUser, false
	}
	grant, _, ok := verifyImpersonateCookieValueWithGenerations(s.currentGenerations(), cookie.Value, time.Now())
	if !ok {
		return realUser, realUser, false
	}
	// The cookie must name THIS real admin as its actor. Anything else — a
	// cookie minted for a different admin, or one lifted onto the wrong
	// session — is ignored rather than trusted.
	if grant.Admin != realUser {
		return realUser, realUser, false
	}
	if loadSaaSUser(grant.Target) == nil {
		return realUser, realUser, false
	}
	// A valid, active grant exists. Report impersonating=true regardless of
	// method (so writes can be blocked), but only SWITCH the effective identity
	// for read requests.
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return grant.Target, realUser, true
	}
	return realUser, realUser, true
}

// getAuthUser returns the EFFECTIVE identity for the request: the impersonated
// target on a GET/HEAD while a valid admin grant is active, otherwise the real
// authenticated user. Every per-user handler calls this, so making it
// impersonation-aware is what renders all per-user views as the target with no
// per-handler change.
func (s *HubServer) getAuthUser(r *http.Request) string {
	effective, _, _ := s.resolveIdentity(r)
	return effective
}

var (
	ghTokenCacheMu sync.RWMutex
	ghTokenCache   = map[string]ghTokenCacheEntry{}
)

const (
	ghTokenCacheMaxEntries = 10_000
	ghTokenCacheTTL        = 5 * time.Minute
	// ghTokenNegativeTTL bounds how long a rejected bearer token (401/403,
	// including a rate-limited one) is remembered without re-probing
	// GET /user. Without it every request carrying a dead or exhausted token
	// re-hit GitHub, charging the token owner's own core quota while it was
	// already at zero and stretching the outage.
	ghTokenNegativeTTL = 60 * time.Second
	// ghTokenNegativeMaxTTL caps how far a 403's X-RateLimit-Reset may push
	// the negative entry so a skewed clock cannot lock a user out for long.
	ghTokenNegativeMaxTTL  = 15 * time.Minute
	ghTokenValidateTimeout = 10 * time.Second
	ghTokenValidateCaller  = "agent:hub-bearer-validate"
)

type ghTokenCacheEntry struct {
	username  string
	expiresAt time.Time
}

// cacheGHToken bounds both positive and negative entries. At capacity, expired
// entries are reclaimed; if all entries are live, new tokens are not cached.
func cacheGHToken(token string, entry ghTokenCacheEntry) {
	ghTokenCacheMu.Lock()
	defer ghTokenCacheMu.Unlock()

	if len(ghTokenCache) >= ghTokenCacheMaxEntries {
		now := time.Now()
		for key, cached := range ghTokenCache {
			if !now.Before(cached.expiresAt) {
				delete(ghTokenCache, key)
			}
		}
		if len(ghTokenCache) >= ghTokenCacheMaxEntries {
			if _, exists := ghTokenCache[token]; !exists {
				return
			}
		}
	}
	ghTokenCache[token] = entry
}

// ghTokenValidateHTTPClient probes GET /user for bearer validation. It is a
// plain client on purpose: the probe carries the CALLER's token, and routing
// it through pkg/github's shared transport chain would let one exhausted user
// bucket push the hub's own App traffic into rate-limit caution. The probe is
// still recorded in REST accounting (see validateGitHubToken).
func ghTokenValidateHTTPClient() *http.Client {
	return &http.Client{Timeout: ghTokenValidateTimeout}
}

// ghTokenNegativeExpiry picks the expiry of a negative cache entry for a
// rejected probe: the default short TTL, extended up to ghTokenNegativeMaxTTL
// when GitHub says the token is rate-limited until X-RateLimit-Reset.
func ghTokenNegativeExpiry(status int, hdr http.Header, now time.Time) time.Time {
	exp := now.Add(ghTokenNegativeTTL)
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return exp
	}
	if hdr.Get("X-RateLimit-Remaining") != "0" {
		return exp
	}
	reset, err := strconv.ParseInt(strings.TrimSpace(hdr.Get("X-RateLimit-Reset")), 10, 64)
	if err != nil {
		return exp
	}
	until := time.Unix(reset, 0)
	if until.After(now.Add(ghTokenNegativeMaxTTL)) {
		until = now.Add(ghTokenNegativeMaxTTL)
	}
	if until.After(exp) {
		exp = until
	}
	return exp
}

func (s *HubServer) validateGitHubToken(token string) string {
	if token == "" {
		return ""
	}

	ghTokenCacheMu.RLock()
	if entry, ok := ghTokenCache[token]; ok && time.Now().Before(entry.expiresAt) {
		ghTokenCacheMu.RUnlock()
		return entry.username
	}
	ghTokenCacheMu.RUnlock()

	client := ghTokenValidateHTTPClient()
	// Hub always validates tokens against github.com (the hub is a SaaS service).
	req, err := http.NewRequest(http.MethodGet, defaultGHUserURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	// Attributed under the pass-through ("agent:") caller prefix: visible in
	// /api/gh-rate-limits, but the caller's rate-limit headers never overwrite
	// the hub's own core-bucket snapshot.
	hgithub.RecordRESTRequest(ghTokenValidateCaller, req.Method, req.URL.Path, resp.StatusCode, resp.Header)
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
			cacheGHToken(token, ghTokenCacheEntry{expiresAt: ghTokenNegativeExpiry(resp.StatusCode, resp.Header, time.Now())})
		}
		return ""
	}
	var user struct {
		Login string `json:"login"`
	}
	if json.NewDecoder(resp.Body).Decode(&user) != nil {
		return ""
	}

	cacheGHToken(token, ghTokenCacheEntry{username: user.Login, expiresAt: time.Now().Add(ghTokenCacheTTL)})

	return user.Login
}

func (s *HubServer) handleUserToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		HiveID   string `json:"hive_id"`
		Username string `json:"username"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.HiveID == "" || body.Username == "" {
		http.Error(w, `{"error":"hive_id and username required"}`, http.StatusBadRequest)
		return
	}

	requester := s.getAuthUser(r)
	if requester != body.Username && !isHubAdmin(requester) {
		http.Error(w, `{"error":"can only retrieve your own token"}`, http.StatusForbidden)
		return
	}

	user := loadSaaSUser(body.Username)
	if user == nil {
		writeJSONError(w, http.StatusNotFound, "user not found")
		return
	}

	if _, ok := user.Hives[body.HiveID]; !ok {
		http.Error(w, `{"error":"user has no access to this hive"}`, http.StatusForbidden)
		return
	}

	if user.EncryptedToken == "" {
		http.Error(w, `{"error":"no token stored for this user"}`, http.StatusNotFound)
		return
	}

	token, err := decryptToken(user.EncryptedToken)
	if err != nil {
		s.logger.Warn("failed to decrypt user token", "user", body.Username, "error", err)
		http.Error(w, `{"error":"token decryption failed"}`, http.StatusInternalServerError)
		return
	}

	s.logger.Info("audit: user token issued", "user", body.Username, "hive", body.HiveID)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
}

var publicExactPaths = map[string]struct{}{
	knowledgeExportPath:        {},
	publicKnowledgeMCPPath:     {},
	"/api/gh-user-auth/status": {},
	"/api/style":               {},
	"/api/theme.css":           {},
	"/api/themes":              {},
	"/auth/return":             {},
	"/components.css":          {},
	// A hosted spoke's robots.txt (Disallow: /, see dashboard.noIndex) must
	// reach the spoke unauthenticated; behind the auth-signin redirect a
	// crawler would only ever see the hub's /login instead.
	"/robots.txt": {},
	// The operator branding stylesheet and the PWA manifest are subresources
	// the browser fetches alongside (or before it can authenticate for) the
	// page. Both are presentation-only public metadata on the spoke
	// (dashboard.isPublicPath admits them, and the spoke's own guards read
	// the branding file), so waving them past the gate opens nothing: behind
	// it, the fetch became an auth-signin 302 to this hub's /login — a
	// cross-origin URL the spoke's CSP (default-src 'self', no manifest-src)
	// blocks, which silently broke both on every hosted hive.
	"/branding/custom.css":  {},
	"/manifest.webmanifest": {},
	// A hosted spoke's forgejo.integration key list (#19996). Forgejo
	// fetches both with no credential and follows no redirect. The spoke
	// answers 404 unless forgejo.integration.serve_key_list is on, and then
	// serves public keys only.
	forgejoDiscoveryPath:           {},
	forgejoKeyListPath:             {},
	ssoHandoffPath:                 {},
	"/tokens.css":                  {},
	spokeWidgetSummaryPath:         {},
	spokeWidgetSkinPath:            {},
	spokeWidgetPanelActivity:       {},
	spokeWidgetPanelCost:           {},
	spokeWidgetPanelGovernor:       {},
	spokeWidgetPanelContributors:   {},
	spokeWidgetPanelCustomers:      {},
	spokeWidgetPanelActivityDetail: {},
	// The per-widget source endpoint an installed Übersicht widget polls to
	// update itself. It is a prefix (/api/widget/source/<name>), so it lives
	// in publicTreePaths below rather than this exact-path set.
	// The desktop companion's settings route (#18596); see
	// spokeCompanionMeetingsPath.
	spokeCompanionInfoPath: {},
	spokeWebhookRelayPath:  {},
	// The hive-mx mail relay targets (#18395, mail_relay.go). Like the
	// webhook receiver, each spoke handler fails closed without a valid
	// hub relay signature.
	wire.SpokeInvitesPath: {},
	wire.SpokeFilesPath:   {},
	wire.SpokeProofPath:   {},
	// Large mail-in files arrive in signed pieces (#18564).
	wire.SpokeFilesChunkPath: {},
	// What hive-mx refused for the hive and why (#18699).
	wire.SpokeReportPath: {},
}

// forgejoDiscoveryPath and forgejoKeyListPath are the spoke's served
// forgejo.integration key list (dashboard forgejo_key_list.go); they are
// "/" + forgejwt.DiscoveryPath and "/" + forgejwt.KeyListPath, which a test
// pins.
const (
	forgejoDiscoveryPath = "/.well-known/openid-configuration"
	forgejoKeyListPath   = "/jwks.json"
)

// taskWorkflowHooksPath is the spoke's task workflow run-trigger tree
// (hivecommons/hive#20642). An external scheduler holds no hub session, so
// the gated Ingress must let it through; the spoke does the real
// authentication on this tree (a scoped, revocable run-trigger token,
// dashboard api_task_workflows.go), answers 404 while task workflows or
// tokens are off, and audits every use. The same class of exemption as
// knowledgeExportPath.
const taskWorkflowHooksPath = "/api/task-workflows/hooks"

// taskWorkflowHookPathRe matches only the two hook routes under
// taskWorkflowHooksPath (start a run, read a run), not the whole tree, so
// no other route can be reached without a hub session through it.
var taskWorkflowHookPathRe = regexp.MustCompile("^" + regexp.QuoteMeta(taskWorkflowHooksPath) + `/[a-z0-9][a-z0-9-]{0,62}/runs(/[A-Za-z0-9-]{1,64})?$`)

var publicTreePaths = []string{"/api/contribute", "/api/leaderboard", "/contribute", "/leaderboard", "/snapshot", spokeCompanionMeetingsPath, spokeWidgetSourcePath}

var publicStaticAssetPrefixes = []string{"/static/infra/", "/static/integrations/"}

var publicStaticAssetExtensions = map[string]struct{}{
	".ico":  {},
	".jpeg": {},
	".jpg":  {},
	".png":  {},
	".svg":  {},
	".webp": {},
}

func isSaaSPublicPath(originalURI string) bool {
	path := originalURI
	if u, err := url.Parse(originalURI); err == nil && u.Path != "" {
		path = u.Path
	} else if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	if _, ok := publicExactPaths[path]; ok {
		return true
	}
	for _, p := range publicTreePaths {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	// The hook routes match only as written: an escaped form (%2F) would
	// decode to a hook path but route elsewhere on the spoke.
	if u, err := url.Parse(originalURI); err == nil && u.RawPath == "" && taskWorkflowHookPathRe.MatchString(u.Path) {
		return true
	}
	for _, p := range publicStaticAssetPrefixes {
		if strings.HasPrefix(path, p) {
			if _, ok := publicStaticAssetExtensions[strings.ToLower(filepath.Ext(path))]; ok {
				return true
			}
		}
	}
	return false
}

// knowledgeExportPath is the spoke endpoint a containerised contributor
// fetches its agent.md from (bin/contributor-agent.sh). It MUST bypass the
// hub's nginx auth_request gate, for the same reason /api/contribute does
// (#8294): the container has no browser session, so the gated Ingress turned
// the fetch into an auth-signin 302 to the hub login page and the contributor
// ran with no hive knowledge at all - silently, on every hosted hive.
//
// This does NOT open the knowledge base to anonymous callers. The spoke does
// the real authentication on this one path: dashboard.isPublicPath does not
// list it, a hosted spoke always has DASHBOARD_AUTH_TOKEN set, and the
// authenticate middleware (server.go) admits the request only with a hub
// session, the shared token, or a non-revoked contributor registration token
// (#2438) - anything else is a 401. handleKnowledgeExport re-checks the same
// rule (allowKnowledgeExport) before writing a byte. Waving the path through
// here simply lets that check run at all. It is the same class of fix as
// #4050 (/api/v1) and #7453 (/api/contribute/me).
const knowledgeExportPath = "/api/knowledge/export"

// spokeWidgetSummaryPath is the spoke's read-only phone-widget endpoint
// (#12147). The iPhone widget calls it with no browser session, so the hub's
// nginx auth_request gate must wave it through, exactly like
// knowledgeExportPath. This does NOT open it to anonymous callers: the spoke
// admits the request only with a hub session, the shared token, or the
// owner-minted widget token (sent in X-Hive-Widget-Token, never in
// Authorization, so the hub never forwards it to GitHub); anything else is a
// 401.
const spokeWidgetSummaryPath = "/api/widget/summary"

// spokeWidgetSkinPath and the focused widget panel paths are the newer
// read-only widget surfaces (RFC #22969 S-51 and the focused Übersicht
// widgets). Like the summary they authenticate with the owner-minted
// X-Hive-Widget-Token, never a browser session, so the hub's auth_request
// gate must wave them through; the spoke admits them only with a hub
// session, the shared token, or the widget token. Without these entries a
// hosted hive's widget got the same auth-signin 302 as the webhook relay
// before #13231: the token never reached the spoke.
const (
	spokeWidgetSkinPath            = "/api/widget/skin"
	spokeWidgetPanelActivity       = "/api/widget/activity"
	spokeWidgetPanelCost           = "/api/widget/cost"
	spokeWidgetPanelGovernor       = "/api/widget/governor"
	spokeWidgetPanelContributors   = "/api/widget/contributors"
	spokeWidgetPanelCustomers      = "/api/widget/customers"
	spokeWidgetPanelActivityDetail = "/api/widget/activity-detail"
	// spokeWidgetSourcePath is the per-widget source tree an installed
	// Übersicht widget fetches its own latest file from (GET
	// /api/widget/source/<name>). It is the one widget read surface with a
	// path segment, so it is matched as a tree. The spoke admits it only with
	// the owner-minted widget token and only for a name in the shipped
	// allowlist (dashboard widgetReadPathAllowed), so the hub's wave-through
	// does not open any other path or name.
	spokeWidgetSourcePath = "/api/widget/source"
)

// spokeCompanionInfoPath and spokeCompanionMeetingsPath are the spoke's
// desktop companion routes (#18596). The companion app has no browser
// session, so the hub's nginx auth_request gate must wave them through,
// exactly like spokeWidgetSummaryPath. This does NOT open them to anonymous
// callers: the spoke admits these paths only with a hub session, the shared
// token, or a per-user companion token (X-Hive-Companion-Token, never
// Authorization, so the hub never forwards it to GitHub) whose user still
// has read-write or owner access; anything else is a 401. The token page
// (/companion/token) stays behind the hub gate.
const (
	spokeCompanionInfoPath     = "/api/companion/info"
	spokeCompanionMeetingsPath = "/api/companion/meetings"
)

// spokeWebhookRelayPath is the spoke's GitHub App webhook receiver, the path
// the hub POSTs every relayed delivery to (relayWebhookToSpoke in webhook.go,
// #11177 / #13165). The relay carries no hub session, so without this entry
// the hosted Ingress's auth_request gate answered every delivery with an
// auth-signin 302 to the hub login page and the spoke process never saw a
// single event (#13231): webhooks.healthy=false, events_1h=0 on every hosted
// hive while the hub relayed hundreds of events an hour. Same failure mode
// as knowledgeExportPath, same fix.
//
// This does NOT open the spoke to unsigned callers. The spoke's
// handleGitHubWebhook (pkg/dashboard/api_github_webhook.go:51-58) fails
// closed with a 503 when GITHUB_WEBHOOK_SECRET is unset and verifies the
// X-Hub-Signature-256 HMAC over the raw body before touching anything;
// anything unsigned or mis-signed is a 401. Waving the path through here
// merely lets that check run at all. webhook.go's relay target is this same
// constant so the two cannot drift.
const spokeWebhookRelayPath = "/api/webhook/github"

// publicKnowledgeMCPPath is the spoke's owner-switched, read-only MCP
// knowledge endpoint (#10615). External agents (Goose, Claude, Copilot) reach
// it with no browser session, so the hub's nginx auth_request gate must wave
// it through for the same reason as knowledgeExportPath. This does NOT open
// anything by itself: the spoke's handlePublicKnowledgeMCP 404s unless the
// owner set HIVE_PUBLIC_KNOWLEDGE, and the endpoint serves only
// search/get/export — there is no write method on that surface.
const publicKnowledgeMCPPath = "/mcp/knowledge"

// ssoHandoffPath is the spoke's SSO handoff endpoint. It MUST bypass the hub's
// nginx auth_request gate.
//
// Why: the auth-check subrequest authorizes a user against THIS hive's grant
// list (user.Hives[hiveID]). The whole point of the handoff is to admit a user
// who is authenticated on the hub but has no hub-side grant row for the hive —
// the spoke's own authorized_users allowlist is the authority. Gating /sso on
// the hub check therefore 401s exactly the requests the handoff exists to
// serve, and nginx turns that 401 into an auth-signin redirect back to the hub
// login, which (the user already having a valid hub cookie) immediately
// redirects to /sso again — an infinite bounce the browser eventually aborts.
//
// This does NOT weaken authentication: the signed, hive-scoped, short-lived
// HMAC token in the query IS the credential, and dashboard.handleSSO verifies
// it against HIVE_HUB_SECRET plus the spoke's own allowlist before minting any
// session. It is the same reasoning that already makes /sso a public path on
// the spoke half (see dashboard.isPublicPath).
const ssoHandoffPath = "/sso"

// proxyAuthHeader is the response header the hub sets on a successful
// auth-check subrequest to PROVE to the spoke that the request was
// authenticated by the hub's nginx auth-proxy (not spoofed by a client that
// merely supplied X-Hive-User/X-Hive-Role directly). nginx is configured to
// copy this header onto the upstream request via the auth-response-headers
// annotation (see saas_provision.go). Its value is the spoke's own dashboard
// token, so the spoke can constant-time-compare it against its authToken.
//
// CONTRACT (spoke half, separate v3 PR must verify EXACTLY this):
//   - Header name: "X-Hive-Proxy-Auth"
//   - Value: the hive's dashboard token — the raw value stored in the spoke's
//     "hive-secrets" k8s secret under key "dashboard-token", i.e. the same
//     string the spoke reads from DASHBOARD_AUTH_TOKEN into its authToken.
//   - Set ONLY when the hub has resolved a real hub session for the caller:
//     the authenticated success path, and (#7453) a public path served to a
//     signed-in caller. NEVER on an anonymous public-path 200, an
//     unfurl-bot 200, an unauthenticated 401, or a no-access 403.
const proxyAuthHeader = "X-Hive-Proxy-Auth"

// publicPathGuestRole is the X-Hive-Role forwarded on a PUBLIC path for a
// signed-in hub user who holds no grant on this hive. The spoke's
// public-path identity gate (trustProxyIdentity) accepts identity only when
// both X-Hive-User and X-Hive-Role are present, and its public handlers hand
// extra capability only to owner / read-write — "read" grants nothing beyond
// what an anonymous visitor already gets; it just lets /api/contribute/me say
// whose contribution it is showing. A non-public path never sees it: a
// grant-less user is still refused there (403 below).
const publicPathGuestRole = "read"

// spokeProxyAuthCacheTTL bounds how long a hive's dashboard token is memoized
// so the per-request auth-check subrequest avoids a kubectl exec on every call
// while still picking up a re-provisioned token within a bounded window.
const spokeProxyAuthCacheTTL = 5 * time.Minute

// spokeProxyAuthStaleGrace is how long past its expiry a cached token is still
// served when the refresh fails (kubectl slow, hung or pool-starved), so a
// transient kubectl problem does not fail every signed-in request.
const spokeProxyAuthStaleGrace = 30 * time.Minute

// spokeProxyAuthEntry is a cached dashboard token with its expiry.
type spokeProxyAuthEntry struct {
	token   string
	expires time.Time
	// graceUntil is the last moment the token may still be served when
	// refreshes keep failing. Zero means no grace (test fixtures).
	graceUntil time.Time
}

// spokeProxyAuthRetryBackoff is how long a failed refresh is not retried while
// the stale token is being served, so a hung kubectl costs one timeout per
// window rather than one per request.
const spokeProxyAuthRetryBackoff = 15 * time.Second

// spokeProxyAuthLoad is one in-flight read of a hive's dashboard token. Every
// caller that needs the token while the read runs waits on done and shares
// token, so a hive costs one kubectl exec per refresh however many requests
// arrive at once (hivecommons/hive#28839).
type spokeProxyAuthLoad struct {
	done  chan struct{}
	token string
}

// spokeProxyAuthToken returns the given hive's dashboard token — the shared
// secret the spoke holds as its authToken (DASHBOARD_AUTH_TOKEN / the
// "dashboard-token" key of the "hive-secrets" k8s secret). It memoizes the
// value for spokeProxyAuthCacheTTL; once that has passed, the caller waits for
// one fresh read (shared with every concurrent caller). Returns "" if the
// token cannot be resolved (e.g. the hive isn't in the registry or its cluster
// is unreachable); callers must then omit the proof header rather than send an
// empty one.
//
// The auth-check subrequest does not wait: it uses spokeProxyAuthTokenForCheck.
func (s *HubServer) spokeProxyAuthToken(hiveID string) string {
	return s.spokeProxyAuthTokenWith(hiveID, false)
}

// spokeProxyAuthTokenForCheck is spokeProxyAuthToken for the auth-check
// subrequest nginx runs in front of EVERY hub-proxied dashboard request
// (hivecommons/hive#28839). Once the memoized token has expired it still
// answers at once with the last good token, inside spokeProxyAuthStaleGrace,
// and refreshes it in the background. The read used to run on the request:
// every 5 minutes each hive's next requests each started their own kubectl
// exec and waited for it — up to spokeAuthTokenLoadTimeout, longer when the
// per-cluster kubectl pool was full — so every dashboard request, cheap or
// heavy, stalled for seconds together while the spoke's own handlers took
// milliseconds. A concurrent board load started a dozen execs for one hive and
// filled the cluster's pool for every other hive too.
//
// Serving the last good token for a few seconds more changes nothing the
// spoke trusts: it is the same proof the hub sent a moment earlier, and a
// rotated token is picked up as soon as the background read returns.
func (s *HubServer) spokeProxyAuthTokenForCheck(hiveID string) string {
	return s.spokeProxyAuthTokenWith(hiveID, true)
}

func (s *HubServer) spokeProxyAuthTokenWith(hiveID string, staleOK bool) string {
	now := time.Now()

	s.spokeProxyAuthMu.Lock()
	cached, hadEntry := s.spokeProxyAuthCache[hiveID]
	if hadEntry && now.Before(cached.expires) {
		s.spokeProxyAuthMu.Unlock()
		return cached.token
	}
	load, leader := s.spokeProxyAuthLoadLocked(hiveID)
	if staleOK && hadEntry && cached.token != "" && now.Before(cached.graceUntil) {
		s.spokeProxyAuthMu.Unlock()
		if leader {
			go s.runSpokeProxyAuthLoad(hiveID, load)
		}
		return cached.token
	}
	s.spokeProxyAuthMu.Unlock()

	if leader {
		s.runSpokeProxyAuthLoad(hiveID, load)
	} else {
		<-load.done
	}
	return load.token
}

// spokeProxyAuthLoadLocked returns the hive's in-flight token read, starting a
// new one (leader true: the caller must run it) when none is running. Caller
// holds spokeProxyAuthMu.
func (s *HubServer) spokeProxyAuthLoadLocked(hiveID string) (*spokeProxyAuthLoad, bool) {
	if load, ok := s.spokeProxyAuthLoads[hiveID]; ok {
		return load, false
	}
	if s.spokeProxyAuthLoads == nil {
		s.spokeProxyAuthLoads = make(map[string]*spokeProxyAuthLoad)
	}
	load := &spokeProxyAuthLoad{done: make(chan struct{})}
	s.spokeProxyAuthLoads[hiveID] = load
	return load, true
}

// runSpokeProxyAuthLoad reads the hive's token once, updates the cache and
// releases every caller waiting on load.
func (s *HubServer) runSpokeProxyAuthLoad(hiveID string, load *spokeProxyAuthLoad) {
	defer func() {
		s.spokeProxyAuthMu.Lock()
		if s.spokeProxyAuthLoads[hiveID] == load {
			delete(s.spokeProxyAuthLoads, hiveID)
		}
		s.spokeProxyAuthMu.Unlock()
		close(load.done)
	}()
	load.token = s.refreshSpokeProxyAuthToken(hiveID)
}

// refreshSpokeProxyAuthToken reads the hive's token from its cluster and
// memoizes it. When the read fails it keeps serving the last good token for a
// bounded grace, retried no sooner than spokeProxyAuthRetryBackoff.
func (s *HubServer) refreshSpokeProxyAuthToken(hiveID string) string {
	// Resolve the registry entry (ID + ClusterID) that loadSpokeAuthToken needs.
	var hive *RegistryEntry
	s.mu.RLock()
	for i := range s.registry.Hives {
		if s.registry.Hives[i].ID == hiveID {
			h := s.registry.Hives[i]
			hive = &h
			break
		}
	}
	s.mu.RUnlock()
	if hive == nil {
		return ""
	}

	token := s.loadSpokeAuthToken(hive)
	now := time.Now()

	s.spokeProxyAuthMu.Lock()
	defer s.spokeProxyAuthMu.Unlock()
	if token == "" {
		// Refresh failed: keep serving the last good token for a bounded grace.
		stale, hadEntry := s.spokeProxyAuthCache[hiveID]
		if hadEntry && stale.token != "" && now.Before(stale.graceUntil) {
			s.logger.Warn("spoke auth token refresh failed; serving last good token", "hive", hiveID)
			stale.expires = now.Add(spokeProxyAuthRetryBackoff)
			s.spokeProxyAuthCache[hiveID] = stale
			return stale.token
		}
		return ""
	}
	s.spokeProxyAuthCache[hiveID] = spokeProxyAuthEntry{
		token: token, expires: now.Add(spokeProxyAuthCacheTTL),
		graceUntil: now.Add(spokeProxyAuthCacheTTL + spokeProxyAuthStaleGrace),
	}
	return token
}

// handleSaaSWhoami resolves the hub session for a sibling first-party product
// (#4171). Dibs (dibs.kubestellar.io) has no login of its own: it forwards the
// browser's hive_hub_user cookie here server-to-server and expects
//
//	200 {"username","display_name","email","avatar_url"}
//
// for a valid session, or 401 JSON otherwise.
//
// username is the STABLE identity key: the bare GitHub login for GitHub users
// (byte-identical to what every pre-multi-provider consumer keys on), or the
// hub's canonical "provider:sub" form for OIDC users — never a display name,
// never an email (emails are reassignable; subs are not). display_name/email/
// avatar_url come from the enriched SaaSUser record (DisplayName et al are
// refreshed on every completed login).
//
// Deliberately no CORS headers: the caller is a server, not a browser, and
// adding credentialed CORS here would hand the session identity to scripts.
// Cache-Control: no-store because the answer is per-session and revocable.
func (s *HubServer) handleSaaSWhoami(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	username := s.getAuthUser(r)
	if username == "" {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"not authenticated"}`))
		return
	}
	user := loadSaaSUser(username)
	if user == nil {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"not authenticated"}`))
		return
	}
	// Bare login for GitHub identities, canonical provider:sub for the rest —
	// exactly the key SaaSUser records are stored and looked up under.
	stableKey := username
	if provider, subject, ok := parseCanonical(canonicalizeLegacy(username)); ok && provider == legacyProvider {
		stableKey = subject
	}
	displayLogin, avatar := s.displayIdentity(username)
	displayName := user.DisplayName
	if displayName == "" {
		// GitHub users have no provider-asserted name claim stored; the display
		// login (their bare GitHub login) is the established fallback.
		displayName = displayLogin
	}
	data, err := json.Marshal(map[string]string{
		"username":     stableKey,
		"display_name": displayName,
		"email":        user.Email,
		"avatar_url":   avatar,
	})
	if err != nil {
		http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(data)
}

func (s *HubServer) handleSaaSAuthCheck(w http.ResponseWriter, r *http.Request) {
	hiveID := r.URL.Query().Get("hive")
	if hiveID == "" {
		http.Error(w, "missing hive param", http.StatusBadRequest)
		return
	}

	originalURI := r.Header.Get("X-Original-URI")
	if originalURI == "" {
		if origURL := r.Header.Get("X-Original-URL"); origURL != "" {
			if u, err := url.Parse(origURL); err == nil {
				originalURI = u.Path
			}
		}
	}
	if originalURI == "" {
		originalURI = r.URL.Query().Get("uri")
	}
	if isSaaSPublicPath(originalURI) {
		// A public path ALWAYS answers 200 — anonymous access to the
		// leaderboard and the contributor relay must keep working — but a
		// caller who does carry a hub session is identified all the same
		// (#7453). Answering a bare 200 here meant X-Hive-User never reached
		// /api/contribute/me on a hosted spoke, so the Operations tab told
		// the signed-in owner they were not signed in.
		s.setPublicPathIdentity(w, r, hiveID)
		w.WriteHeader(http.StatusOK)
		return
	}

	if isUnfurlBot(r.Header.Get("User-Agent")) {
		w.WriteHeader(http.StatusOK)
		return
	}

	username := s.getAuthUser(r)
	if username == "" {
		http.Error(w, "not authenticated", http.StatusUnauthorized)
		return
	}

	user := loadSaaSUser(username)
	if user == nil {
		http.Error(w, "no access", http.StatusForbidden)
		return
	}

	role, ok := user.Hives[hiveID]
	// The spoke enforces owner-gated actions (requireOwnerRole, e.g.
	// POST /api/self-upgrade) from X-Hive-Role alone, so a stale/demoted
	// stored role would lock the hive's TRUE owner out of their own spoke.
	// Elevate the canonical owner — scoped to their OWN hive — before
	// forwarding the role (#4081).
	if role != "owner" && s.userOwnsHive(username, hiveID) {
		role = "owner"
		ok = true
	}
	if !ok {
		// Return 401, not 403, so nginx uses auth-signin and sends the browser
		// to /login. /login already knows the user is signed in and renders the
		// branded "not authorized for this hive" page instead of bouncing back.
		http.Error(w, "no access to this hive", http.StatusUnauthorized)
		return
	}

	w.Header().Set("X-Hive-User", username)
	w.Header().Set("X-Hive-Role", role)
	// Prove to the spoke that this request really passed through the hub's
	// auth-proxy: set X-Hive-Proxy-Auth to the hive's own dashboard token so
	// the spoke can constant-time-compare it against its authToken. Only set on
	// this authenticated success path; a client hitting the spoke directly
	// cannot forge it because it never learns the token. If the token can't be
	// resolved, omit the header (backward-compatible: the spoke half must fail
	// open only until it is deployed — see the v3 spoke PR).
	if proxyAuth := s.spokeProxyAuthTokenForCheck(hiveID); proxyAuth != "" {
		w.Header().Set(proxyAuthHeader, proxyAuth)
	} else {
		// A spoke running proxyProofRequired refuses every identified request
		// that arrives without the proof, so from here on this user is signed
		// in at the hub and locked out of the hive at once (#9785). Say so,
		// once per hive per cache window, instead of failing silently.
		s.logSpokeProxyAuthUnresolved(hiveID, username)
	}
	w.WriteHeader(http.StatusOK)
}

// logSpokeProxyAuthUnresolved warns that the auth-check could not resolve the
// hive's dashboard token and therefore sent identity without proof. Throttled
// to once per hive per spokeProxyAuthCacheTTL: the auth-check runs on every
// proxied request, and the missing token is a per-hive condition, not a
// per-request one.
func (s *HubServer) logSpokeProxyAuthUnresolved(hiveID, username string) {
	now := time.Now()
	s.spokeProxyAuthMu.Lock()
	last, seen := s.spokeProxyAuthUnresolvedLogged[hiveID]
	if seen && now.Sub(last) < spokeProxyAuthCacheTTL {
		s.spokeProxyAuthMu.Unlock()
		return
	}
	if s.spokeProxyAuthUnresolvedLogged == nil {
		s.spokeProxyAuthUnresolvedLogged = map[string]time.Time{}
	}
	s.spokeProxyAuthUnresolvedLogged[hiveID] = now
	s.spokeProxyAuthMu.Unlock()
	s.logger.Warn("auth-check: could not resolve the hive's dashboard token; identity sent without X-Hive-Proxy-Auth, a strict spoke will refuse it and the Ingress will bounce the user back to /login",
		"hive", hiveID, "user", username)
}

// setPublicPathIdentity sets X-Hive-User / X-Hive-Role / X-Hive-Proxy-Auth on
// a public-path auth-check response when — and only when — the caller has a
// valid hub session. The role is the caller's grant on this hive (the
// canonical owner elevated exactly as the gated path does, #4081), or
// publicPathGuestRole for a signed-in user with no grant. An anonymous caller
// gets no identity headers and no proof, so the spoke treats the request as
// anonymous, exactly as before.
func (s *HubServer) setPublicPathIdentity(w http.ResponseWriter, r *http.Request, hiveID string) {
	// Identity comes from the hub session cookie only. nginx forwards the
	// Authorization header of every auth_request subrequest, and a spoke's
	// contributor registration token (sent as a Bearer on knowledgeExportPath)
	// is not a GitHub token: validating it would send it to api.github.com/user
	// and make every knowledge refresh a live GitHub round-trip (#23647).
	probe := r.Clone(r.Context())
	probe.Header.Del("Authorization")
	username := s.getAuthUser(probe)
	if username == "" {
		return
	}
	role := publicPathGuestRole
	if user := loadSaaSUser(username); user != nil {
		if granted, ok := user.Hives[hiveID]; ok && granted != "" {
			role = granted
		}
	}
	if role != "owner" && s.userOwnsHive(username, hiveID) {
		role = "owner"
	}
	w.Header().Set("X-Hive-User", username)
	w.Header().Set("X-Hive-Role", role)
	if proxyAuth := s.spokeProxyAuthTokenForCheck(hiveID); proxyAuth != "" {
		w.Header().Set(proxyAuthHeader, proxyAuth)
	} else {
		// Same warning as the gated path (logSpokeProxyAuthUnresolved): a strict
		// spoke strips identity that arrives without proof, so an unresolved
		// token here sends the caller through as identity-without-proof and the
		// visitor's sign-in silently does not stick (on /auth/return it used to
		// loop hub<->spoke). Name the hive in the log so the operator can act.
		s.logSpokeProxyAuthUnresolved(hiveID, username)
	}
}
