package hub

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// The /open upgrade/startup gate (#20912).
//
// When a hosted hive's pod is down, upgrading or restarting, nothing is there
// to serve the spoke's own "starting" screen, so a browser handed straight to
// the spoke sees whatever the router or ingress answers instead: on OpenShift
// "Application is not available", on a bare nginx controller its stock 503.
// The hub is always up, so it checks first. handleOpenHive asks openGateStatus
// whether the spoke is serving; when it is not, the hub serves a hive-branded
// page that polls handleOpenGateStatus and continues through /open (and so the
// normal SSO handoff, with a freshly minted token) once the spoke is back.
//
// The gate only ever DELAYS a navigation the access check already allowed. It
// runs after openHiveRole, the status endpoint runs the same check first, and
// the page carries an "open anyway" link, so a stale upgrade flag or a probe
// the hub cannot complete never locks anyone out of a working hive.
const (
	// openGateProbeTimeout bounds the probe /open makes before redirecting.
	// It is on the click path, so it is short: a spoke that cannot answer a
	// static path within it is not going to render a dashboard either.
	openGateProbeTimeout = 3 * time.Second

	// openGateProbePath is the spoke path probed. /robots.txt is answered by
	// the spoke's outermost middleware before authentication (dashboard.noIndex)
	// and is in the hub auth-check's publicExactPaths, so on a hub-fronted
	// spoke nginx proxies it straight to the pod with no auth round trip. That
	// matters: probing an authenticated path would get the auth-check's 401
	// even while the pod is down, because nginx runs auth_request before it
	// ever looks for an upstream.
	openGateProbePath = "/robots.txt"

	// openGateBypassParam on /open skips the gate. The page's "open anyway"
	// link sets it; the access check still applies.
	openGateBypassParam = "open_anyway"

	// openGateSupportURLEnv names the env var holding where the page sends a
	// user whose hive stays down. openGateDefaultSupportURL is the default.
	openGateSupportURLEnv     = "HIVE_SUPPORT_URL"
	openGateDefaultSupportURL = "https://github.com/hivecommons/hive/issues"

	// The page's polling schedule, in milliseconds because it is handed to
	// JavaScript. It starts quick (a restart is often seconds), backs off by
	// openGateBackoffFactor to openGateMaxDelayMs, and after
	// openGateGiveUpAfterMs shows the "still not up" message while slowing to
	// openGateSlowDelayMs. It never stops on its own: someone who leaves the
	// tab open still lands on the hive when it comes back.
	openGateInitialDelayMs = 3000
	openGateMaxDelayMs     = 30000
	openGateSlowDelayMs    = 60000
	openGateGiveUpAfterMs  = 10 * 60 * 1000
	openGateBackoffFactor  = 1.5
)

// openGateState is what the gate knows about one hive. It is also the JSON body
// of the status endpoint, served only to callers that passed openHiveRole.
type openGateState struct {
	// Ready is true when /open should hand the browser to the spoke.
	Ready bool `json:"ready"`
	// Upgrading is true while the hub has an upgrade of this hive in flight.
	Upgrading bool `json:"upgrading"`
	// TargetVersion is the version being upgraded to, when known.
	TargetVersion string `json:"targetVersion,omitempty"`
}

