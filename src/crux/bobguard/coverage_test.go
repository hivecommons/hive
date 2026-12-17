package bobguard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecideParserSyntaxForms(t *testing.T) {
	denied := []string{
		"bash <<EOF\nsudo ls\nEOF",
		"bash <<-EOF\n\tsudo ls\n\tEOF",
		`bash <<< "sudo ls"`,
		"cat <(sudo ls)",
		`echo "$(sudo ls)"`,
		"echo `sudo ls`",
		`echo "a \" $(sudo ls)"`,
		"echo 'unterminated",
		`echo "unterminated`,
		"echo $(ls",
		"echo `ls",
		"echo $'abc",
		"echo ${x",
		"echo $(echo 'x)",
		`echo $(echo "x)`,
	}
	for _, c := range denied {
		if d := Decide(testDeny, c); !d.Denied {
			t.Errorf("Decide(%q) allowed, want denied", c)
		}
	}
	allowed := []string{
		"cat <<-EOF\n\tbody\n\tEOF",
		"cat <<EOF\nsudo not a command\nEOF",
		`cat <<< "hi"`,
		"ls 2>&1",
		"ls &> out.txt",
		"ls >| out.txt",
		"ls 2>/dev/null",
		"diff <(ls) >(cat)",
		"# only a comment",
		"ls # sudo in a comment",
		`echo $'a\'b'`,
		"echo ${HOME}/x",
		`echo "q \" \\ \$x \` + "`" + `"`,
		"echo a\\\nb",
		"echo trailing $",
		"echo \"line\\\ncontinued\"",
		"echo 'single' \"double\" plain",
	}
	for _, c := range allowed {
		if d := Decide(testDeny, c); d.Denied {
			t.Errorf("Decide(%q) denied (%s), want allowed", c, d.Reason)
		}
	}
}

func TestDecideWrapperEdges(t *testing.T) {
	for _, c := range []string{
		"env --", "env -i", "command -v sudo", "timeout", "xargs", "nohup", "sudo", "find . -exec",
		"git push --force=true", "oc adm policy", "git -C x push --force",
		"watch -n 1 rm -rf x", "flock -c 'rm -rf x' lockfile", "su -c 'rm -rf x'",
		"xargs -I{} rm -rf {}", "ionice -c 3 rm -rf x", "stdbuf -oL rm -rf x",
		"setsid --fork rm -rf x", "chroot /r rm -rf x", "strace -f rm -rf x", "eval 'rm -rf x'",
		"find . -execdir rm -rf {} +", "find . -ok rm -rf {} ;",
		"env --unknown-long rm -rf x", "xargs -- rm -rf", "xargs --max-args=1 rm -rf",
		"timeout --signal=KILL 5 rm -rf x", "sh -lc 'rm -rf x'", "bash -x -c 'rm -rf x'",
	} {
		_ = Decide(testDeny, c)
	}
	for _, c := range []string{
		"xargs -- rm -rf", "xargs --max-args=1 rm -rf", "env --unknown-long rm -rf x",
		"timeout --signal=KILL 5 rm -rf x", "git -C x push --force",
	} {
		if d := Decide(testDeny, c); !d.Denied {
			t.Errorf("Decide(%q) allowed, want denied", c)
		}
	}
	if d := Decide(testDeny, ""); d.Denied {
		t.Errorf("empty command denied: %s", d.Reason)
	}
	if d := Decide(testDeny, "   \n\t "); d.Denied {
		t.Errorf("blank command denied: %s", d.Reason)
	}
}

func TestSettingsHelpersTolerateOddShapes(t *testing.T) {
	merged := MergeDeniedCommands(nil, []string{"sudo"})
	if merged == nil {
		t.Fatal("nil settings must yield a map")
	}
	odd := map[string]any{"approval": map[string]any{"allowedExecutors": []any{
		"junk",
		map[string]any{"toolId": "other", "deniedCommands": []any{"keep"}},
		map[string]any{"toolId": executeCommandTool, "deniedCommands": []any{"old", 7}},
	}}}
	out := MergeDeniedCommands(odd, []string{"sudo"})
	raw := strings.Join(deniedOf(out), ",")
	if !strings.Contains(raw, "old") || !strings.Contains(raw, "sudo") {
		t.Errorf("denied commands = %q, want old and sudo", raw)
	}

	hooked := map[string]any{"hooks": map[string]any{preToolUseEvent: []any{
		"junk",
		map[string]any{"hooks": []any{map[string]any{"command": "echo user"}}},
		map[string]any{"hooks": "bad"},
	}}}
	got := WithGuardHook(hooked, HookCommand("/bin/"+GuardBinaryName, []string{"sudo"}))
	if !hasGuardHook(got) {
		t.Error("guard hook missing after WithGuardHook")
	}
	if WithGuardHook(nil, "x") == nil {
		t.Error("nil settings must yield a map")
	}
	if isGuardHook("not a map") {
		t.Error("a non-map hook is not the guard")
	}
}

func deniedOf(settings map[string]any) []string {
	var out []string
	approval, _ := settings["approval"].(map[string]any)
	execs, _ := approval["allowedExecutors"].([]any)
	for _, e := range execs {
		m, ok := e.(map[string]any)
		if !ok || m["toolId"] != executeCommandTool {
			continue
		}
		list, _ := m["deniedCommands"].([]string)
		out = append(out, list...)
	}
	return out
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestCheckHookDeniesUnreadableAndOversizePayloads(t *testing.T) {
	if d := CheckHook(failingReader{}, testDeny); !d.Denied {
		t.Error("an unreadable payload must be denied")
	}
	big := strings.NewReader(strings.Repeat("a", maxHookPayloadBytes+10))
	if d := CheckHook(big, testDeny); !d.Denied {
		t.Error("an oversize payload must be denied")
	}
}

func TestInstallWorkspaceRefusesUnreadableAndUnwritableTargets(t *testing.T) {
	bin := fakeGuardBinary(t)
	dirTarget := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dirTarget, ".bob", "settings.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := InstallWorkspace(dirTarget, bin, []string{"sudo"}); err == nil {
		t.Error("a settings path that is a directory must fail")
	}
	file := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := InstallWorkspace(file, bin, []string{"sudo"}); err == nil {
		t.Error("a workspace that is a file must fail")
	}
}
