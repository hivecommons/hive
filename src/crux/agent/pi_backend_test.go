package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/internal/testutil"
)

const piIdlePane = `╭──────────────────────────────────────────────╮
│ pi coding agent                              │
╰──────────────────────────────────────────────╯

↑37k ↓20k R756k CH99.6% $0.013 5.9%/1.0M (auto)
`

func TestPiPaneReadiness(t *testing.T) {
	if piContextMarker != "%/" {
		t.Fatalf("piContextMarker = %q, want %%/", piContextMarker)
	}
	if !paneHasCLIMarker(piIdlePane) {
		t.Fatal("paneHasCLIMarker must recognise a live pi pane")
	}
	if !paneShowsInputPrompt(piIdlePane) {
		t.Fatal("paneShowsInputPrompt must treat a live pi status bar as input-ready")
	}
}

func TestDockerfileInstallsPiCLI(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dockerfile := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "Dockerfile"))
	body, err := os.ReadFile(dockerfile)
	if errors.Is(err, fs.ErrNotExist) {
		// src/Dockerfile belongs to the hive root module; absent when the crux
		// module is built standalone (hivecommons/crux).
		testutil.SkipUnlessRequired(t, "src/Dockerfile is not part of the crux module (standalone build)")
	}
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	text := string(body)
	for _, want := range []string{
		// pi installs from the committed lockfile, not a fresh resolution.
		"ARG PI_VERSION=", "npm ci --ignore-scripts --no-fund --no-audit --prefix /opt/hive/pi",
		// The Kiro API-key provider ships pinned and loads via piLaunchCmd.
		"ARG PI_KIRO_API_VERSION=",
		"COPY src/deploy/pi-kiro-api/package.json src/deploy/pi-kiro-api/package-lock.json /opt/hive/npm/pi-kiro-api/",
		"image-npm-tool.cjs check /opt/hive/npm/pi-kiro-api PI_KIRO_API_VERSION",
		"npm ci --ignore-scripts --legacy-peer-deps --no-fund --no-audit --install-strategy=nested --prefix /opt/hive/npm/pi-kiro-api",
		`image-npm-tool.cjs link /opt/hive/npm/pi-kiro-api "$(npm root -g)"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("Dockerfile must install pi CLI; missing %q", want)
		}
	}
}

func TestPiLaunchCommandPassesModelFlag(t *testing.T) {
	withPiKiroExtensionDir(t, filepath.Join(t.TempDir(), "absent"))
	if got, want := backendLaunchCmd("pi", "gpt-5.6-luna", "pi", false, ""), "pi --model gpt-5.6-luna"; got != want {
		t.Fatalf("pi launch path must invoke pi with --model: got %q, want %q", got, want)
	}
	// An empty model omits the flag rather than emitting a bare --model.
	if got, want := backendLaunchCmd("pi", "", "pi", false, ""), "pi"; got != want {
		t.Fatalf("pi launch with no model = %q, want %q", got, want)
	}
}

func withPiKiroExtensionDir(t *testing.T, dir string) {
	t.Helper()
	prev := piKiroExtensionDir
	piKiroExtensionDir = dir
	t.Cleanup(func() { piKiroExtensionDir = prev })
}

func TestPiLaunchCommandLoadsImageKiroProvider(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pi-kiro-api")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"pi-kiro-api"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	withPiKiroExtensionDir(t, dir)
	want := "pi --model kiro-api-key/claude-sonnet-4.5 -e " + dir
	if got := backendLaunchCmd("pi", "kiro-api-key/claude-sonnet-4.5", "pi", false, ""); got != want {
		t.Fatalf("default pi launch must load the image pi-kiro-api provider: got %q, want %q", got, want)
	}
	if got := toolRulesToLaunchCmd("pi", "kiro-api-key/claude-sonnet-4.5", "pi", &config.ToolsConfig{}, false, ""); got != want {
		t.Fatalf("tools-config pi launch must load the image pi-kiro-api provider: got %q, want %q", got, want)
	}
}

func TestPiLaunchCommandSkipsMissingKiroProvider(t *testing.T) {
	// A failed image install leaves no package: pi must still launch, without
	// an -e flag pointing at a path that does not exist.
	withPiKiroExtensionDir(t, filepath.Join(t.TempDir(), "pi-kiro-api"))
	if got, want := toolRulesToLaunchCmd("pi", "m", "pi", &config.ToolsConfig{}, false, ""), "pi --model m"; got != want {
		t.Fatalf("pi launch without the provider package = %q, want %q", got, want)
	}
}
