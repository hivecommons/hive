package dashboard

import (
	"encoding/json"
	"testing"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

func TestIssueAssignmentPlainTextAgentFooter(t *testing.T) {
	hub, s := covK2Hub(t)
	for i, enabled := range []bool{true, false, true} {
		s.deps.Config.Project.PlainTextAgentFooter = enabled
		oneActionableIssueN(s, i)
		c := &ContributorConnection{
			profile:    &ContributorProfile{GitHubUsername: "footer-user", ContributorID: "c-footer", TrustTier: "trusted"},
			cliBackend: "claude",
		}
		msg := hub.selectTask(c)
		if msg == nil || msg.Type != "task_assign" || msg.PlainTextAgentFooter != enabled {
			t.Fatalf("enabled=%v: assignment = %+v", enabled, msg)
		}
		hub.rollbackAssignment(c, msg.TaskID)
	}
}

func TestFixAssignmentPlainTextAgentFooter(t *testing.T) {
	hub, s := covK2Hub(t)
	c := &ContributorConnection{}
	for i, mode := range []fixqueue.Mode{fixqueue.ModePreempt, fixqueue.ModeSpawn, fixqueue.ModeBoundary} {
		enabled := i != 1
		s.deps.Config.Project.PlainTextAgentFooter = enabled
		msg := hub.sendFixTask(c, "footer-user", &fixqueue.Dispatch{
			ID: string(mode), Mode: mode, Items: []fixqueue.Item{{Repo: "org/repo", Number: i + 1}},
		}, mode != fixqueue.ModeBoundary)
		if msg.PlainTextAgentFooter != enabled {
			t.Fatalf("mode=%s enabled=%v: assignment = %+v", mode, enabled, msg)
		}
	}
}

func TestWSMessagePlainTextAgentFooterJSON(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		data, err := json.Marshal(WSMessage{Type: "task_assign", PlainTextAgentFooter: enabled})
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(data, &payload); err != nil {
			t.Fatal(err)
		}
		if value, ok := payload["plain_text_agent_footer"]; enabled && (!ok || value != true) || !enabled && ok {
			t.Fatalf("enabled=%v: payload=%s", enabled, data)
		}
	}
	var msg WSMessage
	if err := json.Unmarshal([]byte(`{"type":"task_assign"}`), &msg); err != nil || msg.PlainTextAgentFooter {
		t.Fatalf("missing field: msg=%+v err=%v", msg, err)
	}
}
