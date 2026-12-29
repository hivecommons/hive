package hub

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A tunnelled hive's dashboard is served on a host of its own,
// https://<hive-id>.<HIVE_HUB_TUNNEL_DASHBOARD_DOMAIN>/, never under the hub's
// address (#25544). The browser then keeps each hive's cookies and storage
// apart from the hub's and from every other hive's, and the dashboard runs at
// the root of its host as it expects.
//
// The hub answers every request for that host itself and forwards it over the
// hive's tunnel only for the hive's owner. The hub session cookie never reaches
// the tunnel domain (tunnelDashboardDomainFromEnv refuses one it would reach),
// so ownership is carried by a host-only gate cookie the hub sets there:
//
//  1. The owner, signed in on the hub, opens GET /h/<hive-id>/open.
//  2. The hub checks ownership and redirects to
//     https://<hive-id>.<domain>/_hub/tunnel-enter?t=<pass>: a single-use pass,
//     signed by the hub, bound to that hive and that owner, valid for a minute.
//  3. The hub, serving the hive's host, checks the pass, sets the gate cookie
//     (also signed, bound to the hive and the owner) and redirects to the
//     hive's /sso with a signed handoff token.
//  4. Every later request on the host must carry a valid gate cookie whose owner
//     still owns the hive. The hub checks this BEFORE anything is sent over the
//     tunnel; the cookie itself is never forwarded to the hive.

const (
	tunnelDashboardDomainEnv   = "HIVE_HUB_TUNNEL_DASHBOARD_DOMAIN"
	tunnelDashboardOpenPattern = "/h/{hiveID}/open"
	tunnelEnterPath            = "/_hub/tunnel-enter"
	// The __Host- prefix makes browsers refuse a copy with a Domain attribute,
	// so another hive under the same domain cannot plant a decoy.
	tunnelGateCookie = "__Host-hive_tunnel_gate"
	tunnelPassEnter  = "enter"
	tunnelPassGate   = "gate"
	tunnelEnterTTL   = time.Minute
	tunnelGateTTL    = 8 * time.Hour
)

// dnsLabelPattern is one lower-case DNS label. A hive ID that is not one gets
// no dashboard host.
var dnsLabelPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// tunnelDashboardDomainFromEnv returns the tunnel domain the hub may serve
// hive dashboards under, or "" (feature off). A domain is refused, with a log
// line, when it could share cookies with the hub: if the hub's session cookie
// would reach it, or if it shares the hub's registrable domain (a hive's page
// could then set cookies the hub reads).
func tunnelDashboardDomainFromEnv() string {
	raw := os.Getenv(tunnelDashboardDomainEnv)
	v := strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "."), ".")
	if v == "" {
		return ""
	}
	if reason := tunnelDashboardDomainProblem(v, hubCanonicalHost()); reason != "" {
		slog.Default().Warn(fmt.Sprintf("hub: ignoring %s=%q (%s); tunnelled dashboards are off", tunnelDashboardDomainEnv, raw, reason))
		return ""
	}
	return v
}

// tunnelDashboardDomainProblem says why domain cannot hold hive dashboards
// next to a hub on hubHost, or "" when it can.
func tunnelDashboardDomainProblem(domain, hubHost string) string {
	if net.ParseIP(domain) != nil {
		return "an IP address, not a domain name"
	}
	if !strings.Contains(domain, ".") {
		return "not a domain name"
	}
	if _, err := strconv.Atoi(domain[strings.LastIndex(domain, ".")+1:]); err == nil {
		return "not a domain name"
	}
	for _, label := range strings.Split(domain, ".") {
		if !dnsLabelPattern.MatchString(label) {
			return "not a domain name"
		}
	}
	hubHost = strings.ToLower(hubHost)
	if sessionCookieReaches(hubHost, "https://probe."+domain+"/") {
		return "the hub's session cookie would be sent there"
	}
	if registrableSessionCookieDomain(domain) == registrableSessionCookieDomain(hubHost) {
		return "it shares the hub's registrable domain"
	}
	return ""
}

