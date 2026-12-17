package ailogin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeHomeFile(t *testing.T, home, rel, body string) {
	t.Helper()
	path := filepath.Join(home, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func statusByTool(report StatusReport) map[string]ToolStatus {
	byTool := map[string]ToolStatus{}
	for _, tool := range report.Tools {
		byTool[tool.Tool] = tool
	}
	return byTool
}

func TestReportDistinguishesSubscriptionAPIKeyAndUnknown(t *testing.T) {
	home := t.TempDir()
	writeHomeFile(t, home, ".codex/auth.json", `{"tokens":{"access_token":"sekrit-token"}}`)
	env := map[string]string{"GEMINI_API_KEY": "sekrit-key", "ANTHROPIC_API_KEY": "sekrit-anthropic"}
	host := Host{Home: home, Getenv: func(k string) string { return env[k] }}

	report := host.Report()
	if report.Schema != StatusSchema {
		t.Fatalf("schema = %q", report.Schema)
	}
	byTool := statusByTool(report)
	if got := byTool["codex"]; got.State != StateSignedIn || got.Kind != KindSubscription {
		t.Fatalf("codex = %+v", got)
	}
	if got := byTool["gemini"]; got.State != StateSignedIn || got.Kind != KindAPIKey {
		t.Fatalf("gemini = %+v", got)
	}
	if got := byTool["claude"]; got.State != StateSignedIn || got.Kind != KindAPIKey {
		t.Fatalf("claude = %+v", got)
	}
}

func TestReportNothingFoundIsUnknownForKeyringTools(t *testing.T) {
	host := Host{Home: t.TempDir(), Getenv: func(string) string { return "" }}
	byTool := statusByTool(host.Report())
	if got := byTool["claude"]; got.State != StateSignedOut || got.Kind != KindNone {
		t.Fatalf("claude = %+v", got)
	}
	for _, name := range []string{"codex", "gemini"} {
		if got := byTool[name]; got.State != StateUnknown || got.Kind != KindNone {
			t.Fatalf("%s = %+v", name, got)
		}
	}
}

func TestReportNeverReturnsSecrets(t *testing.T) {
	home := t.TempDir()
	writeHomeFile(t, home, ".codex/auth.json", `{"OPENAI_API_KEY":"sekrit-openai"}`)
	writeHomeFile(t, home, ".gemini/oauth_creds.json", `{"access_token":"sekrit-a","refresh_token":"sekrit-r"}`)
	host := Host{Home: home, Getenv: func(string) string { return "" }}
	for _, tool := range host.Report().Tools {
		if strings.Contains(tool.Detail+tool.Account, "sekrit") {
			t.Fatalf("secret leaked: %+v", tool)
		}
	}
}
