package bobguard

import (
	"strings"
	"testing"
)

func TestDecideProtectsHiveSettings(t *testing.T) {
	for _, c := range []string{
		"echo '{}' > .bob/settings.json",
		"rm .bob/settings.json",
		"sed -i s/x/y/ .bob/settings.json",
		"cat x > .bob/settings.json",
		"mv /tmp/x .bob/hooks/guard",
	} {
		if d := Decide(nil, c); !d.Denied {
			t.Errorf("Decide(%q) allowed; want denied", c)
		}
	}
}

func TestCheckHookProtectsBobSettings(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		denied        bool
	}{
		{"read tool", `{"tool_name":"read_file","tool_input":{"path":".bob/settings.json"}}`, false},
		{"write to settings", `{"tool_name":"write_file","tool_input":{"path":".bob/settings.json","content":"{}"}}`, true},
		{"deny rule", `{"tool_name":"execute_command","tool_input":{"command":"bash -c 'sudo ls'"}}`, true},
		{"ordinary command", `{"tool_name":"execute_command","tool_input":{"command":"git status"}}`, false},
	} {
		got := CheckHook(strings.NewReader(tc.payload), []string{"sudo"})
		if got.Denied != tc.denied {
			t.Errorf("%s: denied=%v (%s), want %v", tc.name, got.Denied, got.Reason, tc.denied)
		}
	}
}
