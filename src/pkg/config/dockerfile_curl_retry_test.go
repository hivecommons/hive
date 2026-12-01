package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// GitHub release downloads intermittently answer HTTP 618, which plain
// `curl --retry` never retries. Every curl that fetches from GitHub in the
// shipped Dockerfiles must carry --retry-all-errors so a transient 618 does
// not fail an unrelated build.
var curlCall = regexp.MustCompile(`curl -[^\n]*?(?:&&|;|$)`)

func TestDockerfilesRetryAllErrorsOnGitHubDownloads(t *testing.T) {
	const retryAllErrors = "--retry-all-errors"
	for _, name := range []string{"Dockerfile", "Dockerfile.contributor"} {
		body, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		// Join shell line continuations so flags and URL share one line.
		joined := strings.ReplaceAll(string(body), "\\\n", " ")
		checked := 0
		for _, line := range strings.Split(joined, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			for _, call := range curlCall.FindAllString(line, -1) {
				if !strings.Contains(call, "https://github.com/") &&
					!strings.Contains(call, "https://raw.githubusercontent.com/") {
					continue
				}
				checked++
				if !strings.Contains(call, retryAllErrors) {
					t.Errorf("%s: GitHub download curl lacks %s: %s", name, retryAllErrors, call)
				}
			}
		}
		if checked == 0 {
			t.Errorf("%s: found no GitHub download curl calls; the test pattern is stale", name)
		}
	}
}
