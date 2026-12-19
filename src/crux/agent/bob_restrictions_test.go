package agent

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/hivecommons/hive/crux/bobguard"
	"github.com/hivecommons/hive/crux/config"
)

func TestBobMCPConfigNeverWritesSecrets(t *testing.T) {
	t.Setenv(BobHostStateBypassEnv, "")
	conns := []config.ConnectionConfig{
		{Name: "jenkins", Type: "mcp", URI: "stdio:///usr/local/bin/mcp-jenkins --stdio",
			Auth: &config.ConnectionAuth{Type: "env", EnvVar: "JENKINS_TOKEN"}},
		{Name: "tekton", Type: "mcp", URI: "https://tekton.example/mcp",
			Auth: &config.ConnectionAuth{Type: "env", EnvVar: "TEKTON_TOKEN"}},
		{Name: "leaky", Type: "mcp", URI: "https://user:pw@leak.example/mcp"},
		{Name: "api", Type: "api", URI: "https://api.example"},
	}
	t.Setenv("JENKINS_TOKEN", "s3cret-j")
	t.Setenv("TEKTON_TOKEN", "s3cret-t")
	data, err := bobMCPConfig(conns, bobRestrictionsFor(nil))
	if err != nil {
		t.Fatal(err)
	}
	out := string(data)
	for _, bad := range []string{"s3cret-j", "s3cret-t", "pw@", "leaky", "api.example"} {
		if strings.Contains(out, bad) {
			t.Errorf("mcp.json contains %q:\n%s", bad, out)
		}
	}
	var parsed struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.MCPServers["jenkins"]["command"] != "/usr/local/bin/mcp-jenkins" {
		t.Errorf("jenkins server = %v", parsed.MCPServers["jenkins"])
	}
	headers, _ := parsed.MCPServers["tekton"]["headers"].(map[string]any)
	if headers["Authorization"] != "Bearer ${env:TEKTON_TOKEN}" {
		t.Errorf("tekton headers = %v", headers)
	}
}

func TestBobRestrictionsTranslateToolRules(t *testing.T) {
	t.Setenv(BobHostStateBypassEnv, "")
	r := bobRestrictionsFor(&config.ToolsConfig{Rules: []config.ToolRule{
		{Pattern: "Bash(kubectl delete:*)", Action: "deny"},
		{Pattern: "mcp__jenkins__delete_job", Action: "deny"},
		{Pattern: "mcp__tekton", Action: "deny"},
		{Pattern: "mcp__jenkins__get_build", Action: "allow"},
	}})
	for _, want := range []string{"kubectl delete", "sudo", "rpm-ostree"} {
		if !bobListHas(r.DeniedCommands, want) {
			t.Errorf("DeniedCommands %v missing %q", r.DeniedCommands, want)
		}
	}
	data, err := bobMCPConfig([]config.ConnectionConfig{
		{Name: "jenkins", Type: "mcp", URI: "https://j.example/mcp"},
		{Name: "tekton", Type: "mcp", URI: "https://t.example/mcp"},
	}, r)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if got := parsed.MCPServers["jenkins"]["disabledTools"]; got == nil {
		t.Errorf("jenkins disabledTools missing: %v", parsed.MCPServers["jenkins"])
	}
	if got := parsed.MCPServers["jenkins"]["alwaysAllow"]; got == nil {
		t.Errorf("jenkins alwaysAllow missing: %v", parsed.MCPServers["jenkins"])
	}
	if parsed.MCPServers["tekton"]["disabled"] != true {
		t.Errorf("tekton not disabled: %v", parsed.MCPServers["tekton"])
	}
}

func TestBobHostStateBypass(t *testing.T) {
	t.Setenv(BobHostStateBypassEnv, "1")
	if r := bobRestrictionsFor(nil); len(r.DeniedCommands) != 0 {
		t.Errorf("bypass still denies %v", r.DeniedCommands)
	}
}

