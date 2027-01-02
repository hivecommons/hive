package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Red-team regression test, surface S10 (supply chain): every artifact a
// Dockerfile RUN block downloads over the network must be verified against a
// digest pinned in that same file before it is used.
//
// The shipped guard, src/deploy/test_supply_chain_pins.sh, pins the versions
// (no ARG *_VERSION=latest, no valueless ARG), the FROM digests, the
// watchtower digest, the NodeSource signing key, the npm lockfile installs
// and the nous commit — but never the download steps themselves. The Go pin
// tests that do touch checksums (dockerfile_contributor_test.go for
// just/yq/omp, dockerfile_contributor_openhands_test.go, openspec/pin_test.go,
// ci_runner_dockerfile_test.go) are named per tool, and a named list passes
// forever while a new unverified download lands next to it — the exact shape
// of the PI_VERSION pin loss (#3443) that motivated the guard, and the gap
// dockerfile_digest_pins_redteam_test.go already closed for FROM lines.
//
// Why this matters: the images this repository ships run as the contributor
// pod every agent turn starts from. Base images are digest-pinned, so the
// remaining way for content this repository never reviewed to reach the image
// at build time is a RUN block that fetches a tarball, wheel or single-file
// binary and uses it without checking it against a digest pinned here. The
// upstreams are outside this repository's control (release CDNs, storage
// buckets, distro mirrors); the pinned checksum is the only defense for these
// artifacts, and today all 34 download blocks carry one
// (src/Dockerfile 17, src/Dockerfile.contributor 14, src/Dockerfile.hub 1,
// src/deploy/ci-runners/Dockerfile 2). This sweep keeps it that way: a new
// `curl ... && tar xzf` with no sha256sum/sha512sum check fails the PR
// instead of quietly shipping.
//
// The verification must itself be pinned: the digest the block checks against
// is either a ${VAR} resolved to an ARG with a 64/128-hex literal default, or
// an inline hex literal. A checksum fetched from the same host as the
// artifact (curl file && curl file.sha256 | sha256sum -c) proves nothing and
// does not satisfy this test. Every ARG whose name carries SHA256/SHA512/
// DIGEST must have a hex default, so a valueless ARG cannot let a build-time
// --build-arg supply the digest the attacker's artifact happens to match.
//
// The sweep is over EVERY Dockerfile in the tree rather than a named list,
// for the same reason the digest-pins sweep is: a named list passes forever
// while a new Dockerfile lands beside it with an unpinned download.
func TestEveryDockerfileDownloadIsDigestVerified(t *testing.T) {
	root := filepath.Join("..", "..", "..")

	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root {
				switch d.Name() {
				case ".git", "node_modules", "vendor", "testdata":
					return filepath.SkipDir
				}
			}
			return nil
		}
		name := d.Name()
		if name == "Dockerfile" || strings.HasPrefix(name, "Dockerfile.") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if len(files) < 8 {
		t.Fatalf("found only %d Dockerfiles under %s — the sweep is pointed at the wrong root; do not narrow it to a file list", len(files), root)
	}
	sort.Strings(files)

	totalDownloads := 0
	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		totalDownloads += checkDockerfileDownloadPins(t, file, string(body))
	}
	// Staleness floor: 34 download blocks carried a pinned digest when this
	// test was written. If the count ever drops far below that, the detection
	// pattern is probably stale (downloads renamed or reshaped), not the tree
	// improved — fix the pattern, do not lower the floor.
	if totalDownloads < 25 {
		t.Errorf("found only %d curl/wget download RUN blocks across all Dockerfiles; the detection pattern is stale — update it rather than trusting a silent pass", totalDownloads)
	}
}

