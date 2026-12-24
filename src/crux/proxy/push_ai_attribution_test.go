package proxy

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/prosefilter"
)

// The egress proxy refuses an in-pod lane push whose own commits credit an AI
// tool (hivecommons/hive#20620), and only those.
func TestPushRefusesLaneCommitWithAICoauthor(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	t.Setenv(prosefilter.AIAttributionEnv, "")
	lane := "scanner <scanner@hive.kubestellar.io>"
	person := "Andy <andy@example.com>"
	signoff := "Signed-off-by: scanner <scanner@hive.kubestellar.io>"
	cases := []struct {
		name    string
		commit  string
		refused bool
	}{
		{"lane commit with Claude trailer", testCommit(lane, lane, "fix\n\n"+signoff+"\nCo-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>", 1), true},
		{"lane commit with Copilot trailer", testCommit(lane, lane, "fix\n\n"+signoff+"\nCo-authored-by: Copilot <175728472+Copilot@users.noreply.github.com>", 1), true},
		{"lane commit with Generated with footer", testCommit(lane, lane, "fix\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)\n\n"+signoff, 1), true},
		{"lane commit with Claude Code sign-off", testCommit(lane, lane, "fix\n\n"+signoff+"\nSigned-off-by: Claude Code <noreply@anthropic.com>", 1), true},
		{"lane commit with human co-author", testCommit(lane, lane, "fix\n\n"+signoff+"\nCo-authored-by: dana <4+dana@users.noreply.github.com>", 1), false},
		{"lane commit signed and clean", testCommit(lane, lane, "fix\n\n"+signoff, 1), false},
		{"person commit with Claude trailer is the person's", testCommit(person, person, "fix\n\nCo-Authored-By: Claude <noreply@anthropic.com>", 1), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := testPackBody(t, [2]any{1, tc.commit})
			reason, refused, closeConn := pushSignoffRefusal(pushReq(body), "scanner", nil)
			if refused != tc.refused {
				t.Fatalf("refused = %v (%q), want %v", refused, reason, tc.refused)
			}
			if closeConn {
				t.Fatal("an attribution refusal must not close the connection")
			}
			if tc.refused && (!strings.Contains(reason, "AI tool attribution") || !strings.Contains(reason, "keep the lane's own Signed-off-by")) {
				t.Fatalf("reason must name the problem and the fix: %q", reason)
			}
		})
	}
}

func TestPushAIAttributionSwitchOff(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	t.Setenv(prosefilter.AIAttributionEnv, "false")
	lane := "scanner <scanner@hive.kubestellar.io>"
	msg := "fix\n\nSigned-off-by: scanner <scanner@hive.kubestellar.io>\nCo-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
	body := testPackBody(t, [2]any{1, testCommit(lane, lane, msg, 1)})
	if reason, refused, _ := pushSignoffRefusal(pushReq(body), "scanner", nil); refused {
		t.Fatalf("switch off must not refuse: %q", reason)
	}
}