// spokeUnavailableStatus reports whether a probe status means "nothing is
// serving this hive right now": 502/503/504 are what a router or ingress
// answers for a host whose backend is missing, not ready or not answering.
//
// Everything else counts as serving, deliberately including 4xx and redirects
// (an OAuth proxy in front of a spoke answers those) and 0, the probe never
// completing. The hub cannot reach every spoke (heartbeat-only clusters are
// firewalled from it), and a gate that read "I could not ask" as "down" would
// hold those users on a waiting page forever. Only a definite answer gates.
func spokeUnavailableStatus(status int) bool {
	switch status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// openGateClient does not follow redirects: a 30x is an answer from something
// that is serving, and following it could leave the spoke's host entirely.
var openGateClient = &http.Client{
	Timeout: openGateProbeTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
	Transport: &http.Transport{
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	},
}

// probeSpokeServing fetches base+openGateProbePath with no credentials and
// returns the HTTP status, or 0 when the request never completed.
func probeSpokeServing(ctx context.Context, base string) int {
	reqCtx, cancel := context.WithTimeout(ctx, openGateProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+openGateProbePath, nil)
	if err != nil {
		return 0
	}
	resp, err := openGateClient.Do(req)
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

// openGateStatus decides whether /open may hand the browser to the spoke at
// base. A hive with an upgrade in flight is not ready whatever the probe says:
// the old pod may still answer for a moment, then disappear under the user.
// The upgrade flag only counts while younger than staleUpgradeTimeout, the
// same bound the stuck-upgrade alert uses, so a flag a failed upgrade left
// behind cannot hold the gate shut.
func (s *HubServer) openGateStatus(ctx context.Context, id, base string) openGateState {
	var (
		upgrading bool
		target    string
	)
	s.mu.RLock()
	for i := range s.registry.Hives {
		h := &s.registry.Hives[i]
		if h.ID != id {
			continue
		}
		if h.Upgrading && !h.UpgradeStartedAt.IsZero() && time.Since(h.UpgradeStartedAt) < staleUpgradeTimeout {
			upgrading = true
			target = h.UpgradeTarget
		}
		break
	}
	s.mu.RUnlock()

	if upgrading {
		return openGateState{Upgrading: true, TargetVersion: target}
	}
	probe := s.openGateProbe
	if probe == nil {
		probe = probeSpokeServing
	}
	return openGateState{Ready: !spokeUnavailableStatus(probe(ctx, base))}
}

// handleOpenGateStatus is what the gate page polls. It answers the same
// question as the gate in handleOpenHive, behind the same access check, and
// checks access BEFORE resolving anything about the hive, so a caller with no
// access gets the same 403 for a hive that exists, one that does not, and one
// that is down.
func (s *HubServer) handleOpenGateStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	if strings.Contains(id, "..") || strings.Contains(id, "/") {
		http.Error(w, `{"error":"invalid hive id"}`, http.StatusBadRequest)
		return
	}
	username := s.getAuthUser(r)
	if username == "" {
		http.Error(w, `{"error":"not authenticated"}`, http.StatusUnauthorized)
		return
	}
	if _, ok := openHiveRole(username, id); !ok {
		http.Error(w, `{"error":"access denied"}`, http.StatusForbidden)
		return
	}
	base := s.openHiveBaseURL(id)
	if base == "" {
		// Nothing to wait for; /open itself explains the missing URL.
		_ = json.NewEncoder(w).Encode(openGateState{Ready: true})
		return
	}
	_ = json.NewEncoder(w).Encode(s.openGateStatus(r.Context(), id, base))
}

// openGatePageData feeds openGatePageTemplate. Every field is escaped by
// html/template for its context (text, attribute or script).
type openGatePageData struct {
	HiveID         string
	Upgrading      bool
	TargetVersion  string
	OpenURL        string
	BypassURL      string
	StatusURL      string
	SupportURL     string
	InitialDelayMs int
	MaxDelayMs     int
	SlowDelayMs    int
	GiveUpAfterMs  int
	BackoffFactor  float64
}

// writeOpenGatePage serves the branded waiting page. It answers 200, not 503:
// the hub's own Ingress intercepts 502/503/504 through the controller's global
// custom-http-errors list and would swap this page for the generic error
// backend's, which is the very thing this page exists to replace.
func (s *HubServer) writeOpenGatePage(w http.ResponseWriter, r *http.Request, id string, st openGateState) {
	openPath := "/api/saas/hives/" + url.PathEscape(id) + "/open"
	// Keep whatever the original /open carried, minus a stale bypass, so the
	// retry is the same navigation the user started.
	q := r.URL.Query()
	q.Del(openGateBypassParam)
	openURL := openPath
	if enc := q.Encode(); enc != "" {
		openURL += "?" + enc
	}
	q.Set(openGateBypassParam, "1")
	support := strings.TrimSpace(os.Getenv(openGateSupportURLEnv))
	if support == "" {
		support = openGateDefaultSupportURL
	}
	data := openGatePageData{
		HiveID:         id,
		Upgrading:      st.Upgrading,
		TargetVersion:  st.TargetVersion,
		OpenURL:        openURL,
		BypassURL:      openPath + "?" + q.Encode(),
		StatusURL:      "/api/saas/hives/" + url.PathEscape(id) + "/open-status",
		SupportURL:     support,
		InitialDelayMs: openGateInitialDelayMs,
		MaxDelayMs:     openGateMaxDelayMs,
		SlowDelayMs:    openGateSlowDelayMs,
		GiveUpAfterMs:  openGateGiveUpAfterMs,
		BackoffFactor:  openGateBackoffFactor,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Content-Security-Policy", openGatePageCSP)
	w.WriteHeader(http.StatusOK)
	if err := openGatePageTemplate.Execute(w, data); err != nil && s.logger != nil {
		s.logger.Warn("open gate: page render failed", "hive", id, "error", err)
	}
}

// openGatePageCSP lets the page run only its own inline script and style and
// talk only to the hub, and keeps it out of frames.
const openGatePageCSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

// openGatePageTemplate is the waiting page. It polls StatusURL, backing off,
// and on ready continues through OpenURL (which re-runs the access check and
// mints a fresh SSO token), carrying the page's fragment along so a deep link
// such as #config/governor/Compliance still lands where it pointed.
var openGatePageTemplate = template.Must(template.New("open-gate").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<title>{{if .Upgrading}}Hive is upgrading{{else}}Hive is starting{{end}}</title>
<style>
*{margin:0;padding:0;box-sizing:border-box}
body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;background:#0d1117;color:#e6edf3;display:flex;justify-content:center;align-items:center;min-height:100vh;padding:24px}
.card{background:#161b22;border:1px solid #30363d;border-radius:12px;padding:40px;max-width:560px;text-align:center}
.bee{font-size:3rem;margin-bottom:16px}
h1{font-size:1.5rem;margin-bottom:12px}
p{color:#8b949e;line-height:1.6;margin-bottom:16px}
code{background:#0d1117;border:1px solid #30363d;border-radius:6px;padding:2px 8px;font-size:0.85rem;color:#f0b429}
.spinner{width:32px;height:32px;border:3px solid #30363d;border-top-color:#f0b429;border-radius:50%;animation:spin .8s linear infinite;margin:8px auto 16px}
@keyframes spin{to{transform:rotate(360deg)}}
.hint{font-size:0.8rem;color:#6e7681}
.stuck{display:none;border-top:1px solid #30363d;margin-top:16px;padding-top:16px}
a{color:#58a6ff}
.btn{display:inline-block;padding:10px 20px;border-radius:8px;text-decoration:none;font-weight:600;font-size:0.9rem;margin:16px 8px 0;border:1px solid #30363d}
</style></head>
<body><div class="card" data-hive="{{.HiveID}}">
<div class="bee">&#128029;</div>
{{if .Upgrading}}<h1>Your hive is upgrading</h1>
<p>{{if .TargetVersion}}It is moving to <code>{{.TargetVersion}}</code>. {{end}}This usually takes a few minutes. You will be taken to it as soon as it is ready.</p>
{{else}}<h1>Your hive is starting</h1>
<p>It is restarting or not answering yet. You will be taken to it as soon as it is ready.</p>
{{end}}<div class="spinner" aria-hidden="true"></div>
<p class="hint" id="gate-next" role="status">Checking again shortly.</p>
<div class="stuck" id="gate-stuck">
<p>This is taking longer than expected and your hive is still not up. It will keep checking, but you may want to tell the hive operator.</p>
<a class="btn" href="{{.SupportURL}}" target="_blank" rel="noopener">Contact the operator</a>
</div>
<a class="btn" href="{{.BypassURL}}">Open anyway</a>
<a class="btn" href="/dashboard">Back to the hub</a>
</div>
<script>
(function(){
  var statusURL = {{.StatusURL}}, openURL = {{.OpenURL}};
  var delay = {{.InitialDelayMs}}, maxDelay = {{.MaxDelayMs}}, slowDelay = {{.SlowDelayMs}};
  var giveUpAfter = {{.GiveUpAfterMs}}, factor = {{.BackoffFactor}};
  var started = Date.now();
  var next = document.getElementById('gate-next');
  function go(){ window.location.replace(openURL + (window.location.hash || '')); }
  function schedule(){
    var waited = Date.now() - started;
    if (waited >= giveUpAfter) {
      document.getElementById('gate-stuck').style.display = 'block';
      delay = slowDelay;
    }
    next.textContent = 'Checking again in ' + Math.round(delay / 1000) + 's.';
    setTimeout(check, delay);
    if (waited < giveUpAfter) delay = Math.min(Math.round(delay * factor), maxDelay);
  }
  function check(){
    fetch(statusURL, {credentials: 'same-origin', cache: 'no-store'})
      .then(function(res){
        // 401/403 mean the hub session lapsed or access was removed; /open
        // itself explains either, so hand over rather than poll forever.
        if (res.status === 401 || res.status === 403) { go(); return {handedOff: true}; }
        return res.ok ? res.json() : {};
      })
      .then(function(st){
        if (st.handedOff) return;
        if (st.ready) { go(); return; }
        schedule();
      })
      .catch(function(){ schedule(); });
  }
  schedule();
})();
</script>
</body></html>`))
