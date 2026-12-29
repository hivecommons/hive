package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/hubtunnel"
)

const (
	tdHubURL   = "https://hub.example.com"
	tdDomain   = "tunnel.example.net"
	tdHive     = "byo-alice--home"
	tdHost     = tdHive + "." + tdDomain
	tdOrigin   = "https://" + tdHost
	tdOwner    = "alice"
	tdStranger = "bob"
	// tdAbortPath makes the fake spoke drop the request without answering.
	tdAbortPath = "/abort"
)

// spokeSeen is what the fake spoke dashboard received.
type spokeSeen struct {
	mu      sync.Mutex
	hits    atomic.Int32
	path    string
	cookies string
}

func (v *spokeSeen) last() (string, string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.path, v.cookies
}

// newTunnelDashboardHub builds a hub with a tunnel domain, one self-hosted hive
// owned by alice, and (when connect) its spoke connected over a real tunnel.
func newTunnelDashboardHub(t *testing.T, domain string, connect bool) (*HubServer, *spokeSeen) {
	t.Helper()
	t.Cleanup(helperSetupTempDirs(t))
	t.Setenv("HIVE_HUB_PUBLIC_URL", tdHubURL)
	t.Setenv("HIVE_HUB_SESSION_COOKIE_DOMAIN", "")
	t.Setenv("HIVE_HUB_TUNNEL_DISABLED", "")
	t.Setenv(tunnelDashboardDomainEnv, domain)
	saveSaaSUser(&SaaSUser{GitHubUsername: tdOwner, Hives: map[string]string{}})
	saveSaaSUser(&SaaSUser{GitHubUsername: tdStranger, Hives: map[string]string{}})
	s := newHandlerHub()
	s.mux = http.NewServeMux()
	s.logger = slog.New(slog.DiscardHandler)
	s.selfService = newSelfServiceStore(filepath.Join(t.TempDir(), "self-service.json"))
	s.registerTunnelRoutes()
	key, err := s.selfService.register(SelfServiceHive{ID: tdHive, Owner: tdOwner})
	if err != nil {
		t.Fatal(err)
	}
	s.registry.Hives = []RegistryEntry{{ID: tdHive, HubTunnel: &spoke.HubTunnelReport{Up: true}}}
	seen := &spokeSeen{}
	if !connect {
		return s, seen
	}
	hub := httptest.NewServer(s.Handler())
	t.Cleanup(hub.Close)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		hubtunnel.RunSpoke(ctx, hubtunnel.SpokeOptions{
			HubURL: hub.URL, HiveID: tdHive, Key: key,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen.hits.Add(1)
				seen.mu.Lock()
				seen.path, seen.cookies = r.URL.Path, r.Header.Get("Cookie")
				seen.mu.Unlock()
				if r.URL.Path == tdAbortPath {
					panic(http.ErrAbortHandler) // the hive drops the stream unanswered
				}
				http.SetCookie(w, &http.Cookie{Name: "hive_session", Value: "own", Path: "/"})
				http.SetCookie(w, &http.Cookie{Name: "toss", Value: "x", Path: "/", Domain: tdDomain})
				_, _ = io.WriteString(w, "dashboard root")
			}),
			AllowedPrefixes: []string{"/api/contribute", "/"},
		})
	}()
	testutil.Eventually(t, 5*time.Second, func() bool { return s.tunnels.Connected(tdHive) }, "spoke tunnel not connected")
	return s, seen
}

func tdServe(s *HubServer, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func tdHubRequest(path, login string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, tdHubURL+path, nil)
	if login != "" {
		r.AddCookie(testAuthCookie(login))
	}
	return r
}

