package bobguard

import (
	"strings"
	"testing"
)

// TestEnvHookCommand pins the fleet-wide hook form: rules ride the named env
// var, and the command still fails closed.
func TestEnvHookCommand(t *testing.T) {
	cmd := EnvHookCommand("/usr/local/bin/hive-bob-guard", "HIVE_CMD_GUARD_DENY")
	want := `'/usr/local/bin/hive-bob-guard' check --deny-env HIVE_CMD_GUARD_DENY || exit 2`
	if cmd != want {
		t.Fatalf("EnvHookCommand = %q, want %q", cmd, want)
	}
	if !strings.Contains(cmd, GuardBinaryName+"' check") {
		t.Error("command must be recognizable as Hive's guard hook")
	}
}

// TestWithoutGuardHookRemovesOnlyHivesEntry pins the inverse merge: Hive's
// guard entry goes, operator hooks and sibling events stay.
func TestWithoutGuardHookRemovesOnlyHivesEntry(t *testing.T) {
	settings := map[string]any{"hooks": map[string]any{
		"SessionEnd": []any{map[string]any{"hooks": []any{map[string]any{"command": "audit-session"}}}},
		preToolUseEvent: []any{
			map[string]any{"hooks": []any{map[string]any{"command": "operator-hook"}}},
			map[string]any{"hooks": []any{map[string]any{"command": HookCommand("/bin/"+GuardBinaryName, []string{"sudo"})}}},
		},
	}}
	got := WithoutGuardHook(settings)
	hooks := got["hooks"].(map[string]any)
	groups := hooks[preToolUseEvent].([]any)
	if len(groups) != 1 {
		t.Fatalf("PreToolUse groups = %d, want 1 (the operator's)", len(groups))
	}
	cmds := hookCommandsOf(groups[0])
	if len(cmds) != 1 || cmds[0] != "operator-hook" {
		t.Fatalf("commands = %v, want the operator hook only", cmds)
	}
	if len(hooks["SessionEnd"].([]any)) != 1 {
		t.Error("SessionEnd must be untouched")
	}

	// Removing the last guard entry drops the empty event, and a settings
	// map with no hooks left loses the key entirely.
	only := map[string]any{"hooks": map[string]any{
		preToolUseEvent: []any{map[string]any{"hooks": []any{map[string]any{"command": EnvHookCommand("/bin/"+GuardBinaryName, "X")}}}},
	}}
	got := WithoutGuardHook(only)
	if _, present := got["hooks"]; present {
		t.Errorf("empty hooks object must be removed, got %v", got)
	}
}

// TestWithAndWithoutGuardHookRoundTrip pins that the fleet-wide entry is
// recognized by the same matcher as Bob's, so either form is replaced, not
// duplicated.
func TestWithAndWithoutGuardHookRoundTrip(t *testing.T) {
	settings := WithGuardHook(nil, EnvHookCommand("/bin/"+GuardBinaryName, "HIVE_CMD_GUARD_DENY"))
	if !hasGuardHook(settings) {
		t.Fatal("fleet-wide entry not recognized as the guard hook")
	}
	if got := WithoutGuardHook(settings); hasGuardHook(got) {
		t.Fatal("guard hook survived WithoutGuardHook")
	}
}

func hookCommandsOf(group any) []string {
	gm, _ := group.(map[string]any)
	items, _ := gm["hooks"].([]any)
	var out []string
	for _, it := range items {
		im, _ := it.(map[string]any)
		cmd, _ := im["command"].(string)
		out = append(out, cmd)
	}
	return out
}

// TestDecideStillAppliesBobProtectedPaths pins the facade: the Bob flavor
// keeps its workspace protection on top of the neutral core.
func TestDecideStillAppliesBobProtectedPaths(t *testing.T) {
	if d := Decide(nil, "echo '{}' > .bob/settings.json"); !d.Denied {
		t.Error("write to Bob settings must stay denied through the facade")
	}
	if d := Decide(nil, "cat .bob/settings.json"); d.Denied {
		t.Errorf("read of Bob settings must stay allowed: %s", d.Reason)
	}
	// The sensitive-path floor reaches Bob agents through the same facade.
	if d := Decide(nil, "cat /data/home/.claude/.credentials.json"); !d.Denied {
		t.Error("sensitive path must be denied for Bob agents too")
	}
}
