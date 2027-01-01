package dashboard

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/deliveryhealth"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/keystore"
)

// TestMain isolates the dashboard test suite from the real internet.
//
// Why this exists: the device-flow login and contributor-API handlers resolve
// their endpoints through GitHubConfig.OAuthBaseURL/OAuthAPIURL, which are
// hardcoded to public github.com so that GHE hives still authenticate against a
// github.com identity (see the comment on OAuthBaseURL). Because those methods
// ignored their receiver, tests in auth_deviceflow_coverage_test.go and
// api_contribute_v1_coverage_test.go that carefully pointed
// Config.GitHub.BaseURL/APIURL at an httptest server had those URLs silently
// discarded, and every run POSTed to the REAL
// https://github.com/login/device/code.
//
// That made ~15 tests fail permanently (GitHub answers 404 for a test client
// ID), which aborted the `go test -coverprofile` step in coverage-hourly.yml
// before the per-package floor check ever ran — so the coverage gate had never
// executed. It also burned real github.com rate limit, shared with production
// hives, on every scheduled run.
//
// The fix has two halves. GitHubConfig grew OAuth*URLOverride fields (yaml:"-",
// settable only from Go) that tests point at an httptest server. This TestMain
// is the backstop: it replaces the default transport's DialContext so any
// attempt to open a connection to a host that is not loopback fails loudly with
// a descriptive error, instead of quietly succeeding against a real service.
// A new test that forgets the override therefore fails in CI rather than
// leaking traffic — the same "make it impossible, don't rely on discipline"
// posture as TestMain in pkg/hub (#2287).
func TestMain(m *testing.M) {
	testutil.RefuseInAgentPane()
	// Belt and braces: proxy env vars could otherwise route a dial that looks
	// like loopback to an external proxy.
	for _, v := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		os.Unsetenv(v)
	}

	// Keep any real tmux call off the caller's server (hivecommons/hive#24860).
	os.Unsetenv("HIVE_AGENT_SESSION")
	testutil.IsolateTmux()

	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		panic("dashboard TestMain: http.DefaultTransport is not *http.Transport; " +
			"the outbound-network guard cannot be installed")
	}
	guarded := tr.Clone()
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	guarded.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !isLoopbackAddr(addr) {
			return nil, fmt.Errorf(
				"dashboard tests must not reach the network: blocked dial to %q. "+
					"Point Config.GitHub.OAuthBaseURLOverride/OAuthAPIURLOverride at an "+
					"httptest server instead of relying on the real github.com endpoints",
				addr)
		}
		return dialer.DialContext(ctx, network, addr)
	}
	http.DefaultTransport = guarded
	http.DefaultClient.Transport = guarded
	// validateGitHubToken dials through its own pinned transport (#19221);
	// route its final connect through the same guard.
	githubTokenDial = guarded.DialContext

	// Filesystem counterpart of the network guard above: newAuditLog wires a
	// lumberjack writer at the package-level auditLogPath (/data/audit.jsonl)
	// whenever /data exists. On a live hive host that is the REAL audit log —
	// observed as ~450 "audit log write failed ... permission denied" rotation
	// attempts against /data/audit.jsonl during a plain `go test ./pkg/dashboard`
	// run, and on a host where the test uid CAN write, test entries would be
	// interleaved into (and rotate away) production audit data. Point the path
	// at a per-run temp file before any test constructs a server. Tests that
	// need specific on-disk content already use loadFromDiskPath with their
	// own files, so none depend on the production default.
	testDataDir, err := os.MkdirTemp("", "dashboard-test-data-")
	if err != nil {
		panic("dashboard TestMain: cannot create temp data dir: " + err.Error())
	}
	setAuditLogPathForTest(filepath.Join(testDataDir, "audit.jsonl"))
	contribAuditDirPath = filepath.Join(testDataDir, "contrib-audit")
	// The contributor MCP kill switches (#29363) are restored from the data
	// volume by every server; tests that throw one use their own file.
	setContributorKillSwitchPathForTest(filepath.Join(testDataDir, "contributor-kill-switch.json"))
	// The first-delivery marker (#23269) lives on the data volume too; a
	// test delivery must never write the REAL one on a hive host.
	webhookDeliveredState.path = filepath.Join(testDataDir, "github-webhook-delivered")
	// Prompt save/bake/import all persist templates through this one seam. Keep
	// the production default in api.go, but point package tests at this run's
	// private directory before any test can construct a dashboard server.
	promptTemplateSaveDir = filepath.Join(testDataDir, "policies")
	// The request log and the output log sources (#11944) default to
	// /data/.hive/logs, which on a hive host is the REAL directory.
	outputLogDir = func() string { return filepath.Join(testDataDir, "logs") }
	promptTemplateOverrideDir = filepath.Join(testDataDir, "policy-overrides")
	// Disk counterpart: the data_disk health check samples the REAL /data on
	// a live hive host or CI runner, which may legitimately sit above a
	// threshold and would turn every HealthSummary "ok" assertion in this
	// suite into a function of the host's free space. Pin a healthy fixture;
	// health_disk_test.go overrides the seam per test to drive the thresholds.
	dataDiskUsageFn = func() (dataDiskUsage, bool) {
		return dataDiskUsage{Path: dataVolumePath, TotalBytes: 100 << 30, UsedBytes: 10 << 30}, true
	}
	// Likewise the uid_isolation check (#11713) reads ambient HIVE_* env and
	// the serviceaccount mount; a CI runner inside a hive pod has both.
	uidIsolationExpectedFn = func() bool { return false }
	// The notification_delivery check (#26056) reads a process-wide registry
	// that any test driving a chat service or notifier records into; pin it
	// empty so HealthSummary assertions do not depend on test order.
	deliveryHealthSnapshotFn = func() []deliveryhealth.Backend { return nil }
	// And the at-rest keystore (hive#18214): keystore.Active() builds its
	// provider ONCE per process from the ambient env, and HIVE_HEARTBEAT_KEY
	// alone turns sealing on. Tests here t.Setenv that key (npsRelayServer),
	// so whichever test touched a secret file first decided, for the rest of
	// the run, whether every later secret file was written plaintext or as a
	// hive-enc:v1 envelope; tests that read those files raw then failed
	// depending on -shuffle order (hive#18227). Pin plaintext so the result
	// never depends on order or on a runner's env; a test that needs sealing
	// installs its own provider with keystore.SetActive and restores nil.
	keystore.SetActive(nil)
	// The shared GitHub pacer spaces /search calls 2s apart in real time, even
	// for test clients on an httptest server (#28512). Setting
	// HIVE_GITHUB_SEARCH_MIN_GAP here would come too late: the pacer reads it
	// during package initialization (#21154; pkg/dashboard/collect's TestMain
	// does the same).
	restoreSearchGap := ghpkg.SetSearchMinGapForTest(0)

	code := m.Run()
	restoreSearchGap()
	os.RemoveAll(testDataDir)
	os.Exit(testutil.FinishTmuxProbe(code))
}

// isLoopbackAddr reports whether a dial target is a loopback host, i.e. an
// httptest server. Hostnames other than "localhost" are rejected outright
// rather than resolved: a DNS lookup is itself outbound traffic, and a name
// that resolves to 127.0.0.1 today could resolve elsewhere tomorrow.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