// tunnelDashboardHost is the host a hive's dashboard is served on, or "" when
// the feature is off or the hive cannot have one (only self-hosted hives
// tunnel, and the ID must be a DNS label).
func (s *HubServer) tunnelDashboardHost(hiveID string) string {
	if s.tunnelDomain == "" || !IsSelfServiceHiveID(hiveID) || !isValidName(hiveID) || !dnsLabelPattern.MatchString(hiveID) {
		return ""
	}
	return hiveID + "." + s.tunnelDomain
}

// tunnelDashboardURL is the hub address that opens h's dashboard over its
// tunnel, or "" when there is none to offer: the hive does not tunnel its
// dashboard, the feature is off, or actor does not own the hive. It is built
// from the hive ID only, never from an address the hive reported.
func (s *HubServer) tunnelDashboardURL(h RegistryEntry, actor string, user *SaaSUser) string {
	if h.HubTunnel == nil || !h.HubTunnel.Dashboard || s.tunnels.Disabled ||
		s.tunnelDashboardHost(h.ID) == "" || !s.hubMCPOwnsHive(actor, user, h.ID) {
		return ""
	}
	return hubPublicURL() + "/h/" + h.ID + "/open"
}

// tunnelDashboardHiveFromHost returns the hive ID a request host names and
// whether the host is under the tunnel domain at all. A host under the domain
// with no valid hive ID returns ("", true): it is still never the hub.
func (s *HubServer) tunnelDashboardHiveFromHost(host string) (string, bool) {
	if s.tunnelDomain == "" {
		return "", false
	}
	h := strings.ToLower(strings.TrimSpace(host))
	if hp, _, err := net.SplitHostPort(h); err == nil {
		h = hp
	}
	h = strings.TrimSuffix(h, ".")
	if h == s.tunnelDomain {
		return "", true
	}
	label, ok := strings.CutSuffix(h, "."+s.tunnelDomain)
	if !ok {
		return "", false
	}
	if s.tunnelDashboardHost(label) == "" {
		return "", true
	}
	return label, true
}

// tunnelDashboardHostGuard sends every request for the tunnel domain to
// serveTunnelDashboard; nothing under that domain ever reaches the hub's mux,
// so these requests are instrumented here under a fixed route label.
func (s *HubServer) tunnelDashboardHostGuard(next http.Handler) http.Handler {
	dashboard := instrumentRoute(hubRouteTunnelDashboard, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		hiveID, _ := s.tunnelDashboardHiveFromHost(r.Host)
		if hiveID == "" {
			http.NotFound(w, r)
			return
		}
		s.serveTunnelDashboard(w, r, hiveID)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, tunnelHost := s.tunnelDashboardHiveFromHost(r.Host); !tunnelHost {
			next.ServeHTTP(w, r)
			return
		}
		dashboard.ServeHTTP(w, r)
	})
}

// handleTunnelDashboardOpen is step 1: the signed-in owner, on the hub, is
// sent to the hive's host with a single-use pass.
func (s *HubServer) handleTunnelDashboardOpen(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	hiveID := r.PathValue("hiveID")
	host := s.tunnelDashboardHost(hiveID)
	if host == "" || s.tunnels.Disabled {
		http.NotFound(w, r)
		return
	}
	actor, user, _ := s.hubMCPSessionUser(r)
	if user == nil {
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return
	}
	if !s.hubMCPOwnsHive(actor, user, hiveID) {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}
	pass := s.mintTunnelPass(tunnelPassEnter, hiveID, actor, tunnelEnterTTL)
	if pass == "" {
		http.NotFound(w, r)
		return
	}
	s.logger.Info("audit: hub tunnel", "hive", hiveID, "event", "dashboard_open", "detail", actor)
	http.Redirect(w, r, "https://"+host+tunnelEnterPath+"?t="+pass, http.StatusSeeOther)
}

