package main

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/knowledge"
	"github.com/hivecommons/hive/pkg/taskworkflow"
)

// A step kick carries the primer's sections and an approved fix, ahead of the
// framed prompt, and a section that does not fit under the kick limit is not
// sent (#24447, #24455).
func TestTaskRuntimeKickPrimesStep(t *testing.T) {
	store := knowledge.NewResolutionStore(t.TempDir())
	rec, err := store.Record("playwright timed out waiting for selector #login", "Raise the wait to 30s.", "ann", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Approve(rec.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	f := &fakeTaskMgr{}
	var gotRoom int
	rt := taskRuntime{
		mgr: f,
		primer: func(agent, prompt string, maxBytes int) string {
			gotRoom = maxBytes
			return "## Requested Skills\n\nSKILL-BODY\n\n"
		},
		resolutions: store,
	}
	prompt := "framing\n\nretry: Playwright timed out waiting for selector #login"
	if _, err := rt.Kick("bob-1", prompt); err != nil {
		t.Fatal(err)
	}
	msg := f.messages[0]
	if !strings.HasSuffix(msg, prompt) || !strings.Contains(msg, "SKILL-BODY") || !strings.Contains(msg, "Raise the wait to 30s.") {
		t.Fatalf("kick message = %q", msg)
	}
	if gotRoom <= 0 || gotRoom >= taskworkflow.MaxKickPromptLen-len(prompt) {
		t.Fatalf("primer room = %d, want the room left after the prompt and the fix", gotRoom)
	}
}

// With no primer or store the prompt is sent unchanged.
func TestTaskRuntimeKickUnprimed(t *testing.T) {
	f := &fakeTaskMgr{}
	if _, err := (taskRuntime{mgr: f}).Kick("bob-1", "plain"); err != nil || f.messages[0] != "plain" {
		t.Fatalf("messages = %q, err %v", f.messages, err)
	}
}
