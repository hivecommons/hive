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

// Red-team regression test, surface S10 (supply chain): every Dockerfile in
// this repository must pin every registry base image BY DIGEST.
//
// The shipped guard, src/deploy/test_supply_chain_pins.sh, asserts the same
// invariant but sweeps only three files by name: src/Dockerfile,
// src/Dockerfile.contributor and src/Dockerfile.hub. The base of
// src/deploy/ci-runners/Dockerfile is pinned separately by
// TestCIRunnerDockerfilePinsBaseImage above. That leaves the base pins of
// src/Dockerfile.relays, src/Dockerfile.mx, src/Dockerfile.fakehub,
// src/deploy/stream/Dockerfile and .oss-scanner/Dockerfile enforced by
// nothing. Measured offline: with src/Dockerfile.relays reverted to a
// tag-only `FROM alpine:3.24`, test_supply_chain_pins.sh still reports every
// check green, so a PR that unpins one of these bases lands with a green
// supply-chain step.
//
// The relays file is the worst of them: .github/workflows/docker.yml builds
// and pushes it to ghcr.io as hive-relays, the hive image bakes its digest in
// as HIVE_RELAY_IMAGE, and src/crux/kubejob/relays.go runs it as an init
// container in every sandboxed kick Job — a mutable tag there means the
// registry can serve different content than what this repository reviewed,
// into the pod every agent turn starts from.
//
// This sweep is deliberately over EVERY Dockerfile in the tree rather than a
// named list, for the same reason check 6 of the shell guard is a sweep: a
// named list passes forever while a new unpinned FROM lands next to it. A
// FROM may instead name a build stage declared earlier in the same file, or
// `scratch`; a ${VAR} reference is accepted only when the ARG default it
// resolves to is itself digest-pinned, so a valueless ARG cannot smuggle the
// base in at build time.
func TestEveryDockerfilePinsBaseImagesByDigest(t *testing.T) {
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

	for _, file := range files {
		t.Run(file, func(t *testing.T) {
			body, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			checkDockerfileBasePins(t, file, string(body))
		})
	}
}

var (
	// A FROM line, case-insensitively, as the shell guard matches it.
	redteamFromLine = regexp.MustCompile(`(?i)^[\t ]*FROM[\t ]+(.*)$`)
	// ARG NAME=value, the only form a ${NAME} base reference may resolve to.
	redteamArgDef = regexp.MustCompile(`(?i)^[\t ]*ARG[\t ]+([A-Za-z_][A-Za-z0-9_]*)[\t ]*=[\t ]*(\S+)$`)
	// ${NAME} or $NAME inside an image reference.
	redteamVarRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)
	redteamDigest = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
)

// checkDockerfileBasePins asserts every FROM in one Dockerfile resolves to a
// digest-pinned registry reference, a stage of the same file, or scratch.
func checkDockerfileBasePins(t *testing.T, file, body string) {
	t.Helper()

	type fromRef struct {
		line int
		ref  string
	}
	var (
		args   = map[string]string{}
		stages = map[string]bool{}
		refs   []fromRef
	)
	for i, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if m := redteamArgDef.FindStringSubmatch(line); m != nil {
			args[m[1]] = m[2]
			continue
		}
		m := redteamFromLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		fields := strings.Fields(m[1])
		j := 0
		for j < len(fields) && strings.HasPrefix(fields[j], "--") {
			j++ // --platform=... and friends precede the image reference
		}
		if j >= len(fields) {
			continue
		}
		refs = append(refs, fromRef{line: i + 1, ref: fields[j]})
		for k := j + 1; k+1 < len(fields); k++ {
			if strings.EqualFold(fields[k], "AS") {
				stages[fields[k+1]] = true
			}
		}
	}

	for _, fr := range refs {
		if fr.ref == "scratch" || stages[fr.ref] {
			continue
		}
		ref := fr.ref
		for _, vm := range redteamVarRef.FindAllStringSubmatch(fr.ref, -1) {
			name := vm[1]
			if name == "" {
				name = vm[2]
			}
			def, ok := args[name]
			if !ok {
				t.Errorf("%s:%d: FROM references build arg %s with no ARG default — the builder can inject any base image through --build-arg", file, fr.line, name)
				continue
			}
			ref = strings.ReplaceAll(ref, vm[0], def)
		}
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue // the missing-ARG error above already fails the test
		}
		if !redteamDigest.MatchString(ref) {
			t.Errorf("%s:%d: base image %q is not pinned by @sha256 digest — a tag is mutable, so the registry can serve a different image than the one this repository reviewed (the invariant src/deploy/test_supply_chain_pins.sh check 6 states, swept over every Dockerfile)", file, fr.line, ref)
		}
	}
}
