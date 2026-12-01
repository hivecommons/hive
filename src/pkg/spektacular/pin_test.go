package spektacular

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// srcRoot is src/, two levels above this package.
var srcRoot = filepath.Join("..", "..")

// pinnedImages are the Dockerfiles that ship spektacular.
var pinnedImages = []string{"Dockerfile", "Dockerfile.contributor"}

var (
	spekVersionArg  = regexp.MustCompile(`(?m)^\s*ARG\s+SPEKTACULAR_VERSION=(\S+)\s*$`)
	spekDigestArg   = regexp.MustCompile(`(?m)^\s*ARG\s+SPEKTACULAR_SHA256_(AMD64|ARM64)=([0-9a-f]{64})\s*$`)
	spekReleaseURL  = regexp.MustCompile(`github\.com/hivecommons/spektacular/releases/download/`)
	spekInstallPath = regexp.MustCompile(`/usr/local/bin/spektacular\b`)
)

// TestDockerfilesInstallSpektacularOnceAtThePin is the guard for
// hivecommons/hive#20838: each image used to install spektacular twice, to
// the same path at two versions, so the later layer silently decided which
// callers worked. Each image must declare one SPEKTACULAR_VERSION, equal to
// PinnedVersion, with one digest per arch, and download one release.
func TestDockerfilesInstallSpektacularOnceAtThePin(t *testing.T) {
	digests := map[string]map[string]string{}
	for _, name := range pinnedImages {
		raw, err := os.ReadFile(filepath.Join(srcRoot, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		body := string(raw)
		versions := spekVersionArg.FindAllStringSubmatch(body, -1)
		if len(versions) != 1 {
			t.Fatalf("%s declares ARG SPEKTACULAR_VERSION %d times, want exactly once", name, len(versions))
		}
		if got := versions[0][1]; got != PinnedVersion {
			t.Fatalf("%s pins spektacular %s, want spektacular.PinnedVersion %s (bump the constant, both Dockerfiles and src/docs/cli-pins.md together)", name, got, PinnedVersion)
		}
		if n := len(spekReleaseURL.FindAllString(body, -1)); n != 1 {
			t.Fatalf("%s downloads a spektacular release %d times, want exactly once", name, n)
		}
		if n := strings.Count(body, "tar xz -C /usr/local/bin -f /tmp/spek-dl/spektacular.tar.gz spektacular"); n != 1 {
			t.Fatalf("%s extracts spektacular %d times, want exactly once", name, n)
		}
		// The install must prove the binary runs, as the removed 0.22.0 layer
		// did (hivecommons/hive#20858).
		if n := strings.Count(body, "/usr/local/bin/spektacular --version"); n != 1 {
			t.Fatalf("%s runs `spektacular --version` after install %d times, want exactly once", name, n)
		}
		if spekInstallPath.FindStringIndex(body) == nil {
			t.Fatalf("%s no longer installs to /usr/local/bin/spektacular, where inbox.spek.binary and runs.spektacular.binary resolve", name)
		}
		got := map[string]string{}
		for _, m := range spekDigestArg.FindAllStringSubmatch(body, -1) {
			if _, dup := got[m[1]]; dup {
				t.Fatalf("%s declares SPEKTACULAR_SHA256_%s more than once", name, m[1])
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
			t.Fatalf("SPEKTACULAR_SHA256_%s differs: %s has %s, %s has %s", arch, pinnedImages[0], sum, pinnedImages[1], b[arch])
		}
	}
}

// TestCLIPinsDocumentsTheSpektacularPin keeps the one documented pin in
// src/docs/cli-pins.md in step with the images.
func TestCLIPinsDocumentsTheSpektacularPin(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(srcRoot, "docs", "cli-pins.md"))
	if err != nil {
		t.Fatalf("read cli-pins.md: %v", err)
	}
	var row string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "| spektacular |") {
			if row != "" {
				t.Fatal("cli-pins.md has more than one spektacular row")
			}
			row = line
		}
	}
	if row == "" {
		t.Fatal("cli-pins.md has no spektacular row")
	}
	if !strings.Contains(row, "`"+PinnedVersion+"`") {
		t.Fatalf("cli-pins.md spektacular row does not name the pin `%s`: %s", PinnedVersion, row)
	}
}