func tdHostRequest(method, path string, cookies ...*http.Cookie) *http.Request {
	r := httptest.NewRequest(method, tdOrigin+path, nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	return r
}

// tdSignIn runs the owner's open → enter steps and returns the gate cookie.
func tdSignIn(t *testing.T, s *HubServer, login string) *http.Cookie {
	t.Helper()
	w := tdServe(s, tdHubRequest("/h/"+tdHive+"/open", login))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("open = %d %s", w.Code, w.Body)
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || loc.Scheme != "https" || loc.Host != tdHost || loc.Path != tunnelEnterPath {
		t.Fatalf("open redirect = %q", w.Header().Get("Location"))
	}
	e := tdServe(s, tdHostRequest(http.MethodGet, loc.RequestURI()))
	if e.Code != http.StatusSeeOther || !strings.HasPrefix(e.Header().Get("Location"), ssoHandoffPath+"?token=") {
		t.Fatalf("enter = %d %q", e.Code, e.Header().Get("Location"))
	}
	for _, c := range e.Result().Cookies() {
		if c.Name == tunnelGateCookie {
			if c.Domain != "" || !c.Secure || !c.HttpOnly || c.Path != "/" {
				t.Fatalf("gate cookie must be host-only, Secure, HttpOnly, Path=/: %+v", c)
			}
			return &http.Cookie{Name: c.Name, Value: c.Value}
		}
	}
	t.Fatal("enter set no gate cookie")
	return nil
}

// tdMetricCounts sums the hub counters, keyed "name|method|route|class" for
// requests and "name|reason" for tunnel failures.
func tdMetricCounts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	counts := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			data, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				continue
			}
			for _, dp := range data.DataPoints {
				key := m.Name
				for _, attr := range []attribute.Key{attrHubMethod, attrHubRoute, attrHubStatusClass, attrHubReason} {
					if v, ok := dp.Attributes.Value(attr); ok {
						key += "|" + v.AsString()
					}
				}
				counts[key] += dp.Value
			}
		}
	}
	return counts
}

// Tunnel-host requests bypass the mux, so they are measured, traced and their
// refusals logged and counted by the guard (#28070).
func TestTunnelDashboardRequestsAreObservable(t *testing.T) {
	reader := useTestHubMetrics(t)
	exp := useTestHubTracer(t)
	s, _ := newTunnelDashboardHub(t, tdDomain, false)
	gate := tdSignIn(t, s, tdOwner)
	var logs bytes.Buffer
	s.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))

	if w := tdServe(s, tdHostRequest(http.MethodGet, "/", gate)); w.Code != http.StatusBadGateway {
		t.Fatalf("owner with tunnel down = %d, want 502", w.Code)
	}
	if w := tdServe(s, tdHostRequest(http.MethodGet, "/")); w.Code != http.StatusUnauthorized {
		t.Fatalf("signed out = %d, want 401", w.Code)
	}

	counts := tdMetricCounts(t, reader)
	for key, want := range map[string]int64{
		MetricHubRequests + "|GET|tunnel_dashboard|3xx":     1, // the enter step
		MetricHubRequests + "|GET|tunnel_dashboard|4xx":     1,
		MetricHubRequests + "|GET|tunnel_dashboard|5xx":     1,
		MetricHubTunnelFailures + "|tunnel_offline":         1,
		MetricHubTunnelFailures + "|gate_rejected":          1,
		MetricHubRequests + "|GET|GET /h/{hiveID}/open|3xx": 1,
	} {
		if counts[key] != want {
			t.Errorf("count for %q = %d, want %d (all: %v)", key, counts[key], want, counts)
		}
	}
	for key := range counts {
		if strings.Contains(key, tdHive) {
			t.Errorf("metric labels leak the hive id: %q", key)
		}
	}
	var dashboardSpans int
	for _, sp := range exp.GetSpans() {
		if sp.Name == hubRouteTunnelDashboard {
			dashboardSpans++
		}
	}
	if dashboardSpans != 3 {
		t.Errorf("tunnel_dashboard spans = %d, want 3", dashboardSpans)
	}
	for _, reason := range []string{"tunnel_offline", "gate_rejected"} {
		if !strings.Contains(logs.String(), "reason="+reason) {
			t.Errorf("no Warn line for %s: %s", reason, logs.String())
		}
	}
}

func TestTunnelDashboardUnreachableIsCounted(t *testing.T) {
	reader := useTestHubMetrics(t)
	s, _ := newTunnelDashboardHub(t, tdDomain, true)
	gate := tdSignIn(t, s, tdOwner)

	if w := tdServe(s, tdHostRequest(http.MethodGet, tdAbortPath, gate)); w.Code != http.StatusBadGateway {
		t.Fatalf("dropped request = %d, want 502", w.Code)
	}
	// A client that gave up first is not a tunnel failure.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tdServe(s, tdHostRequest(http.MethodGet, "/", gate).WithContext(ctx))

	key := MetricHubTunnelFailures + "|tunnel_unreachable"
	if got := tdMetricCounts(t, reader)[key]; got != 1 {
		t.Fatalf("count for %q = %d, want 1", key, got)
	}
}

