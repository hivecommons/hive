package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// renderContributeOnboarding renders /contribute for s with the given Host
// and X-Forwarded-Proto, and returns the whole page plus its Onboarding tab.
func renderContributeOnboarding(t *testing.T, s *Server, host, proto string) (page, onboarding string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/contribute", nil)
	if host != "" {
		req.Host = host
	}
	if proto != "" {
		req.Header.Set("X-Forwarded-Proto", proto)
	}
	rec := httptest.NewRecorder()
	s.handleContributeLanding(rec, req)
	page = rec.Body.String()
	start := strings.Index(page, `id="tab-onboarding"`)
	if start < 0 {
		t.Fatal("rendered page has no Onboarding tab panel")
	}
	onboarding = page[start:]
	if end := strings.Index(onboarding, `<div class="tab-panel" `); end > 0 {
		onboarding = onboarding[:end]
	}
	return page, onboarding
}

// Off by default (#28307): a hive that has not turned it on shows the page as
// before, with "How it works" over the terminal steps and nothing anywhere on
// the page or in its source that names Forager.
func TestContributeForagerLaunchOffByDefault(t *testing.T) {
	if (config.DashboardConfig{}).ForagerLaunch {
		t.Fatal("dashboard.forager_launch must default to off")
	}
	s := newFullServer(t)
	if s.deps.Config.Dashboard.ForagerLaunch {
		t.Fatal("a hive's loaded config turned dashboard.forager_launch on by itself")
	}
	page, onboarding := renderContributeOnboarding(t, s, "hive.example", "https")
	if !strings.Contains(onboarding, "<div class=\"steps\">\n<h3>How it works</h3>\n") {
		t.Error("the terminal steps lost their \"How it works\" heading while the setting is off")
	}
	lower := strings.ToLower(page)
	for _, bad := range []string{"forager", "launch in browser", contributeStepsHeadingForager, "{{forager_launch_section}}", "{{onboarding_steps_heading}}"} {
		if strings.Contains(lower, strings.ToLower(bad)) {
			t.Errorf("with the setting off the page contains %q", bad)
		}
	}
}

// On, the section sits between the accepted-models notice and the terminal
// steps, names this hive in its forager:// link, and carries the alpha mark,
// the testing sentence, the install steps, the Podman/Docker note and the
// Mac and Windows sentence.
func TestContributeForagerLaunchOn(t *testing.T) {
	s := newFullServer(t)
	s.deps.Config.Hub.ContributeAllowModels = []string{"/claude-opus-5/"}
	s.deps.Config.Hub.ContributeRejectUnknownModels = true
	s.deps.Config.Hub.ContributeAcceptedModelNames = []string{"Claude Opus 5"}
	s.deps.Config.Dashboard.ForagerLaunch = true
	_, onboarding := renderContributeOnboarding(t, s, "bees.example:8443", "https")

	for _, want := range []string{
		`<section id="forager-launch"`,
		`Use Forager in your browser <span class="fl-alpha">Alpha</span>`,
		`This is an early version that is still being tested. Something not working? <a href="https://github.com/hivecommons/forager/issues" target="_blank" rel="noopener">Tell us</a>.`,
		`href="forager://hive/https%3A%2F%2Fbees.example%3A8443">Launch in browser</a>`,
		`>Get Forager</button>`,
		`aria-controls="forager-launch-steps"`,
		`Did Forager not open? Then it is not installed on this computer yet.`,
		`curl -fsSL https://raw.githubusercontent.com/hivecommons/forager/main/scripts/install.sh | bash`,
		`Come back to this page and press <strong>Launch in browser</strong> again.`,
		`Forager also needs Podman or Docker.`,
		`href="https://github.com/hivecommons/forager/releases"`,
		`'Forager runs on Linux for now. On '+(other==='Mac'?'a Mac':'Windows')+', use the terminal commands below.'`,
		"<div class=\"steps\">\n<h3>Or use a terminal</h3>\n",
	} {
		if !strings.Contains(onboarding, want) {
			t.Errorf("Onboarding tab missing %q", want)
		}
	}
	if strings.Contains(onboarding, "<h3>How it works</h3>") {
		t.Error("the terminal steps still say \"How it works\" under the Forager section")
	}
	notice, section, steps := strings.Index(onboarding, `id="onboarding-accepted-models"`), strings.Index(onboarding, `id="forager-launch"`), strings.Index(onboarding, `<div class="steps">`)
	if notice < 0 || section < 0 || steps < 0 || !(notice < section && section < steps) {
		t.Errorf("the Forager section must sit between the accepted-models notice and the steps (notice %d, section %d, steps %d)", notice, section, steps)
	}
	// The terminal commands stay as they are.
	if !strings.Contains(onboarding, `id="copy-cmds"`) || !strings.Contains(onboarding, `id="client-tiles"`) || !strings.Contains(onboarding, `id="os-select"`) {
		t.Error("the terminal steps lost their commands, tool tiles or OS selector")
	}
}

