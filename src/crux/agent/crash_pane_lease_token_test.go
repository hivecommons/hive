package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/taskmcp"
)

// realLaunchLine builds a Claude launch line the way the manager does, with a
// real minted task MCP launch token in its --mcp-config URL.
func realLaunchLine(t *testing.T) (line, tok string) {
	t.Helper()
	tok, _, err := taskmcp.MintLeaseToken([]byte("lease-secret"), taskmcp.LeaseTokenClaims{
		TaskID: "task-1", Identity: "reviewer", Repo: "owner/repo", Number: 7,
		ExpiresAt: time.Now().Add(time.Hour),
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	scope := taskmcp.LaunchScope{TaskID: "task-1", Repo: "owner/repo", Number: 7}
	cfg := withTaskMCPConnection(config.AgentConfig{Backend: "claude"}, "http://127.0.0.1:3002/api/contribute/mcp", scope, tok)
	line = withCLIExitEcho("$ export HIVE_AGENT=reviewer; /usr/local/bin/claude --model claude-sonnet-5" + connectionMCPFlags(cfg.Connections, "claude"))
	if !strings.Contains(line, tok) {
		t.Fatalf("fixture: launch line does not carry the token: %q", line)
	}
	return line, tok
}

// assertNoTokenPiece fails when any 8-character run of the token's body
// survives in got.
func assertNoTokenPiece(t *testing.T, label, got, tok string) {
	t.Helper()
	flat := strings.ReplaceAll(got, "\n", "")
	body := strings.TrimPrefix(tok, taskmcp.LeaseTokenPrefix)
	for i := 0; i+8 <= len(body); i++ {
		if strings.Contains(flat, body[i:i+8]) {
			t.Fatalf("%s: token piece %q survives in %q", label, body[i:i+8], got)
		}
	}
}

func wrapLaunchRows(s string, width int) []string {
	var rows []string
	for s != "" {
		n := min(width, len(s))
		rows = append(rows, s[:n])
		s = s[n:]
	}
	return rows
}

// The pane wraps the launch line at its width, so "token=" and the token can
// be split at any column, and the crash tail can open inside the token. Every
// combination must come out masked, and the pane's own last lines must stay.
func TestCrashPaneTailMasksWrappedLaunchTokenAtEveryColumn(t *testing.T) {
	line, tok := realLaunchLine(t)
	after := []string{"error: unknown option '--mcp-server'", cliExitMarker + "1", "hive-reviewer@host:/data/agents/reviewer$ "}
	for width := 8; width <= len(line); width += 11 {
		rows := wrapLaunchRows(line, width)
		// Fewer lines after the launch line move the tail's top edge up
		// through the wrapped token.
		for keep := 0; keep <= len(after); keep++ {
			pane := strings.Join(append(append([]string{"$ "}, rows...), after[:keep]...), "\n")
			label := "keep"
			got := crashPaneTail(pane)
			assertNoTokenPiece(t, label, got, tok)
			if keep > 0 && !strings.Contains(got, after[keep-1]) {
				t.Fatalf("crash tail lost the pane's last line: %q", got)
			}
		}
	}
}
