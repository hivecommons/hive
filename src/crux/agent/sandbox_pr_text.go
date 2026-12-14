package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hivecommons/hive/crux/internal/textutil"
	"github.com/hivecommons/hive/crux/pushbroker"
)

// sandboxPRText resolves the title and body for the PR the executor opens on
// the agent's behalf. Precedence: files the agent wrote into .hive/ in the
// workspace, then the HEAD commit's subject and body, then a generic
// placeholder naming the agent. The Job never holds a GitHub credential, so
// this is the only channel through which the agent's own PR description can
// reach the PR (hivecommons/hive#14691 follow-up).
func (e *SandboxExecutor) sandboxPRText(ctx context.Context, workspace, agent string) (string, string) {
	title := readWorkspaceText(filepath.Join(workspace, sandboxPRTitleRelPath), sandboxPRTitleMaxLen)
	body := readWorkspaceText(filepath.Join(workspace, sandboxPRBodyRelPath), sandboxPRBodyMaxLen)
	if title == "" || body == "" {
		if out, err := e.runner().Run(ctx, workspace, pushbroker.PushEnv(os.Environ()), "git", "log", "-1", "--format=%s%n%n%b", "HEAD"); err == nil {
			subject, rest, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
			if title == "" {
				title = truncateRunes(strings.TrimSpace(subject), sandboxPRTitleMaxLen)
			}
			if body == "" {
				body = truncateRunes(strings.TrimSpace(rest), sandboxPRBodyMaxLen)
			}
		}
	}
	if title == "" {
		title = fmt.Sprintf("[%s] sandbox changes", agent)
	}
	if body == "" {
		body = fmt.Sprintf("Changes produced by hive agent `%s` in a credential-free sandbox run.", agent)
	}
	return title, body
}

// readWorkspaceText returns the trimmed contents of path, bounded to max
// runes, or "" when the file is absent or unreadable. The title file is
// reduced to its first line so a stray paragraph cannot become a PR title.
func readWorkspaceText(path string, max int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(string(data))
	if filepath.Base(path) == filepath.Base(sandboxPRTitleRelPath) {
		text, _, _ = strings.Cut(text, "\n")
		text = strings.TrimSpace(text)
	}
	return truncateRunes(text, max)
}

func truncateRunes(s string, max int) string { return textutil.Runes(s, max) }
