package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
)

const relayTestGitHubToken = "ghs_SHOULD_NEVER_APPEAR"

type fakeReadRelay struct {
	enrolled []string
	scopes   [][]string
	released int
	err      error
}

func (f *fakeReadRelay) EnrollScoped(agentName string, repos []string) (string, []byte, func(), error) {
	f.scopes = append(f.scopes, repos)
	if f.err != nil {
		return "", nil, nil, f.err
	}
	f.enrolled = append(f.enrolled, agentName)
	return "https://hive-sandbox:kickkey@hive.ns.svc:18445", []byte("-----BEGIN CERTIFICATE-----\nX\n-----END CERTIFICATE-----\n"), func() { f.released++ }, nil
}

func TestSandboxReadEnvCarriesNoGitHubToken(t *testing.T) {
	env := sandboxReadEnv("https://hive-sandbox:kickkey@hive.ns.svc:18445", "/workspace/.hive/github-read-ca.pem", []string{"internal.example"})
	for k, v := range env {
		if strings.Contains(v, relayTestGitHubToken) || (strings.Contains(strings.ToUpper(k), "TOKEN") && !(k == "GH_TOKEN" && v == sandboxReadGHPlaceholder)) {
			t.Errorf("env %s=%s looks like a GitHub credential", k, v)
		}
	}
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "SSL_CERT_FILE", "GIT_SSL_CAINFO", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"} {
		if env[k] == "" {
			t.Errorf("env %s missing", k)
		}
	}
	if !strings.Contains(env["NO_PROXY"], ".svc") || !strings.Contains(env["NO_PROXY"], "internal.example") {
		t.Errorf("NO_PROXY = %q", env["NO_PROXY"])
	}
	if _, ok := env["HTTP_PROXY"]; ok {
		t.Error("plain HTTP must not be proxied")
	}
	if !strings.HasPrefix(env["HTTPS_PROXY"], "https://") {
		t.Errorf("HTTPS_PROXY = %q, want an https:// proxy URL so the key is not sent in cleartext", env["HTTPS_PROXY"])
	}
	if env["GIT_CONFIG_KEY_0"] != "http.proxySSLCAInfo" || env["GIT_CONFIG_VALUE_0"] != env["GIT_SSL_CAINFO"] {
		t.Errorf("git must verify the https proxy against the hive CA bundle: %v", env)
	}
}

func TestMergeSandboxEnvKeepsJobGitConfig(t *testing.T) {
	base := map[string]string{"GIT_CONFIG_COUNT": "2", "GIT_CONFIG_KEY_0": "a.b", "GIT_CONFIG_VALUE_0": "c"}
	got := mergeSandboxEnv(base, sandboxReadEnv("https://u:k@h:1", "/ca.pem", nil))
	if got["GIT_CONFIG_COUNT"] != "2" || got["GIT_CONFIG_KEY_0"] != "a.b" {
		t.Fatalf("the relay overwrote the Job's git config: %v", got)
	}
	if got["HTTPS_PROXY"] == "" {
		t.Fatal("the proxy env must still be applied")
	}
}

func TestEnrollGitHubReadRelayOffByDefault(t *testing.T) {
	e := &SandboxExecutor{}
	env, release, _ := e.enrollGitHubReadRelay(SandboxKickSpec{Agent: "deps", Runtime: config.SandboxRuntimeJob}, t.TempDir())
	release()
	if env != nil {
		t.Fatalf("no relay configured but env = %v", env)
	}
}

func TestEnrollGitHubReadRelayOnlyForJobRuntime(t *testing.T) {
	relay := &fakeReadRelay{}
	e := &SandboxExecutor{GitHubReadRelay: relay}
	for _, rt := range []string{"", config.SandboxRuntimePodman, config.SandboxRuntimeOpenShell, config.SandboxRuntimeSubstrate} {
		env, release, _ := e.enrollGitHubReadRelay(SandboxKickSpec{Agent: "deps", Runtime: rt}, t.TempDir())
		release()
		if env != nil {
			t.Errorf("runtime %q must not be routed through the relay", rt)
		}
	}
	if len(relay.enrolled) != 0 {
		t.Fatalf("relay enrolled %v for non-Job runtimes", relay.enrolled)
	}
}