func TestWithBobDeniedCommandsPreservesSettings(t *testing.T) {
	settings := map[string]any{
		"licenseConsent": true,
		"approval": map[string]any{
			"allowedExecutors": []any{map[string]any{
				"toolId":           "execute_command",
				"approvedCommands": []any{"ls"},
				"deniedCommands":   []any{"rm"},
			}},
		},
	}
	out := withBobDeniedCommands(settings, []string{"sudo", "rm"})
	data, _ := json.Marshal(out)
	s := string(data)
	for _, want := range []string{`"licenseConsent":true`, `"approvedCommands":["ls"]`, `"deniedCommands":["rm","sudo"]`} {
		if !strings.Contains(s, want) {
			t.Errorf("settings missing %s: %s", want, s)
		}
	}
	fresh := withBobDeniedCommands(nil, []string{"sudo"})
	data, _ = json.Marshal(fresh)
	if !strings.Contains(string(data), `"approvedCommands":["cat"`) {
		t.Errorf("fresh entry lost the default approved list: %s", data)
	}
}

func TestApplyBobCommandDenialsReplacesAndRetiresBridge(t *testing.T) {
	root := t.TempDir()
	shared := filepath.Join(root, "shared")
	orig := sharedAgentHome
	sharedAgentHome = shared
	t.Cleanup(func() { sharedAgentHome = orig })
	sharedSettings := filepath.Join(shared, ".bob", "settings")
	if err := os.MkdirAll(sharedSettings, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sharedSettings, "settings.json"), []byte(`{"licenseConsent":true}`), 0o664); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "agent")
	if err := os.MkdirAll(filepath.Join(home, ".bob"), 0o770); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, ".bob", "settings")
	if err := os.Symlink(sharedSettings, link); err != nil {
		t.Fatal(err)
	}

	m := testManager(1)
	m.applyBobCommandDenials("ace", home, 0, bobRestrictions{DeniedCommands: []string{"kubectl delete"}})

	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("settings should be a real dir, err=%v", err)
	}
	data, err := os.ReadFile(filepath.Join(link, "settings.json"))
	if err != nil || !strings.Contains(string(data), "kubectl delete") || !strings.Contains(string(data), "licenseConsent") {
		t.Fatalf("per-agent settings = %s err=%v", data, err)
	}
	shd, _ := os.ReadFile(filepath.Join(sharedSettings, "settings.json"))
	if strings.Contains(string(shd), "kubectl") {
		t.Fatalf("shared settings were modified: %s", shd)
	}

	m.applyBobCommandDenials("ace", home, 0, bobRestrictions{})
	if dest, err := os.Readlink(link); err != nil || dest != sharedSettings {
		t.Fatalf("bridge not restored: dest=%q err=%v", dest, err)
	}
}

// TestApplyBobCommandDenialsSettingsAgentWritable pins #24563. The hive runs
// as dev and cannot chown the per-agent settings.json to the agent UID on an
// unprivileged deployment, and Bob rewrites that file at startup as the agent
// UID. Under the usual 022 umask it came out 0644, so every Bob agent exited
// with EACCES and never became ready. A file already written that way by an
// earlier launch must be repaired too.
func TestApplyBobCommandDenialsSettingsAgentWritable(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
	root := t.TempDir()
	orig := sharedAgentHome
	sharedAgentHome = filepath.Join(root, "shared")
	t.Cleanup(func() { sharedAgentHome = orig })
	home := filepath.Join(root, "agent")
	path := filepath.Join(home, ".bob", "settings", "settings.json")
	m := testManager(1)
	deny := bobRestrictions{DeniedCommands: []string{"sudo"}}

	assertMode := func(stage string) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("%s: stat settings: %v", stage, err)
		}
		if got := info.Mode().Perm(); got != config.BobSettingsFileMode {
			t.Errorf("%s: settings mode = %o, want %o", stage, got, config.BobSettingsFileMode)
		}
	}

	m.applyBobCommandDenials("ace", home, 0, deny)
	assertMode("fresh write")

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	m.applyBobCommandDenials("ace", home, 0, deny)
	assertMode("relaunch over a 0644 file")
}