// The link names only the hive: an http hive gets an http address, and the
// link carries no token, registration code or name.
func TestContributeForagerLaunchLinkNamesOnlyTheHive(t *testing.T) {
	s := newFullServer(t)
	s.deps.Config.Dashboard.ForagerLaunch = true
	s.deps.Config.Dashboard.AuthToken = "secret-dashboard-token"
	_, onboarding := renderContributeOnboarding(t, s, "hive.lan:3001", "")
	const want = `href="forager://hive/http%3A%2F%2Fhive.lan%3A3001"`
	if !strings.Contains(onboarding, want) {
		t.Fatalf("Onboarding tab missing %s", want)
	}
	start := strings.Index(onboarding, `href="forager://`)
	link := onboarding[start+len(`href="`):]
	link = link[:strings.Index(link, `"`)]
	for _, bad := range []string{"token", "secret", "registration", "?", "&"} {
		if strings.Contains(link, bad) {
			t.Errorf("link %q carries %q", link, bad)
		}
	}
}

// A hostile Host header cannot break out of the link: the host is filtered as
// it is for HIVE_HUB, and the link escapes whatever is left.
func TestContributeForagerLaunchHostileHost(t *testing.T) {
	s := newFullServer(t)
	s.deps.Config.Dashboard.ForagerLaunch = true
	_, onboarding := renderContributeOnboarding(t, s, `evil.example"><script>alert(1)</script>`, "https")
	start := strings.Index(onboarding, `href="forager://hive/`)
	if start < 0 {
		t.Fatal("no Forager link rendered")
	}
	link := onboarding[start+len(`href="`):]
	link = link[:strings.Index(link, `"`)]
	for i := len("forager://hive/"); i < len(link); i++ {
		c := link[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.IndexByte("%-._~", c) >= 0) {
			t.Fatalf("link %q has unescaped byte %q", link, c)
		}
	}
	if strings.Contains(onboarding, "<script>alert(1)") {
		t.Fatal("the hostile host reached the page unescaped")
	}
}

func TestForagerLaunchLinkEncoding(t *testing.T) {
	for in, want := range map[string]string{
		"https://hub.example/bees": "forager://hive/https%3A%2F%2Fhub.example%2Fbees",
		"http://a b/\"<x>&y":       "forager://hive/http%3A%2F%2Fa%20b%2F%22%3Cx%3E%26y",
		"https://A-z_0.9~":         "forager://hive/https%3A%2F%2FA-z_0.9~",
	} {
		if got := foragerLaunchLink(in); got != want {
			t.Errorf("foragerLaunchLink(%q) = %q, want %q", in, got, want)
		}
	}
	if got := foragerHiveAddress("ws", "h:1"); got != "http://h:1" {
		t.Errorf("ws hive address = %q", got)
	}
	if got := foragerHiveAddress("wss", "h"); got != "https://h" {
		t.Errorf("wss hive address = %q", got)
	}
}

