package config

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A hosted hive's Ingress asks the hub to check every request. While the hub
// restarts, that check fails and nginx answers the contributor's knowledge
// download with a bare 500 that never reaches the hive (#25057). The relay
// printed "HTTP 500: status is not 200" for it, which reads like a fault the
// contributor has to fix. The line must say a 5xx is usually temporary.

// knowledgeFetchFailureReason runs knowledge_fetch_failure_reason from the
// real helper for one HTTP status and returns the line it prints.
func knowledgeFetchFailureReason(t *testing.T, status string) string {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not installed")
	}
	helper, err := filepath.Abs(filepath.Join("..", "..", "..", "bin", "lib", "knowledge-export.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `source "$1"; knowledge_fetch_failure_reason "$2" 0 "$3" "" /dev/null`,
		"bash", helper, "https://hive.example/api/knowledge/export", status)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("knowledge_fetch_failure_reason for HTTP %s: %v\n%s", status, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestKnowledgeFetchFailureReasonSaysA5xxIsTemporary(t *testing.T) {
	const prefix = "knowledge export fetch failed: https://hive.example/api/knowledge/export -> HTTP "
	for _, status := range []string{"500", "502", "503", "504"} {
		got := knowledgeFetchFailureReason(t, status)
		if !strings.HasPrefix(got, prefix+status+": ") {
			t.Errorf("HTTP %s line = %q, want it to start with %q", status, got, prefix+status+": ")
		}
		if !strings.Contains(got, "usually temporary") {
			t.Errorf("HTTP %s line = %q, want it to contain %q", status, got, "usually temporary")
		}
	}
	// A 404 is not a restart: it keeps the plain reason.
	if got, want := knowledgeFetchFailureReason(t, "404"), prefix+"404: status is not 200"; got != want {
		t.Errorf("HTTP 404 line = %q, want %q", got, want)
	}
}