func TestEnrollGitHubReadRelayJobRuntime(t *testing.T) {
	relay := &fakeReadRelay{}
	e := &SandboxExecutor{GitHubReadRelay: relay}
	ws := t.TempDir()
	env, release, _ := e.enrollGitHubReadRelay(SandboxKickSpec{Agent: "deps", Runtime: config.SandboxRuntimeJob}, ws)
	if env["HTTPS_PROXY"] == "" || env["SSL_CERT_FILE"] != "/workspace/.hive/github-read-ca.pem" {
		t.Fatalf("env = %v", env)
	}
	if _, err := os.Stat(filepath.Join(ws, ".hive", "github-read-ca.pem")); err != nil {
		t.Fatalf("CA bundle not written: %v", err)
	}
	if relay.released != 0 {
		t.Fatal("key released before the kick ended")
	}
	release()
	if relay.released != 1 {
		t.Fatal("key not released when the kick ended")
	}
}

func TestEnrollGitHubReadRelayFailureIsNotFatal(t *testing.T) {
	e := &SandboxExecutor{GitHubReadRelay: &fakeReadRelay{err: errors.New("boom")}}
	env, release, failed := e.enrollGitHubReadRelay(SandboxKickSpec{Agent: "deps", Runtime: config.SandboxRuntimeJob}, t.TempDir())
	release()
	if !failed {
		t.Fatal("a failed enrollment must be reported so the Job gets the relay-unavailable notice")
	}
	if env != nil {
		t.Fatalf("env = %v, want none so the kick runs as before", env)
	}
}

func TestSandboxKickAdvertisesEnrolledGitHubReadRelay(t *testing.T) {
	for _, tc := range []struct {
		name    string
		runtime string
		relay   *fakeReadRelay
		want    bool
	}{
		{name: "enrolled", runtime: config.SandboxRuntimeJob, relay: &fakeReadRelay{}, want: true},
		{name: "enrollment failed", runtime: config.SandboxRuntimeJob, relay: &fakeReadRelay{err: errors.New("relay unavailable")}},
		{name: "disabled", runtime: config.SandboxRuntimeJob},
		{name: "other runtime", runtime: config.SandboxRuntimePodman, relay: &fakeReadRelay{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launcher := &envCaptureLauncher{}
			exec := &SandboxExecutor{Runner: &sandboxFakeRunner{}, Launcher: launcher, Logger: discardLogger()}
			if tc.relay != nil {
				exec.GitHubReadRelay = tc.relay
			}
			res, err := exec.Run(context.Background(), SandboxKickSpec{
				Agent: "reviewer", AgentConfig: configSnapshot{Backend: "claude"}, Message: "Review the queue.",
				Org: "o", Repo: "r", WorkspaceDir: t.TempDir(), Image: "agent-image", Runtime: tc.runtime,
			})
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(res.Workspace, sandboxPromptRelPath))
			if err != nil {
				t.Fatal(err)
			}
			prompt := string(data)
			if got := strings.Contains(prompt, `curl -fsS --proxy-cacert "$SSL_CERT_FILE"`); got != tc.want {
				t.Errorf("prompt advertises relay = %v, want %v", got, tc.want)
			}
			wantDown := tc.name == "enrollment failed"
			if got := strings.Contains(prompt, "[hive:sandbox-github-relay-unavailable]"); got != wantDown {
				t.Errorf("prompt reports relay unavailable = %v, want %v", got, wantDown)
			}
			wantUnauth := tc.runtime == config.SandboxRuntimeJob && !tc.want && !wantDown
			if got := strings.Contains(prompt, "[hive:sandbox-github-unauthenticated]"); got != wantUnauth {
				t.Errorf("prompt explains unauthenticated gh = %v, want %v", got, wantUnauth)
			}
			if got := launcher.spec.Env["HTTPS_PROXY"] != ""; got != tc.want {
				t.Errorf("launch has relay proxy = %v, want %v", got, tc.want)
			}
			if strings.Contains(prompt, "kickkey") || !strings.HasSuffix(prompt, "Review the queue.") {
				t.Error("prompt exposed the relay key or lost the original task")
			}
			if tc.want && (launcher.spec.Env["SSL_CERT_FILE"] == "" || tc.relay.released != 1) {
				t.Error("enrolled kick must have the CA bundle path and release its relay key")
			}
		})
	}
}