// serveTunnelDashboard answers a request for the hive's own host.
func (s *HubServer) serveTunnelDashboard(w http.ResponseWriter, r *http.Request, hiveID string) {
	if s.tunnels.Disabled {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == tunnelEnterPath {
		s.enterTunnelDashboard(w, r, hiveID)
		return
	}
	if !tunnelSameOriginWrite(r, "https://"+s.tunnelDashboardHost(hiveID)) {
		s.rejectTunnelGate(w, r, hiveID, http.StatusForbidden, "cross-origin write")
		return
	}
	actor, found := s.tunnelGateActor(r, hiveID)
	if actor == "" {
		if found {
			s.rejectTunnelGate(w, r, hiveID, http.StatusForbidden, "gate cookie names a non-owner")
		} else {
			s.rejectTunnelGate(w, r, hiveID, http.StatusUnauthorized, "no valid gate cookie")
		}
		return
	}
	stripTunnelHubCookies(r)
	s.tunnels.Forward(w, r, hiveID, r.URL.Path, dropSharedSetCookies)
}

// enterTunnelDashboard is step 3: trade a valid pass for the gate cookie.
func (s *HubServer) enterTunnelDashboard(w http.ResponseWriter, r *http.Request, hiveID string) {
	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	actor, nonce, ok := s.verifyTunnelPass(r.URL.Query().Get("t"), tunnelPassEnter, hiveID, time.Now())
	if !ok || !tunnelEnterNonces.claim(nonce, time.Now()) || !s.tunnelActorOwns(actor, hiveID) {
		s.rejectTunnelGate(w, r, hiveID, http.StatusForbidden, "enter pass refused")
		return
	}
	gate := s.mintTunnelPass(tunnelPassGate, hiveID, actor, tunnelGateTTL)
	if gate == "" {
		s.rejectTunnelGate(w, r, hiveID, http.StatusForbidden, "gate cookie could not be signed")
		return
	}
	// Host-only (no Domain): it reaches this hive's host and no other.
	http.SetCookie(w, &http.Cookie{
		Name:     tunnelGateCookie,
		Value:    gate,
		Path:     "/",
		MaxAge:   int(tunnelGateTTL / time.Second),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	s.logger.Info("audit: hub tunnel", "hive", hiveID, "event", "dashboard_enter", "detail", actor)
	// Sign the owner in on the hive too: its /sso checks this token against the
	// hub's public key and its own allowlist. The path is relative, so the token
	// only ever goes to this hive's host, through the gate above.
	next := "/"
	if tok := MintSSOToken(s.ssoSigningSeedForHive(hiveID, time.Now()), actor, roleOwner, hiveID, time.Now()); tok != "" {
		next = ssoHandoffPath + "?token=" + url.QueryEscape(tok)
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// tunnelGateActor returns the owner a valid gate cookie names. found reports
// whether any copy of the cookie verified, so a signed-in former owner gets
// 403 rather than 401. Every copy is tried: another hive under the same
// domain could have set a decoy one with a Domain attribute.
func (s *HubServer) tunnelGateActor(r *http.Request, hiveID string) (actor string, found bool) {
	now := time.Now()
	for _, c := range r.Cookies() {
		if c.Name != tunnelGateCookie {
			continue
		}
		a, _, ok := s.verifyTunnelPass(c.Value, tunnelPassGate, hiveID, now)
		if !ok {
			continue
		}
		found = true
		if s.tunnelActorOwns(a, hiveID) {
			return a, true
		}
	}
	return "", found
}

// tunnelActorOwns re-checks ownership now, so an owner change takes effect on
// the next request rather than when the cookie expires.
func (s *HubServer) tunnelActorOwns(actor, hiveID string) bool {
	if actor == "" {
		return false
	}
	user := loadSaaSUser(actor)
	return user != nil && s.hubMCPOwnsHive(actor, user, hiveID)
}

// tunnelSameOriginWrite reports whether a request may change state. Every hive
// host under the tunnel domain is the same SITE, so SameSite=Lax alone would
// let one hive's page post to another's with the owner's gate cookie. A write
// must come from the host's own origin; reads always pass.
func tunnelSameOriginWrite(r *http.Request, origin string) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if o := r.Header.Get("Origin"); o != "" && o != origin {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return true
	}
	return false
}

// stripTunnelHubCookies removes the hub's own cookies from a request before it
// goes to the hive. The hive never sees the gate cookie, and would never see a
// hub session cookie even if one were misconfigured to reach its host.
func stripTunnelHubCookies(r *http.Request) {
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	for _, c := range cookies {
		if c.Name == tunnelGateCookie || c.Name == "hive_hub_user" {
			continue
		}
		r.AddCookie(c)
	}
}

// dropSharedSetCookies removes any Set-Cookie from the hive that carries a
// Domain attribute (it would reach the other hives' hosts) or that names the
// gate cookie.
func dropSharedSetCookies(resp *http.Response) error {
	lines := resp.Header.Values("Set-Cookie")
	if len(lines) == 0 {
		return nil
	}
	resp.Header.Del("Set-Cookie")
	for _, line := range lines {
		c, err := http.ParseSetCookie(line)
		if err != nil || c.Domain != "" || c.Name == tunnelGateCookie || c.Name == "hive_hub_user" {
			continue
		}
		resp.Header.Add("Set-Cookie", line)
	}
	return nil
}

// tunnelPassKey is the HMAC key for passes and gate cookies, derived from the
// hub secret under its own label so it signs nothing else.
func (s *HubServer) tunnelPassKey() []byte {
	if s.hubSecret == "" {
		return nil
	}
	m := hmac.New(sha256.New, []byte(s.hubSecret))
	m.Write([]byte("hive tunnel dashboard pass v1"))
	return m.Sum(nil)
}

// mintTunnelPass signs kind|hive|actor|nonce|expiry. It returns "" when the hub
// has no secret or a field cannot be encoded.
func (s *HubServer) mintTunnelPass(kind, hiveID, actor string, ttl time.Duration) string {
	key := s.tunnelPassKey()
	if key == nil || actor == "" || strings.Contains(actor, "|") || strings.Contains(hiveID, "|") {
		return ""
	}
	var n [16]byte
	if _, err := rand.Read(n[:]); err != nil {
		return ""
	}
	exp := strconv.FormatInt(time.Now().Add(ttl).Unix(), 10)
	payload := strings.Join([]string{"v1", kind, hiveID, actor, hex.EncodeToString(n[:]), exp}, "|")
	m := hmac.New(sha256.New, key)
	m.Write([]byte(payload))
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(payload)) + "." + enc.EncodeToString(m.Sum(nil))
}

// verifyTunnelPass checks a pass of the given kind for hiveID and returns the
// actor and nonce it carries.
func (s *HubServer) verifyTunnelPass(token, kind, hiveID string, now time.Time) (actor, nonce string, ok bool) {
	key := s.tunnelPassKey()
	p64, m64, cut := strings.Cut(token, ".")
	if key == nil || !cut {
		return "", "", false
	}
	enc := base64.RawURLEncoding
	payload, err1 := enc.DecodeString(p64)
	mac, err2 := enc.DecodeString(m64)
	if err1 != nil || err2 != nil {
		return "", "", false
	}
	m := hmac.New(sha256.New, key)
	m.Write(payload)
	if !hmac.Equal(mac, m.Sum(nil)) {
		return "", "", false
	}
	f := strings.Split(string(payload), "|")
	if len(f) != 6 || f[0] != "v1" || f[1] != kind || f[2] != hiveID || f[3] == "" {
		return "", "", false
	}
	exp, err := strconv.ParseInt(f[5], 10, 64)
	if err != nil || now.Unix() >= exp {
		return "", "", false
	}
	return f[3], f[4], true
}

// tunnelEnterNonces makes each enter pass single-use for its lifetime.
var tunnelEnterNonces = &nonceSet{seen: map[string]time.Time{}}

type nonceSet struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// claim records nonce and reports whether it was new. Entries older than the
// pass lifetime are dropped, since their passes have expired anyway.
func (n *nonceSet) claim(nonce string, now time.Time) bool {
	if nonce == "" {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for k, t := range n.seen {
		if now.Sub(t) > tunnelEnterTTL {
			delete(n.seen, k)
		}
	}
	if _, used := n.seen[nonce]; used {
		return false
	}
	n.seen[nonce] = now
	return true
}
