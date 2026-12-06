package firsttimer

import (
	"os"
	"strings"
	"testing"
)

// TestGreetingsWorkflowDelegatesForkPRsToHub pins the #21489 decision: the
// Greetings workflow never uses pull_request_target, skips fork heads, and
// names the hub welcome (governor.first_timer_welcome) as the fork greeting.
func TestGreetingsWorkflowDelegatesForkPRsToHub(t *testing.T) {
	data, err := os.ReadFile("../../../.github/workflows/greetings.yml")
	if err != nil {
		t.Fatal(err)
	}
	var code, comments []string
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			comments = append(comments, line[i:])
			line = line[:i]
		}
		code = append(code, line)
	}
	if strings.Contains(strings.Join(code, "\n"), "pull_request_target") {
		t.Error("greetings.yml must not trigger on pull_request_target")
	}
	if !strings.Contains(strings.Join(code, "\n"), "head.repo.full_name == github.repository") {
		t.Error("greetings.yml must skip fork heads")
	}
	if !strings.Contains(strings.Join(comments, "\n"), "governor.first_timer_welcome") {
		t.Error("greetings.yml must say fork PRs are greeted by the hub first-timer welcome")
	}
}