func TestTunnelDashboardOwnerReachesRootOfOwnHost(t *testing.T) {
	s, seen := newTunnelDashboardHub(t, tdDomain, true)
	gate := tdSignIn(t, s, tdOwner)

	r := tdHostRequest(http.MethodGet, "/", gate, testAuthCookie(tdOwner), &http.Cookie{Name: "hive_session", Value: "own"})
	w := tdServe(s, r)
	if w.Code != http.StatusOK || w.Body.String() != "dashboard root" {
		t.Fatalf("owner dashboard = %d %s", w.Code, w.Body)
	}
	path, cookies := seen.last()
	if path != "/" {
		t.Fatalf("spoke path = %q, want the root of its host", path)
	}
	if strings.Contains(cookies, tunnelGateCookie) || strings.Contains(cookies, "hive_hub_user") || !strings.Contains(cookies, "hive_session=own") {
		t.Fatalf("spoke cookies = %q: hub cookies must be stripped, the hive's own kept", cookies)
	}
	var names []string
	for _, c := range w.Result().Cookies() {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "hive_session" {
		t.Fatalf("Set-Cookie from the hive = %v, want only the host-only hive_session", names)
	}
}

func TestTunnelDashboardRefusesBeforeReachingHive(t *testing.T) {
	s, seen := newTunnelDashboardHub(t, tdDomain, true)
	ownerGate := tdSignIn(t, s, tdOwner)
	strangerGate := &http.Cookie{Name: tunnelGateCookie, Value: s.mintTunnelPass(tunnelPassGate, tdHive, tdStranger, time.Hour)}
	otherHiveGate := &http.Cookie{Name: tunnelGateCookie, Value: s.mintTunnelPass(tunnelPassGate, "byo-alice--other", tdOwner, time.Hour)}
	enterAsGate := &http.Cookie{Name: tunnelGateCookie, Value: s.mintTunnelPass(tunnelPassEnter, tdHive, tdOwner, time.Hour)}
	hits := seen.hits.Load()

	for _, tc := range []struct {
		name   string
		req    *http.Request
		status int
	}{
		{"signed out", tdHostRequest(http.MethodGet, "/"), http.StatusUnauthorized},
		{"hub session only", tdHostRequest(http.MethodGet, "/", testAuthCookie(tdOwner)), http.StatusUnauthorized},
		{"forged gate", tdHostRequest(http.MethodGet, "/", &http.Cookie{Name: tunnelGateCookie, Value: "x.y"}), http.StatusUnauthorized},
		{"gate of another hive", tdHostRequest(http.MethodGet, "/", otherHiveGate), http.StatusUnauthorized},
		{"enter pass used as gate", tdHostRequest(http.MethodGet, "/", enterAsGate), http.StatusUnauthorized},
		{"signed-in non-owner", tdHostRequest(http.MethodGet, "/", strangerGate), http.StatusForbidden},
		{"cross-origin write", func() *http.Request {
			r := tdHostRequest(http.MethodPost, "/api/settings", ownerGate)
			r.Header.Set("Origin", "https://byo-mallory--x."+tdDomain)
			return r
		}(), http.StatusForbidden},
		{"same-site write", func() *http.Request {
			r := tdHostRequest(http.MethodPost, "/api/settings", ownerGate)
			r.Header.Set("Sec-Fetch-Site", "same-site")
			return r
		}(), http.StatusForbidden},
	} {
		if w := tdServe(s, tc.req); w.Code != tc.status {
			t.Errorf("%s = %d, want %d", tc.name, w.Code, tc.status)
		}
	}
	if got := seen.hits.Load(); got != hits {
		t.Fatalf("refused requests reached the hive: %d extra", got-hits)
	}

	// Non-owners cannot start the handoff.
	if w := tdServe(s, tdHubRequest("/h/"+tdHive+"/open", "")); w.Code != http.StatusUnauthorized {
		t.Fatalf("signed-out open = %d", w.Code)
	}
	if w := tdServe(s, tdHubRequest("/h/"+tdHive+"/open", tdStranger)); w.Code != http.StatusForbidden {
		t.Fatalf("non-owner open = %d", w.Code)
	}

	// A same-origin write by the owner passes.
	r := tdHostRequest(http.MethodPost, "/api/settings", ownerGate)
	r.Header.Set("Origin", tdOrigin)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if w := tdServe(s, r); w.Code != http.StatusOK {
		t.Fatalf("owner same-origin write = %d", w.Code)
	}
}

func TestTunnelDashboardEnterPassIsSingleUseAndBound(t *testing.T) {
	s, _ := newTunnelDashboardHub(t, tdDomain, false)
	pass := s.mintTunnelPass(tunnelPassEnter, tdHive, tdOwner, time.Minute)
	enter := func(host, token string) int {
		r := httptest.NewRequest(http.MethodGet, "https://"+host+tunnelEnterPath+"?t="+url.QueryEscape(token), nil)
		return tdServe(s, r).Code
	}
	if c := enter("byo-alice--other."+tdDomain, pass); c != http.StatusForbidden {
		t.Fatalf("pass on another hive's host = %d", c)
	}
	if c := enter(tdHost, pass); c != http.StatusSeeOther {
		t.Fatalf("first use = %d", c)
	}
	if c := enter(tdHost, pass); c != http.StatusForbidden {
		t.Fatalf("replayed pass = %d", c)
	}
	expired := s.mintTunnelPass(tunnelPassEnter, tdHive, tdOwner, -time.Second)
	if c := enter(tdHost, expired); c != http.StatusForbidden {
		t.Fatalf("expired pass = %d", c)
	}
	stranger := s.mintTunnelPass(tunnelPassEnter, tdHive, tdStranger, time.Minute)
	if c := enter(tdHost, stranger); c != http.StatusForbidden {
		t.Fatalf("non-owner pass = %d", c)
	}
}

func TestTunnelDashboardNotServedUnderHubPath(t *testing.T) {
	s, seen := newTunnelDashboardHub(t, tdDomain, true)
	r := tdHubRequest("/h/"+tdHive+"/", tdOwner)
	if w := tdServe(s, r); w.Code != http.StatusNotFound {
		t.Fatalf("owner dashboard under /h/ = %d, want 404", w.Code)
	}
	if seen.hits.Load() != 0 {
		t.Fatal("/h/<hive-id>/ dashboard request reached the hive")
	}
	if w := tdServe(s, tdHubRequest("/h/"+tdHive+"/api/contribute/ping", "")); w.Code != http.StatusOK {
		t.Fatalf("relay path under /h/ = %d, want it still forwarded", w.Code)
	}
}

func TestTunnelDashboardHostsNeverReachHubRoutes(t *testing.T) {
	s, _ := newTunnelDashboardHub(t, tdDomain, false)
	s.mux.HandleFunc("GET /fleet", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hub page") })
	for _, host := range []string{tdDomain, "hosted-hive." + tdDomain, "a.b." + tdDomain, "BYO_bad." + tdDomain} {
		r := httptest.NewRequest(http.MethodGet, "https://"+host+"/fleet", nil)
		if w := tdServe(s, r); w.Code != http.StatusNotFound {
			t.Errorf("%s/fleet = %d %s, want 404", host, w.Code, w.Body)
		}
	}
	// The hub's own host is untouched.
	if w := tdServe(s, tdHubRequest("/fleet", "")); w.Code != http.StatusOK {
		t.Fatalf("hub /fleet = %d", w.Code)
	}
}

func TestTunnelDashboardOffWithoutDomainOrTunnel(t *testing.T) {
	s, _ := newTunnelDashboardHub(t, "", false)
	if s.tunnelDomain != "" || s.tunnelDashboardHost(tdHive) != "" {
		t.Fatal("no domain must mean no dashboard host")
	}
	if w := tdServe(s, tdHubRequest("/h/"+tdHive+"/open", tdOwner)); w.Code != http.StatusNotFound {
		t.Fatalf("open without a domain = %d", w.Code)
	}

	s2, _ := newTunnelDashboardHub(t, tdDomain, false)
	if s2.tunnelDashboardHost("hosted-hive") != "" {
		t.Fatal("a hosted hive must get no tunnel dashboard host")
	}
	gate := &http.Cookie{Name: tunnelGateCookie, Value: s2.mintTunnelPass(tunnelPassGate, tdHive, tdOwner, time.Hour)}
	if w := tdServe(s2, tdHostRequest(http.MethodGet, "/", gate)); w.Code != http.StatusBadGateway {
		t.Fatalf("owner with tunnel down = %d, want 502", w.Code)
	}
	s2.tunnels.Disabled = true
	if w := tdServe(s2, tdHostRequest(http.MethodGet, "/", gate)); w.Code != http.StatusNotFound {
		t.Fatalf("tunnels disabled = %d, want 404", w.Code)
	}
}

func TestTunnelDashboardDomainNeverSharesHubCookies(t *testing.T) {
	t.Setenv("HIVE_HUB_PUBLIC_URL", tdHubURL)
	t.Setenv("HIVE_HUB_SESSION_COOKIE_DOMAIN", "")
	for _, tc := range []struct {
		domain string
		ok     bool
	}{
		{"tunnel.example.net", true},
		{"hives.example.org", true},
		{"tunnel.example.com", false}, // same registrable domain as the hub
		{"example.com", false},
		{"hub.example.com", false},
		{"10.0.0.1", false},
		{"localhost", false},
		{"bad_label.example.net", false},
	} {
		problem := tunnelDashboardDomainProblem(tc.domain, "hub.example.com")
		if (problem == "") != tc.ok {
			t.Errorf("%s: problem %q, want ok=%v", tc.domain, problem, tc.ok)
		}
		if tc.ok && sessionCookieReaches("hub.example.com", "https://"+tdHive+"."+tc.domain+"/") {
			t.Errorf("%s: accepted, but the hub session cookie reaches it", tc.domain)
		}
	}
	t.Setenv(tunnelDashboardDomainEnv, "tunnel.example.com")
	if got := tunnelDashboardDomainFromEnv(); got != "" {
		t.Fatalf("unsafe domain was accepted: %q", got)
	}
	t.Setenv(tunnelDashboardDomainEnv, ".Tunnel.Example.NET.")
	if got := tunnelDashboardDomainFromEnv(); got != tdDomain {
		t.Fatalf("domain = %q, want %q", got, tdDomain)
	}
}

func TestTunnelDashboardLinkHasNoPrivateAddress(t *testing.T) {
	s, _ := newTunnelDashboardHub(t, tdDomain, false)
	s.registry.Hives[0].DashboardURL = "http://192.168.1.20:8080/"
	w := tdServe(s, tdHubRequest("/h/"+tdHive+"/open", tdOwner))
	loc := w.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://"+tdHost+tunnelEnterPath+"?t=") || strings.Contains(loc, "192.168") {
		t.Fatalf("open redirect = %q", loc)
	}
}

func TestTunnelDashboardEnterHandsOffSignIn(t *testing.T) {
	s, seen := newTunnelDashboardHub(t, tdDomain, true)
	w := tdServe(s, tdHubRequest("/h/"+tdHive+"/open", tdOwner))
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusSeeOther {
		t.Fatalf("open = %d %v", w.Code, err)
	}
	e := tdServe(s, tdHostRequest(http.MethodGet, loc.RequestURI()))
	next, err := url.Parse(e.Header().Get("Location"))
	if err != nil || e.Code != http.StatusSeeOther || next.Host != "" || next.Path != ssoHandoffPath {
		t.Fatalf("enter = %d %q, want a redirect to %s on the same host", e.Code, e.Header().Get("Location"), ssoHandoffPath)
	}
	token := next.Query().Get("token")
	pub := ssoPublicKeyFromSeed(s.ssoSigningSeedForHive(tdHive, time.Now()))
	user, role, _, err := VerifySSOTokenAcrossKeys([]string{pub}, token, tdHive, time.Now())
	if err != nil || user != tdOwner || role != roleOwner {
		t.Fatalf("handoff token = %q %q %v, want %q %q", user, role, err, tdOwner, roleOwner)
	}
	if _, _, _, err := VerifySSOTokenAcrossKeys([]string{pub}, token, "byo-alice--other", time.Now()); err == nil {
		t.Fatal("handoff token is accepted by another hive")
	}

	// The handoff itself still needs the gate cookie.
	hits := seen.hits.Load()
	if w := tdServe(s, tdHostRequest(http.MethodGet, next.RequestURI())); w.Code != http.StatusUnauthorized {
		t.Fatalf("handoff without the gate cookie = %d, want 401", w.Code)
	}
	if got := seen.hits.Load(); got != hits {
		t.Fatal("handoff without the gate cookie reached the hive")
	}
	var gate *http.Cookie
	for _, c := range e.Result().Cookies() {
		if c.Name == tunnelGateCookie {
			gate = &http.Cookie{Name: c.Name, Value: c.Value}
		}
	}
	if gate == nil {
		t.Fatal("enter set no gate cookie")
	}
	if w := tdServe(s, tdHostRequest(http.MethodGet, next.RequestURI(), gate)); w.Code != http.StatusOK {
		t.Fatalf("handoff with the gate cookie = %d %s", w.Code, w.Body)
	}
	if path, _ := seen.last(); path != ssoHandoffPath {
		t.Fatalf("spoke path = %q, want %q", path, ssoHandoffPath)
	}
}

func TestMyHivesTunnelDashboardLink(t *testing.T) {
	s, _ := newTunnelDashboardHub(t, tdDomain, true)
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: tdStranger, Hives: map[string]string{tdHive: "read"}}); err != nil {
		t.Fatal(err)
	}
	const link = tdHubURL + "/h/" + tdHive + "/open"
	for _, tc := range []struct {
		name     string
		user     string
		domain   string
		disabled bool
		report   *spoke.HubTunnelReport
		wantURL  string
		wantUp   bool
	}{
		{"owner, tunnel up", tdOwner, tdDomain, false, &spoke.HubTunnelReport{Up: true, Dashboard: true}, link, true},
		{"owner, tunnel down", tdOwner, tdDomain, false, &spoke.HubTunnelReport{Dashboard: true}, link, false},
		{"dashboard not tunnelled", tdOwner, tdDomain, false, &spoke.HubTunnelReport{Up: true}, "", false},
		{"no tunnel", tdOwner, tdDomain, false, nil, "", false},
		{"tunnels disabled on the hub", tdOwner, tdDomain, true, &spoke.HubTunnelReport{Up: true, Dashboard: true}, "", false},
		{"no tunnel domain", tdOwner, "", false, &spoke.HubTunnelReport{Up: true, Dashboard: true}, "", false},
		{"not the owner", tdStranger, tdDomain, false, &spoke.HubTunnelReport{Up: true, Dashboard: true}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.tunnelDomain, s.tunnels.Disabled = tc.domain, tc.disabled
			s.mu.Lock()
			s.registry.Hives = []RegistryEntry{{
				ID: tdHive, Owner: tdOwner, HiveType: SelfServiceHiveType, Online: true,
				LastHeartbeat: time.Now().Format(time.RFC3339),
				DashboardURL:  "http://192.168.1.20:3001", HubTunnel: tc.report,
			}}
			s.mu.Unlock()
			body, err := s.buildMyHivesResponse(tc.user, url.Values{})
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Hives []struct {
					ID  string `json:"id"`
					URL string `json:"tunnelDashboardUrl"`
					Up  bool   `json:"tunnelDashboardUp"`
				} `json:"hives"`
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Hives) != 1 || got.Hives[0].ID != tdHive {
				t.Fatalf("my-hives rows = %s", body)
			}
			if h := got.Hives[0]; h.URL != tc.wantURL || h.Up != tc.wantUp {
				t.Fatalf("tunnel dashboard link = %q up=%v, want %q up=%v", h.URL, h.Up, tc.wantURL, tc.wantUp)
			}
		})
	}
	// A hosted hive never gets one, whatever its heartbeat reports.
	s.tunnelDomain, s.tunnels.Disabled = tdDomain, false
	hosted := RegistryEntry{ID: "hosted-acme", HubTunnel: &spoke.HubTunnelReport{Up: true, Dashboard: true}}
	if got := s.tunnelDashboardURL(hosted, tdOwner, loadSaaSUser(tdOwner)); got != "" {
		t.Fatalf("hosted hive link = %q", got)
	}
}
