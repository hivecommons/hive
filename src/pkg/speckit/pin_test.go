package speckit

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// srcRoot is src/, two levels above this package.
var srcRoot = filepath.Join("..", "..")

// pinnedImages are the Dockerfiles that ship the optional planning-engine
// CLIs, the same pair that ships spektacular.
var pinnedImages = []string{"Dockerfile", "Dockerfile.contributor"}

var (
	specKitVersionArg   = regexp.MustCompile(`(?m)^\s*ARG\s+SPECIFY_CLI_VERSION=(\S+)\s*$`)
	specKitSHAArg       = regexp.MustCompile(`(?m)^\s*ARG\s+SPECIFY_CLI_SHA256=([0-9a-f]{64})\s*$`)
	specKitWheelDirArg  = regexp.MustCompile(`(?m)^\s*ARG\s+SPECIFY_CLI_WHEEL_DIR=(\S+)\s*$`)
	specKitWheelURL     = "https://files.pythonhosted.org/${SPECIFY_CLI_WHEEL_DIR}/specify_cli-${SPECIFY_CLI_VERSION}-py3-none-any.whl"
	specKitDigestCheck  = `echo "${SPECIFY_CLI_SHA256}  $WHEEL" | sha256sum -c -`
	specKitVerifyScript = `specify version --json | grep -q "\"cli_version\": \"${SPECIFY_CLI_VERSION}\""`
)

// TestDockerfilesInstallSpecifyOnceAtThePin mirrors the spektacular guard for
// the optional Spec Kit engine: each image must declare one
// SPECIFY_CLI_VERSION equal to PinnedVersion, one wheel digest, and download
// one wheel. The planning-engine selector probes `specify version --json`, so
// an image that installs specify twice (or not at all) reports the engine
// unavailable or runs a version the engine was not verified against. The old
// unpinned `pip3 install specify-cli==...` line is replaced by this layer; the
// "specify-cli==" requirement form must not come back.
func TestDockerfilesInstallSpecifyOnceAtThePin(t *testing.T) {
	digests := map[string]string{}
	wheelDirs := map[string]string{}
	for _, name := range pinnedImages {
		raw, err := os.ReadFile(filepath.Join(srcRoot, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		body := string(raw)
		versions := specKitVersionArg.FindAllStringSubmatch(body, -1)
		if len(versions) != 1 {
			t.Fatalf("%s declares ARG SPECIFY_CLI_VERSION %d times, want exactly once", name, len(versions))
		}
		if got := versions[0][1]; got != PinnedVersion {
			t.Fatalf("%s pins specify %s, want speckit.PinnedVersion %s (bump the constant, both Dockerfiles and src/docs/cli-pins.md together)", name, got, PinnedVersion)
		}
		if strings.Contains(body, "specify-cli==") {
			t.Fatalf("%s still installs specify with a pip requirement string, want the pinned and hash-verified wheel", name)
		}
		if n := strings.Count(body, specKitWheelURL); n != 1 {
			t.Fatalf("%s downloads the specify wheel %d times, want exactly once", name, n)
		}
		if n := strings.Count(body, specKitDigestCheck); n != 1 {
			t.Fatalf("%s verifies the specify wheel digest %d times, want exactly once", name, n)
		}
		// pip only accepts wheel filenames of the canonical form, so the
		// download must keep the release filename rather than a shorthand
		// such as specify_cli.whl (pip errors "Invalid wheel filename").
		if n := strings.Count(body, `specify_cli-${SPECIFY_CLI_VERSION}-py3-none-any.whl"`); n < 1 {
			t.Fatalf("%s installs a wheel under a non-canonical filename, which pip rejects", name)
		}
		if n := strings.Count(body, specKitVerifyScript); n != 1 {
			t.Fatalf("%s verifies `specify version --json` against the pin %d times, want exactly once", name, n)
		}
		got := specKitSHAArg.FindAllStringSubmatch(body, -1)
		if len(got) != 1 {
			t.Fatalf("%s declares ARG SPECIFY_CLI_SHA256 %d times, want exactly once", name, len(got))
		}
		digests[name] = got[0][1]
		dirs := specKitWheelDirArg.FindAllStringSubmatch(body, -1)
		if len(dirs) != 1 {
			t.Fatalf("%s declares ARG SPECIFY_CLI_WHEEL_DIR %d times, want exactly once", name, len(dirs))
		}
		wheelDirs[name] = dirs[0][1]
	}
	// Both images ship the same bytes from the same PyPI file.
	a, b := pinnedImages[0], pinnedImages[1]
	if digests[a] != digests[b] {
		t.Fatalf("SPECIFY_CLI_SHA256 differs: %s has %s, %s has %s", a, digests[a], b, digests[b])
	}
	if wheelDirs[a] != wheelDirs[b] {
		t.Fatalf("SPECIFY_CLI_WHEEL_DIR differs: %s has %s, %s has %s", a, wheelDirs[a], b, wheelDirs[b])
	}
}

// TestProbeAcceptsThePinnedVersion keeps the probe's expected output and the
// pin in step: the pinned release answers `version --json` with the version
// envelope whose cli_version is PinnedVersion, and Probe must report exactly
// that. Hermetic (a fake binary, no network).
func TestProbeAcceptsThePinnedVersion(t *testing.T) {
	bin := writeFakeSpecify(t, `echo '{"cli_version":"`+PinnedVersion+`","runtime":{},"system":{},"features":{}}'`)
	res, err := Probe(context.Background(), bin)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if res.Version != PinnedVersion {
		t.Fatalf("Probe reported %q, want the pin %q: the Dockerfile smoke and the engine disagree", res.Version, PinnedVersion)
	}
}

// TestCLIPinsDocumentsTheSpecKitPin keeps the documented pin in
// src/docs/cli-pins.md in step with PinnedVersion, mirroring the spektacular
// pin guard. The documented row is the operator-facing source of truth for
// which release the engine and the image were verified against.
func TestCLIPinsDocumentsTheSpecKitPin(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(srcRoot, "docs", "cli-pins.md"))
	if err != nil {
		t.Fatalf("read cli-pins.md: %v", err)
	}
	var row string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "| specify ") {
			if row != "" {
				t.Fatal("cli-pins.md has more than one specify row")
			}
			row = line
		}
	}
	if row == "" {
		t.Fatal("cli-pins.md has no specify row")
	}
	if !strings.Contains(row, "`"+PinnedVersion+"`") {
		t.Fatalf("cli-pins.md specify row does not name the pin `%s`: %s", PinnedVersion, row)
	}
	// The row must also carry the verified PyPI wheel digest of the pinned
	// release, so a version bump cannot silently drop the hash verification.
	if !strings.Contains(row, "7c55e5672dd696f28517c506c893c096ea95642452bc3008b042c1021c37451b") {
		t.Fatalf("cli-pins.md specify row does not name the verified wheel SHA-256: %s", row)
	}
}
