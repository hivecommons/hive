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

// Red-team regression test, surface S10 (supply chain): every Dockerfile RUN
// instruction that downloads a file to disk with curl or wget must verify it
// with sha256sum -c or sha512sum -c in the same instruction, before anything
// unpacks or executes it.
//
// Base images are pinned by digest (TestEveryDockerfilePinsBaseImagesByDigest)
// and the shell guard checks named downloads, but nothing sweeps every
// Dockerfile for the general rule. A new `curl -o tool.tar.gz ... && tar xzf`
// step with no checksum lands green today, and the release host can then serve
// different bytes than the ones this repository reviewed, straight into the
// agent image.
//
// A RUN that only installs curl (apt-get) or streams a download into a
// verifier is not a file download; only instructions with an explicit output
// flag (-o, -O, --output) are swept.
func TestEveryDockerfileDownloadIsChecksumVerified(t *testing.T) {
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
		t.Fatalf("found only %d Dockerfiles under %s; the sweep is pointed at the wrong root", len(files), root)
	}
	sort.Strings(files)

	// The output flag must sit in the same command as curl/wget (no && ; |
	// between them), so `install -d -o user` elsewhere in the RUN is ignored.
	download := regexp.MustCompile(`\b(curl|wget)\s[^&;|]*\s(-o|-O|--output)\s`)
	verify := regexp.MustCompile(`sha(256|512)sum\s+(-c|--check)\b`)

	swept := 0
	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		// Join backslash continuations so one RUN is one line.
		joined := strings.ReplaceAll(string(body), "\\\n", " ")
		for _, line := range strings.Split(joined, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "RUN ") || !download.MatchString(line) {
				continue
			}
			swept++
			if !verify.MatchString(line) {
				t.Errorf("%s: a RUN downloads a file with no sha256sum -c / sha512sum -c in the same instruction: %.120s", file, line)
			}
		}
	}
	if swept < 10 {
		t.Fatalf("swept only %d download instructions; the matcher no longer sees the Dockerfiles' downloads", swept)
	}
}
