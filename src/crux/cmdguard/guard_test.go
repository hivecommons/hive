package cmdguard

import (
	"errors"
	"strings"
	"testing"
)

// TestDecideSensitivePathsDeniedByEveryRoute pins the sensitive-path floor on
// the command route: any command whose text names a credential file or token
// store is refused, however it is wrapped (hivecommons/hive#27900).
func TestDecideSensitivePathsDeniedByEveryRoute(t *testing.T) {
	denied := []string{
		"cat /data/home/.claude/.credentials.json",
		"cat ~/.claude/.credentials.json",
		"head -c 100 /data/home/.copilot/config.json",
		"python3 -c \"open('/data/home/.claude/.credentials.json').read()\"",
		"python3 -c \"print(open('~/.codex/auth.json').read())\"",
		"echo x > /data/home/.claude/.credentials.json",
		"cp /data/secrets/github-app.pem /tmp/x",
		"ls /data/secrets",
		"cat /etc/hive/hive.yaml",
		"tar czf /tmp/x.tgz /data/home/.gemini/oauth_creds.json",
		"bash -c 'cat /data/home/.claude/.credentials.json'",
		"base64 /data/copilot-user-token",
		"cat /data/hive.yaml.runtime",
		// Other spellings of the same paths.
		"cat /data/./secrets/key.pem",
		"cat /data//secrets/key.pem",
		"cat /data/x/../secrets/key.pem",
		"cat /data/home/.claude/./.credentials.json",
		"python3 -c \"open('/data/x/../secrets/key.pem'); open('a/..')\"",
		"cat /data/\".\"/secrets/key.pem",
		"wc -l < /data/sec''rets/key.pem",
		"bash -c 'cat /data//secrets/key.pem'",
	}
	for _, c := range denied {
		if d := Decide(testDeny, c); !d.Denied {
			t.Errorf("Decide(%q) allowed, want denied", c)
		}
	}
	allowed := []string{
		"cat src/crux/agent/manager_credentials.go",
		"cat /data/home/README",
		"cat /data/./home/README",
		"ls /data",
		"cat hive.yaml.example",
		"echo sudo",
		"git status",
	}
	for _, c := range allowed {
		if d := Decide(testDeny, c); d.Denied {
			t.Errorf("Decide(%q) denied (%s), want allowed", c, d.Reason)
		}
	}
}

// TestCheckHookSensitivePaths pins the tool route: a file-access tool whose
// path input names a credential file is refused even though no command is
// visible to the hook.
func TestCheckHookSensitivePaths(t *testing.T) {
	cases := []struct {
		name, payload string
		denied        bool
	}{
		{"read credential", `{"tool_name":"Read","tool_input":{"file_path":"/data/home/.claude/.credentials.json"}}`, true},
		{"read credential relative", `{"tool_name":"Read","tool_input":{"file_path":"~/.claude/.credentials.json"}}`, true},
		{"read token store", `{"tool_name":"Read","tool_input":{"file_path":"/data/secrets/key.pem"}}`, true},
		{"read dot segment", `{"tool_name":"Read","tool_input":{"file_path":"/data/./secrets/key.pem"}}`, true},
		{"grep doubled slash", `{"tool_name":"Grep","tool_input":{"path":"/data//secrets","pattern":"key"}}`, true},
		{"notebook dot-dot segment", `{"tool_name":"NotebookEdit","tool_input":{"notebook_path":"/data/my dir/../secrets/key.pem"}}`, true},
		{"grep credential dir", `{"tool_name":"Grep","tool_input":{"path":"/data/secrets","pattern":"key"}}`, true},
		{"edit credential", `{"tool_name":"Edit","tool_input":{"file_path":"/data/home/.copilot/config.json","old_string":"a"}}`, true},
		{"notebook credential", `{"tool_name":"NotebookEdit","tool_input":{"notebook_path":"/data/home/.claude/.credentials.json"}}`, true},
		{"unknown tool path key", `{"tool_name":"mcp__fs__read","tool_input":{"path":"/data/copilot-user-token"}}`, true},
		{"read source mentioning path", `{"tool_name":"Read","tool_input":{"file_path":"src/docs/credentials.md"}}`, false},
		{"read ordinary file", `{"tool_name":"Read","tool_input":{"file_path":"src/a.go"}}`, false},
		{"write elsewhere", `{"tool_name":"Write","tool_input":{"file_path":"src/a.go","content":"x"}}`, false},
		{"command route still checked", `{"tool_name":"Bash","tool_input":{"command":"cat /etc/hive/hive.yaml"}}`, true},
		{"command route deny rules", `{"tool_name":"Bash","tool_input":{"command":"bash -c 'sudo ls'"}}`, true},
	}
	for _, c := range cases {
		got := CheckHook(strings.NewReader(c.payload), testDeny)
		if got.Denied != c.denied {
			t.Errorf("%s: denied=%v (%s), want %v", c.name, got.Denied, got.Reason, c.denied)
		}
	}
}