// A file the agent UID owns cannot be chmodded by the hive; when it already
// carries the mode the launch must not warn (#25524), and when it does not
// the error still surfaces.
func TestEnsureBobRestrictionFileModeToleratesOwnedFile(t *testing.T) {
	orig := bobChmod
	t.Cleanup(func() { bobChmod = orig })
	bobChmod = func(name string, _ os.FileMode) error {
		return &fs.PathError{Op: "chmod", Path: name, Err: syscall.EPERM}
	}
	dir := t.TempDir()

	ok := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(ok, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ok, config.BobSettingsFileMode); err != nil {
		t.Fatal(err)
	}
	if err := ensureBobRestrictionFileMode(ok); err != nil {
		t.Errorf("file already at %o: got %v, want nil", config.BobSettingsFileMode, err)
	}

	narrow := filepath.Join(dir, bobRestrictedMarker)
	if err := os.WriteFile(narrow, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(narrow, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureBobRestrictionFileMode(narrow); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("file at 0644: got %v, want EPERM", err)
	}

	bobChmod = func(string, os.FileMode) error { return errors.New("boom") }
	if err := ensureBobRestrictionFileMode(ok); err == nil || err.Error() != "boom" {
		t.Errorf("non-permission error: got %v, want boom", err)
	}
}

func TestWriteBobRestrictionFileReplacesReadOnlyFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permissions")
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte("old"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := writeBobRestrictionFile(path, []byte("new")); err != nil {
		t.Fatalf("write over read-only file: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Errorf("content = %q, want new", got)
	}
}

func bobListHas(list []string, v string) bool {
	for _, e := range list {
		if e == v {
			return true
		}
	}
	return false
}

// The local path (hive-bob-guard) and the hub path must deny the same
// host-state commands; this keeps bobguard's list from drifting.
func TestBobGuardHostStateCommandsMatchHubDenyList(t *testing.T) {
	t.Setenv(BobHostStateBypassEnv, "")
	var fromHub []string
	for _, p := range strings.Split(claudeHostStateDenyTools, ",") {
		if m := bobBashDenyRe.FindStringSubmatch(strings.TrimSpace(p)); m != nil {
			fromHub = append(fromHub, strings.TrimSpace(m[1]))
		}
	}
	got := strings.Join(bobguard.HostStateCommands, ",")
	if want := strings.Join(fromHub, ","); got != want {
		t.Errorf("bobguard.HostStateCommands = %s, hub list = %s", got, want)
	}
}

func TestBobRestrictionFileCurrent(t *testing.T) {
	denied := []string{"git push"}
	dir := t.TempDir()
	path := filepath.Join(dir, bobSettingsFileName)
	good := withBobDeniedCommands(map[string]any{"theme": "x"}, denied)
	hook := bobguard.HookCommand("/bin/hive-bob-guard", denied)
	good = bobguard.WithGuardHook(good, hook)
	body, _ := json.Marshal(good)
	write := func(b []byte) {
		t.Helper()
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(body)
	if !bobRestrictionFileCurrent(path, body, denied, hook) {
		t.Error("file carrying deny rules and hook should be current")
	}
	write([]byte(`{"theme":"x"}`))
	if bobRestrictionFileCurrent(path, body, denied, hook) {
		t.Error("file stripped of deny rules must not be current")
	}
	write([]byte("not json"))
	if bobRestrictionFileCurrent(path, body, denied, hook) {
		t.Error("unparseable file must not be current")
	}
	if bobRestrictionFileCurrent(filepath.Join(dir, "missing.json"), body, denied, hook) {
		t.Error("unreadable file must not be current")
	}

	// The marker is compared byte for byte against the marker text the hive
	// writes, not against settings.json.
	marker := filepath.Join(dir, bobRestrictedMarker)
	markerBody := []byte("managed by hive\n")
	if err := os.WriteFile(marker, markerBody, 0o644); err != nil {
		t.Fatal(err)
	}
	if !bobRestrictionFileCurrent(marker, markerBody, denied, hook) {
		t.Error("marker with the hive's text should be current")
	}
	if bobRestrictionFileCurrent(marker, body, denied, hook) {
		t.Error("marker compared against settings.json must not be current")
	}
}

func TestWriteBobRestrictionFileUnwritableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, bobSettingsFileName)
	if err := os.WriteFile(path, []byte("old"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	err := writeBobRestrictionFile(path, []byte("new"))
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("err = %v, want permission error", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "old" {
		t.Errorf("content = %q, want old left in place", got)
	}
}
