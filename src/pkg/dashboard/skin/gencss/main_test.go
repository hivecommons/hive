package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// committedSidecarDir is the checked-in sidecar directory the Dashboard
// Mobile Shots harness loads, two levels up from this package's directory.
const committedSidecarDir = "../../webstatic/testdata/skins"

func TestRunWritesThenChecksClean(t *testing.T) {
	out := filepath.Join(t.TempDir(), "skins")
	var stderr bytes.Buffer
	if code := run([]string{"-out", out}, &stderr); code != 0 {
		t.Fatalf("write: exit %d, stderr %q", code, stderr.String())
	}
	builtins, err := skin.Builtins()
	if err != nil {
		t.Fatal(err)
	}
	if len(builtins) == 0 {
		t.Fatal("no built-in skins to write")
	}
	for _, sk := range builtins {
		css, err := os.ReadFile(filepath.Join(out, sidecarName(sk.Metadata.ID)))
		if err != nil {
			t.Fatalf("sidecar for %s missing: %v", sk.Metadata.ID, err)
		}
		want, err := skin.CSS(sk)
		if err != nil {
			t.Fatal(err)
		}
		if string(css) != want {
			t.Fatalf("sidecar for %s differs from skin.CSS", sk.Metadata.ID)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "index.json")); err != nil {
		t.Fatalf("index.json missing: %v", err)
	}
	if code := run([]string{"-check", "-out", out}, &stderr); code != 0 {
		t.Fatalf("check on fresh sidecars: exit %d, stderr %q", code, stderr.String())
	}
}

func TestRunCheckReportsStaleSidecar(t *testing.T) {
	out := filepath.Join(t.TempDir(), "skins")
	var write bytes.Buffer
	if code := run([]string{"-out", out}, &write); code != 0 {
		t.Fatalf("write: exit %d, stderr %q", code, write.String())
	}
	stale := filepath.Join(out, sidecarName(skin.DefaultID))
	if err := os.WriteFile(stale, []byte("body{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := run([]string{"-check", "-out", out}, &stderr); code != 1 {
		t.Fatalf("check on stale sidecar: exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "is stale") {
		t.Fatalf("stderr %q does not say the sidecar is stale", stderr.String())
	}
}

func TestRunCheckReportsExtraSidecar(t *testing.T) {
	out := filepath.Join(t.TempDir(), "skins")
	var write bytes.Buffer
	if code := run([]string{"-out", out}, &write); code != 0 {
		t.Fatalf("write: exit %d, stderr %q", code, write.String())
	}
	if err := os.WriteFile(filepath.Join(out, "leftover.css"), []byte("body{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := run([]string{"-check", "-out", out}, &stderr); code != 1 {
		t.Fatalf("check with extra sidecar: exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "no longer generated") {
		t.Fatalf("stderr %q does not name the extra sidecar", stderr.String())
	}
}

// TestCommittedSidecarsAreGenerated is the CI drift check: the sidecars the
// screenshot matrix loads must be exactly what the current built-ins compile
// to, so a preset edit without a regeneration fails here, not as a silent
// visual lie in the screenshots.
func TestCommittedSidecarsAreGenerated(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"-check", "-out", committedSidecarDir}, &stderr); code != 0 {
		t.Fatalf("committed sidecars are stale (exit %d): %s — run `make skin-shots-css` and commit it", code, stderr.String())
	}
}

// TestCommittedSidecarsMatchThemeCSS is gate G1 at the point of use: every
// sidecar the screenshot matrix loads is byte-identical to the skin's own
// compiled CSS. For a wrapped preset that is the theme's CSS, so a skin
// screenshot is the preset's screenshot; for an authored launch skin it is
// the compiled CSS of its document.
func TestCommittedSidecarsMatchThemeCSS(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(committedSidecarDir, "index.json"))
	if err != nil {
		t.Fatalf("index.json: %v", err)
	}
	var index struct {
		Skins []struct {
			ID   string `json:"id"`
			File string `json:"file"`
		} `json:"skins"`
	}
	if err := json.Unmarshal(b, &index); err != nil {
		t.Fatalf("index.json: %v", err)
	}
	if len(index.Skins) == 0 {
		t.Fatal("index.json lists no skins")
	}
	for _, row := range index.Skins {
		css, err := os.ReadFile(filepath.Join(committedSidecarDir, row.File))
		if err != nil {
			t.Fatalf("%s: %v", row.ID, err)
		}
		sk, ok := skin.Builtin(row.ID)
		if !ok {
			t.Fatalf("%s is not a built-in skin", row.ID)
		}
		want, err := skin.CSS(sk)
		if err != nil {
			t.Fatal(err)
		}
		// Gate G1 for the presets: a wrapped skin's CSS is its theme's CSS.
		if th, ok := theme.Builtin(strings.TrimPrefix(row.ID, skin.BuiltinOwner+"/")); ok {
			themeCSS, err := theme.CSS(th)
			if err != nil {
				t.Fatal(err)
			}
			if want != themeCSS {
				t.Fatalf("%s skin CSS differs from theme %s CSS (gate G1)", row.ID, th.ID)
			}
		}
		if string(css) != want {
			t.Fatalf("%s sidecar CSS differs from its skin CSS: committed sha256 %x / %d bytes, computed sha256 %x / %d bytes",
				row.ID, sha256.Sum256(css), len(css), sha256.Sum256([]byte(want)), len(want))
		}
	}
}

func TestRunErrors(t *testing.T) {
	// A file where the output directory's parent should be: MkdirAll and
	// WriteFile both fail against it.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		"unknown flag":      {"-nope"},
		"check missing dir": {"-check", "-out", filepath.Join(t.TempDir(), "missing", "skins")},
		"write blocked dir": {"-out", filepath.Join(blocker, "skins")},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := run(args, &stderr); code != 2 {
				t.Fatalf("exit %d, want 2 (stderr %q)", code, stderr.String())
			}
		})
	}
}

func TestRunReportsSkinErrors(t *testing.T) {
	origBuiltins, origCSS := builtins, skinCSS
	t.Cleanup(func() { builtins, skinCSS = origBuiltins, origCSS })
	out := filepath.Join(t.TempDir(), "skins")

	builtins = func() ([]skin.Skin, error) { return nil, errors.New("boom") }
	var stderr bytes.Buffer
	if code := run([]string{"-out", out}, &stderr); code != 2 || !strings.Contains(stderr.String(), "boom") {
		t.Fatalf("builtins error: exit %d, stderr %q", code, stderr.String())
	}

	builtins = origBuiltins
	skinCSS = func(skin.Skin) (string, error) { return "", errors.New("css boom") }
	if code := run([]string{"-out", out}, &stderr); code != 2 || !strings.Contains(stderr.String(), "css boom") {
		t.Fatalf("css error: exit %d, stderr %q", code, stderr.String())
	}

	// The check path fails closed on the same errors.
	skinCSS = func(skin.Skin) (string, error) { return "", errors.New("check boom") }
	if code := run([]string{"-check", "-out", out}, &stderr); code != 2 || !strings.Contains(stderr.String(), "check boom") {
		t.Fatalf("check css error: exit %d, stderr %q", code, stderr.String())
	}
}
