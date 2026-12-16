package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