func TestMergeSandboxEnvDoesNotMutateInputs(t *testing.T) {
	base := map[string]string{"A": "1"}
	out := mergeSandboxEnv(base, map[string]string{"B": "2"})
	if len(base) != 1 || out["A"] != "1" || out["B"] != "2" {
		t.Fatalf("base=%v out=%v", base, out)
	}
	if got := mergeSandboxEnv(nil, nil); got != nil {
		t.Fatalf("merge of nothing = %v", got)
	}
}

// The relay is installed through crux.Host like every other host capability
// (no type assertion in boot).
func TestManagerSetSandboxGitHubReadRelayInstallsAndClears(t *testing.T) {
	m := &Manager{}
	var host crux.Host = m
	relay := &fakeReadRelay{}
	noProxy := []string{"internal.example"}
	host.SetSandboxGitHubReadRelay(relay, noProxy)
	noProxy[0] = "mutated.example"

	in := m.sandboxReadRelay.cur.Load()
	if in == nil || in.relay != SandboxGitHubReadRelay(relay) {
		t.Fatal("relay was not installed")
	}
	if len(in.noProxy) != 1 || in.noProxy[0] != "internal.example" {
		t.Fatalf("noProxy = %v; the caller's slice must be copied", in.noProxy)
	}
	host.SetSandboxGitHubReadRelay(nil, []string{"ignored.example"})
	if m.sandboxReadRelay.cur.Load() != nil {
		t.Fatal("a nil relay must switch the feature off")
	}
}

func TestSandboxReadScopeReposIsTheKicksOwnRepoOnly(t *testing.T) {
	if got := sandboxReadScopeRepos(SandboxKickSpec{Org: "torch-spyre", Repo: "spyre-inference"}); len(got) != 1 || got[0] != "torch-spyre/spyre-inference" {
		t.Fatalf("scope = %v, want the kick's own repo", got)
	}
	for _, spec := range []SandboxKickSpec{{Org: "o"}, {Repo: "r"}, {Org: "o", Repo: "r", ForgeBaseURL: "https://git.example"}} {
		if got := sandboxReadScopeRepos(spec); len(got) != 0 {
			t.Fatalf("scope for %+v = %v, want none (public only)", spec, got)
		}
	}
}

func TestSandboxReadCABundleKeepsSystemRoots(t *testing.T) {
	dir := t.TempDir()
	roots := filepath.Join(dir, "roots.pem")
	if err := os.WriteFile(roots, []byte("SYSTEM-ROOTS\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := string(sandboxReadCABundle([]byte("RELAY-CA"), []string{filepath.Join(dir, "missing.pem"), roots}))
	if got != "RELAY-CA\nSYSTEM-ROOTS\n" {
		t.Fatalf("bundle = %q, want relay CA then system roots", got)
	}
	if got := string(sandboxReadCABundle([]byte("RELAY-CA"), nil)); got != "RELAY-CA" {
		t.Fatalf("no system roots: bundle = %q, want the relay CA alone", got)
	}
}

func TestSandboxReadPlainCurlTrustsRelayProxyWithoutFlags(t *testing.T) {
	ws := t.TempDir()
	if err := writeSandboxReadCA(ws, []byte("RELAY-CA\n")); err != nil {
		t.Fatal(err)
	}
	rc, err := os.ReadFile(filepath.Join(ws, ".hive", "curl", ".curlrc"))
	if err != nil {
		t.Fatalf("no .curlrc for curl: %v", err)
	}
	if want := `proxy-cacert = "/workspace/.hive/github-read-ca.pem"`; !strings.Contains(string(rc), want) {
		t.Fatalf(".curlrc = %q, want %s", rc, want)
	}
	env := sandboxReadEnv("https://u:k@h:1", "/workspace/.hive/github-read-ca.pem", nil)
	if env["CURL_HOME"] != "/workspace/.hive/curl" {
		t.Fatalf("CURL_HOME = %q, want the directory holding that .curlrc", env["CURL_HOME"])
	}
	bundle, _ := os.ReadFile(filepath.Join(ws, ".hive", "github-read-ca.pem"))
	if !strings.HasPrefix(string(bundle), "RELAY-CA\n") {
		t.Fatalf("bundle = %q, want the relay CA first", bundle)
	}
	for _, k := range []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "GIT_SSL_CAINFO", "NODE_EXTRA_CA_CERTS"} {
		if env[k] != "/workspace/.hive/github-read-ca.pem" {
			t.Errorf("%s = %q, want the bundle", k, env[k])
		}
	}
}