var (
	// ARG NAME=<hex>, the only acceptable definition of a digest variable.
	redteamDigestArgDef = regexp.MustCompile(`(?i)^[\t ]*ARG[\t ]+([A-Za-z_][A-Za-z0-9_]*)[\t ]*=[\t ]*"?([0-9a-fA-F]{64}|[0-9a-fA-F]{128})"?[\t ]*$`)
	// ARG NAME with or without a value; digest-named ones are checked below.
	redteamAnyArgDef = regexp.MustCompile(`(?i)^[\t ]*ARG[\t ]+([A-Za-z_][A-Za-z0-9_]*)(?:[\t ]*=|$)`)
	// A curl/wget command word followed by a flag, URL or variable. A bare
	// `curl` between package names in an apt-get/apk install list never
	// matches: it is followed by another package name.
	redteamFetchCall = regexp.MustCompile(`(?:^|[\s;&|(])(?:curl|wget)[\t ]+(?:-\w|https?://|\$)`)
	// sha256sum -c / sha512sum --check (the corpus uses both).
	redteamDigestCheck = regexp.MustCompile(`sha(?:256|512)sum[\t ]+(?:-{1,2}c\b|--check\b)`)
	// A digest variable reference: ${NAME} or $NAME where NAME names a digest.
	redteamDigestVarRef = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*(?:SHA256|SHA512|DIGEST)[A-Za-z0-9_]*)\}?`)
	// An inline hex literal inside the check segment.
	redteamHexLiteral = regexp.MustCompile(`\b[0-9a-fA-F]{64}\b|\b[0-9a-fA-F]{128}\b`)
)

// checkDockerfileDownloadPins asserts every curl/wget download in one
// Dockerfile is verified against a pinned digest in the same RUN block, and
// that every digest-named ARG is a hex literal. It returns the number of
// download RUN blocks found.
func checkDockerfileDownloadPins(t *testing.T, file, body string) int {
	t.Helper()

	digestArgs := map[string]bool{}
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if m := redteamDigestArgDef.FindStringSubmatch(line); m != nil {
			digestArgs[m[1]] = true
			continue
		}
		// Any other ARG whose name promises a digest (SHA256/SHA512/DIGEST)
		// must still be a hex literal: valueless lets a --build-arg supply
		// whatever digest the fetched artifact happens to match, and a
		// non-hex value is not a digest at all.
		if m := redteamAnyArgDef.FindStringSubmatch(line); m != nil {
			upper := strings.ToUpper(m[1])
			if strings.Contains(upper, "SHA256") || strings.Contains(upper, "SHA512") || strings.Contains(upper, "DIGEST") {
				t.Errorf("%s: ARG %s is not a 64/128-hex literal; a digest ARG must be pinned in the file, not injected or named loosely", file, m[1])
			}
		}
	}

	downloads := 0
	lines := strings.Split(body, "\n")
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(strings.ToUpper(trimmed), "RUN ") {
			continue
		}
		// Join continuation lines so the download and its verification share
		// one block, exactly as the shell sees it.
		block := trimmed[4:]
		j := i
		for strings.HasSuffix(block, "\\") && j+1 < len(lines) {
			j++
			block = strings.TrimSuffix(block, "\\") + " " + strings.TrimSpace(lines[j])
		}
		if !redteamFetchCall.MatchString(block) {
			continue
		}
		downloads++
		if !redteamDigestCheck.MatchString(block) {
			t.Errorf("%s:%d: RUN block downloads over the network but never checks a sha256/sha512 digest before using the artifact; pin the digest in an ARG and verify it in this block", file, i+1)
			continue
		}
		// The digest checked must be pinned in this file (ARG with a hex
		// default) or an inline hex literal — never only a value fetched from
		// the same host as the artifact.
		pinned := redteamHexLiteral.MatchString(block)
		if !pinned {
			for _, m := range redteamDigestVarRef.FindAllStringSubmatch(block, -1) {
				if digestArgs[m[1]] {
					pinned = true
					break
				}
			}
		}
		if !pinned {
			t.Errorf("%s:%d: RUN block runs a digest check, but no digest it references is pinned in this file (ARG <NAME>=<hex>); a digest fetched from the same host as the artifact verifies nothing", file, i+1)
		}
	}
	return downloads
}