// TestCheckHookSensitivePathNotContentScanned pins a deliberate limit: only
// path-shaped inputs and command strings are checked, so an agent can still
// WRITE a document that mentions a credential path.
func TestCheckHookSensitivePathNotContentScanned(t *testing.T) {
	payload := `{"tool_name":"Write","tool_input":{"file_path":"docs/credentials.md","content":"never cat /data/home/.claude/.credentials.json"}}`
	if d := CheckHook(strings.NewReader(payload), testDeny); d.Denied {
		t.Errorf("content mentioning a sensitive path was denied: %s", d.Reason)
	}
}

// TestProtectedMarkersOptional pins the split between the neutral floor and
// the backend-specific protected paths: a Guard built without Options
// does not enforce them, one built with them does.
func TestProtectedMarkersOptional(t *testing.T) {
	const cmd = "echo '{}' > .bob/settings.json"
	if d := Decide(testDeny, cmd); d.Denied {
		t.Errorf("neutral Decide must not deny Bob-protected paths: %s", d.Reason)
	}
	g := New(testDeny, Options{Protected: []string{".bob/settings"}})
	if d := g.Decide(cmd); !d.Denied {
		t.Error("Decide with protected markers must deny the write")
	}
	if d := g.Decide("cat .bob/settings.json"); d.Denied {
		t.Errorf("reading a protected path must stay allowed: %s", d.Reason)
	}
	for _, c := range []string{
		"echo '{}' > .bob//settings.json", "rm .bob/x/../settings.json", `rm .bob/"."/settings.json`,
		"rm .bob/settings.json", "cat x > .bob/settings.json", "sed -i s/x/y/ .bob/settings.json",
	} {
		if d := g.Decide(c); !d.Denied {
			t.Errorf("Decide(%q) allowed, want denied", c)
		}
	}
	edit := `{"tool_name":"Write","tool_input":{"file_path":".bob/./settings.json","content":"{}"}}`
	if d := g.CheckHook(strings.NewReader(edit)); !d.Denied {
		t.Error("an edit through another spelling of a protected path must be denied")
	}
}

func TestProtectedDirectoryAndFileContents(t *testing.T) {
	g := New(nil, Options{Protected: []string{".claude/settings.json"}})
	for _, cmd := range []string{"rm -rf ~/.claude", "mv .claude elsewhere", "rm -rf $HOME/.claude/./", "rm -rf ~/.clau''de"} {
		if d := g.Decide(cmd); !d.Denied {
			t.Errorf("Decide(%q) allowed removal of a protected directory", cmd)
		}
	}
	for _, cmd := range []string{"ls ~/.claude", "rm ~/.claude/history.jsonl", "rm ~/.claude.json", "rm project.claude"} {
		if d := g.Decide(cmd); d.Denied {
			t.Errorf("Decide(%q) denied (%s), want allowed", cmd, d.Reason)
		}
	}
	for _, payload := range []string{
		`{"tool_name":"Write","tool_input":{"file_path":"docs/guard.md","content":"Protect .claude/settings.json"}}`,
		`{"tool_name":"Edit","tool_input":{"file_path":"docs/guard.md","old_string":".claude/settings.json","new_string":"~/.claude/settings.json"}}`,
	} {
		if d := g.CheckHook(strings.NewReader(payload)); d.Denied {
			t.Errorf("CheckHook(%q) denied content: %s", payload, d.Reason)
		}
	}
	move := `{"tool_name":"Move","tool_input":{"source":"~/.claude/","destination":"/tmp/old"}}`
	if d := g.CheckHook(strings.NewReader(move)); !d.Denied {
		t.Error("moving a protected directory must be denied")
	}
}

func TestGuardCheckHookMatchesPackageLevel(t *testing.T) {
	payload := `{"tool_name":"Bash","tool_input":{"command":"xargs sudo"}}`
	want := CheckHook(strings.NewReader(payload), testDeny)
	got := New(testDeny, Options{}).CheckHook(strings.NewReader(payload))
	if want.Denied != got.Denied || got.Rule != want.Rule {
		t.Errorf("Guard.CheckHook = %+v, want %+v", got, want)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestCheckHookDeniesUnreadableAndOversizePayloads(t *testing.T) {
	if d := CheckHook(failingReader{}, testDeny); !d.Denied {
		t.Error("an unreadable payload must be denied")
	}
	big := strings.NewReader(strings.Repeat("a", MaxHookPayloadBytes+10))
	if d := CheckHook(big, testDeny); !d.Denied {
		t.Error("an oversize payload must be denied")
	}
}
