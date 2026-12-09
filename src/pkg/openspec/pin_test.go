package openspec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// srcRoot is src/, two levels above this package.
var srcRoot = filepath.Join("..", "..")

// TestCLIPinsDocumentsTheOpenSpecPin keeps the documented pin in
// src/docs/cli-pins.md in step with PinnedVersion, mirroring the spektacular
// pin guard. OpenSpec is an optional engine, so no Dockerfile installs it;
// the documented row is the operator-facing source of truth for which
// release the engine was verified against.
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
