package prosefilter

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The `-- hive:` footer names the model that wrote a pull request and the
// model statistics read it when the audit log holds no record
// (hivecommons/hive#28260). It is the hive's own record, not a credit line, so
// neither copy of the filter may remove it, even beside a line it does remove.
func TestStrippersKeepTheHiveFooter(t *testing.T) {
	footers := []string{
		"-- hive: agent=scanner backend=claude model=claude-opus-5 effort=high claude=2.1.358 (Claude Code)",
		"\u2014 hive: agent=quality backend=copilot model=auto(cli) copilot=GitHub Copilot CLI 1.0.129.",
		"-- hive: backend=codex model=gpt-6.2-sol",
	}
	bash, bashErr := exec.LookPath("bash")
	lib := filepath.Join("..", "..", "..", "bin", "lib", "ai-trailers.sh")
	if _, err := os.Stat(lib); err != nil {
		bashErr = err
	}
	for _, footer := range footers {
		want := "Fixes #1\n\n" + footer
		in := "Fixes #1\n\nCo-authored-by: Claude <noreply@anthropic.com>\n\n" + footer
		if got, n := StripAIAttribution(in); got != want || n != 1 {
			t.Errorf("StripAIAttribution removed %d line(s), got %q, want %q", n, got, want)
		}
		if got, _ := StripLaneAttribution(in); got != want {
			t.Errorf("StripLaneAttribution got %q, want %q", got, want)
		}
		if bashErr != nil {
			continue
		}
		file := filepath.Join(t.TempDir(), "body")
		if err := os.WriteFile(file, []byte(in+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(bash, lib, "strip", file).CombinedOutput(); err != nil {
			t.Fatalf("ai-trailers.sh strip: %v\n%s", err, out)
		}
		if got, _ := os.ReadFile(file); string(got) != want+"\n" {
			t.Errorf("ai-trailers.sh strip left %q, want %q", got, want+"\n")
		}
	}
}