// An owner turns it on and off through PUT /api/config/dashboard (the
// endpoint Settings → Dashboard and the admin MCP dashboard.forager_launch
// write through); the next page load follows without a restart, and the
// change is audited by name.
func TestDashboardSettingsAPIForagerLaunch(t *testing.T) {
	s := govServer(t)
	read := func() bool {
		t.Helper()
		get := doOwnerGet(s, "/api/config/dashboard")
		if get.Code != http.StatusOK {
			t.Fatalf("GET = %d: %s", get.Code, get.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(get.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode GET: %v", err)
		}
		v, ok := payload["forager_launch"].(bool)
		if !ok {
			t.Fatalf("GET /api/config/dashboard has no forager_launch boolean: %v", payload["forager_launch"])
		}
		return v
	}
	if read() {
		t.Fatal("forager_launch reads on by default")
	}
	if put := doPut(s, "/api/config/dashboard", map[string]any{"forager_launch": true}); put.Code != http.StatusOK {
		t.Fatalf("PUT on = %d: %s", put.Code, put.Body.String())
	}
	if !read() || !s.foragerLaunchEnabled() {
		t.Fatal("saving forager_launch on did not turn it on")
	}
	if _, onboarding := renderContributeOnboarding(t, s, "hive.example", "https"); !strings.Contains(onboarding, `id="forager-launch"`) {
		t.Fatal("the contributor page did not follow the saved setting")
	}
	var found bool
	for _, e := range s.audit.RecentWithPrefixSince(time.Now().Add(-time.Minute), "config_dashboard_settings") {
		found = found || strings.Contains(e.Detail, "forager_launch=true")
	}
	if !found {
		t.Fatal("turning forager_launch on left no audit entry naming it")
	}
	// A PUT that omits it leaves it alone.
	if put := doPut(s, "/api/config/dashboard", map[string]any{"subscription_gauge_header": true}); put.Code != http.StatusOK {
		t.Fatalf("partial PUT = %d: %s", put.Code, put.Body.String())
	}
	if !read() {
		t.Fatal("a PUT that omits forager_launch turned it off")
	}
	if put := doPut(s, "/api/config/dashboard", map[string]any{"forager_launch": false}); put.Code != http.StatusOK {
		t.Fatalf("PUT off = %d: %s", put.Code, put.Body.String())
	}
	if read() {
		t.Fatal("saving forager_launch off left it on")
	}
	if _, onboarding := renderContributeOnboarding(t, s, "hive.example", "https"); strings.Contains(strings.ToLower(onboarding), "forager") {
		t.Fatal("the contributor page still shows Forager after it was turned off")
	}
}

// Only an owner may change it.
func TestDashboardSettingsAPIForagerLaunchOwnerOnly(t *testing.T) {
	s := govServer(t)
	for _, role := range []string{config.RoleReadWrite, config.RoleMerger, config.RoleRead} {
		rec := doPutAsRole(s, "/api/config/dashboard", role, map[string]any{"forager_launch": true})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s PUT = %d, want 403", role, rec.Code)
		}
	}
	if s.deps.Config.Dashboard.ForagerLaunch {
		t.Fatal("a non-owner turned dashboard.forager_launch on")
	}
}

// Through the admin MCP server: a member is refused at the preview, an
// owner's confirmation turns the section on, settings_read reports the same
// value the dashboard shows, and the contributor page follows.
func TestAdminMCPForagerLaunchOwnerOnly(t *testing.T) {
	t.Setenv("HIVE_ADMIN_MCP_ENABLE_WRITES", "1")
	t.Setenv("HIVE_ADMIN_MCP_PENDING_FILE", t.TempDir()+"/pending.json")
	srv := newFullServer(t)
	srv.authToken = "secret"
	h := srv.authenticate(srv.roleEnforcement(srv.securityHeaders(srv.mux)))
	member := adminMCPAs(t, h, map[string]string{"X-Hive-User": "alice", "X-Hive-Role": config.RoleReadWrite, proxyAuthHeader: "secret"})
	owner := adminMCPAs(t, h, map[string]string{"Authorization": "Bearer secret"})
	const preview = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"dashboard.forager_launch","args":{"enabled":true}}}}`
	confirm := func(id string) string {
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_confirm","arguments":{"confirmation_id":"` + id + `"}}}`
	}
	if got := member(preview); !strings.Contains(got, "owner access required") || strings.Contains(got, "confirmation_id") {
		t.Fatalf("member preview = %s", got)
	}
	if srv.deps.Config.Dashboard.ForagerLaunch {
		t.Fatal("a member's preview turned the Forager section on")
	}
	got := owner(confirm(confirmationID(t, owner(preview))))
	if !strings.Contains(got, `"write_result"`) || !strings.Contains(got, `"after":{"dashboard.forager_launch":true}`) {
		t.Fatalf("owner confirm = %s", got)
	}
	if !srv.deps.Config.Dashboard.ForagerLaunch {
		t.Fatal("owner confirmation did not turn the Forager section on")
	}
	read := owner(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"settings_read","arguments":{"section":"dashboard"}}}`)
	if !strings.Contains(read, `forager_launch`) {
		t.Fatalf("settings_read dashboard does not report forager_launch: %s", read)
	}
	if _, onboarding := renderContributeOnboarding(t, srv, "hive.example", "https"); !strings.Contains(onboarding, `id="forager-launch"`) {
		t.Fatal("the contributor page did not follow the MCP change")
	}
}
