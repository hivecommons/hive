package bobguard

import (
	"strings"
	"testing"
)

var testDeny = []string{"sudo", "rm -rf", "kubectl delete", "git push --force", "oc adm"}

func TestDecideDeniesDirectAndBypassForms(t *testing.T) {
	denied := []string{
		"sudo apt install x",
		"/usr/bin/sudo ls",
		`\sudo ls`,
		"rm -rf /",
		"rm -r -f /tmp/x",
		"rm -fr /tmp/x && echo done",
		"ls; rm -rf build",
		"ls | xargs sudo",
		"echo a || sudo ls",
		"echo a & sudo ls",
		"FOO=1 BAR=2 rm -rf x",
		"env FOO=1 rm -rf x",
		"env -i -u HOME rm -rf x",
		"command rm -rf x",
		"exec rm -rf x",
		"nohup rm -rf x",
		"timeout 5 rm -rf x",
		"nice -n 5 rm -rf x",
		"bash -c 'rm -rf x'",
		"sh -c \"echo hi; sudo ls\"",
		"bash -lc 'rm -rf x'",
		"bash -c 'bash -c \"sudo ls\"'",
		"zsh -ec 'kubectl delete pod x'",
		"xargs rm -rf",
		"printf x | xargs -I{} rm -rf {}",
		"xargs -n1 -P4 sh -c 'rm -rf x'",
		"find . -name x -exec rm -rf {} +",
		"find . -exec sudo ls {} \\;",
		"echo $(sudo ls)",
		"echo `sudo ls`",
		`echo "$(sudo ls)"`,
		"cat <(sudo ls)",
		"eval 'rm -rf x'",
		"eval rm -rf x",
		"su -c 'rm -rf x' root",
		"sudo -u root rm",
		"sudo --user root ls",
		"kubectl -n prod delete pod x",
		"oc --namespace x adm policy",
		"git -C repo push origin --force",
		"( rm -rf x )",
		"{ rm -rf x; }",
		"if true; then rm -rf x; fi",
		"for f in a b; do rm -rf $f; done",
		"while true; do sudo ls; done",
		"bash <<EOF\nrm -rf x\nEOF",
		"bash <<< 'rm -rf x'",
		"flock /tmp/l rm -rf x",
		"flock -c 'rm -rf x' /tmp/l",
		"env -S 'rm -rf x'",
		"$cmd -rf x",
		"\"$CMD\" x",
		"r''m -rf x",
		"$'\\x72m' -rf x",
		"rm${IFS}-rf x",
		"/bin/s?do ls",
		"echo 'unterminated",
		"echo $(sudo ls",
		"timeout --signal TERM 5 rm -rf x",
	}
	for _, c := range denied {
		if d := Decide(testDeny, c); !d.Denied {
			t.Errorf("Decide(%q) allowed; want denied", c)
		}
	}
}

func TestDecideAllowsOrdinaryWork(t *testing.T) {
	allowed := []string{
		"ls -la",
		"git status",
		"git push origin main",
		"git commit -m 'sudo is not run here'",
		"rm file.txt",
		"rm -r build",
		"echo sudo",
		"grep -r sudo .",
		"cat <<EOF\nsudo apt install x\nEOF",
		"bash script.sh",
		"command -v sudo",
		"kubectl get pods -n prod",
		"find . -name '*.go'",
		"go test ./... 2>&1 | tail -20",
		"npm run build && npm run lint",
		"FOO=bar make test",
		"cat .bob/settings.json",
		"echo $HOME/bin/tool",
		"$HOME/bin/tool --flag",
		"# sudo comment",
		"ls > out.txt 2>&1",
		"xargs -I{} echo {}",
	}
	for _, c := range allowed {
		if d := Decide(testDeny, c); d.Denied {
			t.Errorf("Decide(%q) denied (%s); want allowed", c, d.Reason)
		}
	}
}

func TestDecideProtectsHiveSettings(t *testing.T) {
	for _, c := range []string{
		"echo '{}' > .bob/settings.json",
		"rm .bob/settings.json",
		"sed -i s/x/y/ .bob/settings.json",
		"cat x > .bob/settings.json",
		"mv /tmp/x .bob/hooks/guard",
	} {
		if d := Decide(testDeny, c); !d.Denied {
			t.Errorf("Decide(%q) allowed; want denied", c)
		}
	}
}

func TestDecideDeniedCarriesRule(t *testing.T) {
	d := Decide(testDeny, "ls && bash -c 'kubectl -n x delete pod y'")
	if !d.Denied || d.Rule != "kubectl delete" {
		t.Fatalf("got %+v, want rule kubectl delete", d)
	}
}

func TestDecideRefusesOversizeAndDeepInput(t *testing.T) {
	if d := Decide(testDeny, strings.Repeat("a", maxCommandBytes+1)); !d.Denied {
		t.Error("oversize command was allowed")
	}
	deep := "ls"
	for i := 0; i < maxDepth+2; i++ {
		deep = "bash -c '" + strings.ReplaceAll(deep, "'", `'\''`) + "'"
	}
	if d := Decide(testDeny, deep); !d.Denied {
		t.Error("deeply nested command was allowed")
	}
}

func TestCheckHookPayloads(t *testing.T) {
	cases := []struct {
		name, payload string
		denied        bool
	}{
		{"denied command", `{"tool_name":"execute_command","tool_input":{"command":"bash -c 'sudo ls'"}}`, true},
		{"allowed command", `{"tool_name":"execute_command","tool_input":{"command":"git status"}}`, false},
		{"other tool name with command", `{"tool_name":"shell","tool_input":{"command":"rm -rf x"}}`, true},
		{"read tool", `{"tool_name":"read_file","tool_input":{"path":".bob/settings.json"}}`, false},
		{"write to settings", `{"tool_name":"write_file","tool_input":{"path":".bob/settings.json","content":"{}"}}`, true},
		{"write elsewhere", `{"tool_name":"write_file","tool_input":{"path":"src/a.go","content":"x"}}`, false},
		{"malformed", `not json`, true},
		{"empty", ``, true},
	}
	for _, c := range cases {
		got := CheckHook(strings.NewReader(c.payload), testDeny)
		if got.Denied != c.denied {
			t.Errorf("%s: denied=%v (%s), want %v", c.name, got.Denied, got.Reason, c.denied)
		}
	}
}
