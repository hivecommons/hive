package crux

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFieldsDropsOddKeyNonStringKeyAndEmptyString(t *testing.T) {
	got := Fields("backend", "copilot", 7, "x", "model", "", "trigger", "governor", "dangling")
	want := map[string]any{"backend": "copilot", "trigger": "governor"}
	if len(got) != len(want) {
		t.Fatalf("Fields = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("Fields[%q] = %v, want %v", k, got[k], v)
		}
	}
}

func TestFieldsKeepsNonStringValues(t *testing.T) {
	got := Fields("count", 3, "ok", true)
	if got["count"] != 3 || got["ok"] != true {
		t.Fatalf("Fields = %v, want count=3 ok=true", got)
	}
}

func TestPRResultIsDuplicate(t *testing.T) {
	cases := []struct {
		name string
		r    PRResult
		want bool
	}{
		{"fresh", PRResult{Number: 1}, false},
		{"same head branch", PRResult{AlreadyExisted: true}, false},
		{"same tree", PRResult{AlreadyExisted: true, DuplicateTree: true}, true},
		{"guard redirected", PRResult{AlreadyExisted: true, DuplicateReason: "issue"}, true},
	}
	for _, tc := range cases {
		if got := tc.r.IsDuplicate(); got != tc.want {
			t.Errorf("%s: IsDuplicate = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAgentTokenCachePath(t *testing.T) {
	if got, want := AgentTokenCachePath(DefaultAgentTokenCacheDir, "guide"), "/var/run/hive-metrics/agent-tokens/gh-token-guide.cache"; got != want {
		t.Fatalf("AgentTokenCachePath = %q, want %q", got, want)
	}
	if got, want := AgentTokenCachePath("/tmp/x", "a"), "/tmp/x/gh-token-a.cache"; got != want {
		t.Fatalf("AgentTokenCachePath = %q, want %q", got, want)
	}
}

// The entrypoint's cache (group-readable for the agent's private group) is
// pre-created; the owner-only file the token deliverer makes when none was
// there is not, even though it exists on every later write.
func TestAgentTokenCachePreCreated(t *testing.T) {
	dir := t.TempDir()
	stat := func(name string, mode os.FileMode) os.FileInfo {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	if !AgentTokenCachePreCreated(stat("entrypoint", 0o640)) {
		t.Error("the entrypoint's 0640 cache was not recognised as pre-created")
	}
	if AgentTokenCachePreCreated(stat("self-created", 0o600)) {
		t.Error("an owner-only cache the deliverer created was reported as pre-created")
	}
	if AgentTokenCachePreCreated(nil) {
		t.Error("a missing cache was reported as pre-created")
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if AgentTokenCachePreCreated(info) {
		t.Error("a directory was reported as pre-created")
	}
}
