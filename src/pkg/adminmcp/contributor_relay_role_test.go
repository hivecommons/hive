package adminmcp

import (
	"context"
	"strings"
	"testing"
)

// contributor.agent_role can name one relay, like the "Acting as" menu.
func TestContributorAgentRoleForOneRelay(t *testing.T) {
	op := contributorAgentRoleOp{}
	args := map[string]any{"contributor_id": "c-alice", "agent_role": "quality", "session": "one"}
	preview, err := op.Preview(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := preview.Request.Body.(map[string]any); body["session"] != "one" || !strings.Contains(preview.Summary, "(relay one)") {
		t.Errorf("role for one relay previews %q with body %v", preview.Summary, preview.Request.Body)
	}
	delete(args, "session")
	if preview, err = op.Preview(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	body, _ := preview.Request.Body.(map[string]any)
	if _, has := body["session"]; has || !strings.Contains(preview.Summary, "(all relays)") {
		t.Errorf("role for all relays previews %q with body %v", preview.Summary, preview.Request.Body)
	}
	if _, ok := op.InputSchema()["properties"].(map[string]any)["session"]; !ok {
		t.Errorf("the input schema has no session")
	}
}
