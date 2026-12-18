package openspec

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
	openSpecVersionArg  = regexp.MustCompile(`(?m)^\s*ARG\s+OPENSPEC_VERSION=(\S+)\s*$`)
	openSpecDigestArg   = regexp.MustCompile(`(?m)^\s*ARG\s+OPENSPEC_SHA256_(AMD64|ARM64)=([0-9a-f]{64})\s*$`)
	openSpecInstallPath = regexp.MustCompile(`/usr/local/bin/openspec\b`)
)

// TestDockerfilesInstallOpenSpecOnceAtThePin mirrors the spektacular guard for
// the optional OpenSpec engine: each image must declare one OPENSPEC_VERSION
// equal to PinnedVersion, one digest per arch, and download one release. The
// planning-engine selector probes `openspec --version`, so an image that
// installs it twice (or not at all) reports the engine unavailable or runs a
// version the engine was not verified against.
func TestDockerfilesInstallOpenSpecOnceAtThePin(t *testing.T) {
	digests := map[string]map[string]string{}
	for _, name := range pinnedImages {
		raw, err := os.ReadFile(filepath.Join(srcRoot, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		body := string(raw)
		versions := openSpecVersionArg.FindAllStringSubmatch(body, -1)
		if len(versions) != 1 {
			t.Fatalf("%s declares ARG OPENSPEC_VERSION %d times, want exactly once", name, len(versions))
		}
		if got := versions[0][1]; got != PinnedVersion {
			t.Fatalf("%s pins openspec %s, want openspec.PinnedVersion %s (bump the constant, both Dockerfiles and src/docs/cli-pins.md together)", name, got, PinnedVersion)
		}
		if n := strings.Count(body, "openspec-linux-${OPENSPEC_ARCH}.tar.gz"); n != 1 {
			t.Fatalf("%s downloads an openspec release %d times, want exactly once", name, n)
		}
		if n := strings.Count(body, `echo "${OPENSPEC_SHA256}  /tmp/openspec-dl/openspec.tar.gz" | sha256sum -c -`); n != 1 {
			t.Fatalf("%s verifies the openspec release digest %d times, want exactly once", name, n)
		}
		if n := strings.Count(body, "tar xz -C /usr/local/bin -f /tmp/openspec-dl/openspec.tar.gz openspec"); n != 1 {
			t.Fatalf("%s extracts openspec %d times, want exactly once", name, n)
		}
		// The install must prove the binary runs and prints the pin, so a
		// mislabelled artifact fails the build instead of the first probe.
		if n := strings.Count(body, "/usr/local/bin/openspec --version"); n != 1 {
			t.Fatalf("%s runs `openspec --version` after install %d times, want exactly once", name, n)
		}
		if openSpecInstallPath.FindStringIndex(body) == nil {
			t.Fatalf("%s no longer installs to /usr/local/bin/openspec, where runs.openspec.binary resolves on PATH", name)
		}
		got := map[string]string{}
		for _, m := range openSpecDigestArg.FindAllStringSubmatch(body, -1) {
			if _, dup := got[m[1]]; dup {
				t.Fatalf("%s declares OPENSPEC_SHA256_%s more than once", name, m[1])
			}
			got[m[1]] = m[2]
		}
		if len(got) != 2 {
			t.Fatalf("%s digests = %v, want one AMD64 and one ARM64 SHA-256", name, got)
		}
		digests[name] = got
	}
	// Both images ship the same bytes.
	a, b := digests[pinnedImages[0]], digests[pinnedImages[1]]
	for arch, sum := range a {
		if b[arch] != sum {
			t.Fatalf("OPENSPEC_SHA256_%s differs: %s has %s, %s has %s", arch, pinnedImages[0], sum, pinnedImages[1], b[arch])
		}
	}
}

// TestProbeAcceptsThePinnedVersion keeps the probe's expected output and the
// pin in step: the pinned release answers `--version` with the bare version
// number, and Probe must report exactly PinnedVersion. Hermetic (a fake
// binary, no network).
func TestProbeAcceptsThePinnedVersion(t *testing.T) {
	bin := writeFakeOpenSpec(t, `echo "`+PinnedVersion+`"`)
	res, err := Probe(context.Background(), bin)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if res.Version != PinnedVersion {
		t.Fatalf("Probe reported %q, want the pin %q: the Dockerfile smoke and the engine disagree", res.Version, PinnedVersion)
	}
}

// TestCLIPinsDocumentsTheOpenSpecPin keeps the documented pin in
// src/docs/cli-pins.md in step with PinnedVersion, mirroring the spektacular
// pin guard. The documented row is the operator-facing source of truth for
// which release the engine and the image were verified against.
func TestCLIPinsDocumentsTheOpenSpecPin(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(srcRoot, "docs", "cli-pins.md"))
	if err != nil {
		t.Fatalf("read cli-pins.md: %v", err)
	}
	var row string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "| openspec ") {
			if row != "" {
				t.Fatal("cli-pins.md has more than one openspec row")
			}
			row = line
		}
	}
	if row == "" {
		t.Fatal("cli-pins.md has no openspec row")
	}
	if !strings.Contains(row, "`"+PinnedVersion+"`") {
		t.Fatalf("cli-pins.md openspec row does not name the pin `%s`: %s", PinnedVersion, row)
	}
	// The row must also carry the verified darwin-arm64 digest of the pinned
	// release, so a version bump cannot silently drop the hash verification.
	if !strings.Contains(row, "21084a5aa4b82ebc2a828bbebdb9d31272505cdebd96781bdce7c1d3b753ebc9") {
		t.Fatalf("cli-pins.md openspec row does not name the verified darwin-arm64 SHA-256: %s", row)
	}
}
