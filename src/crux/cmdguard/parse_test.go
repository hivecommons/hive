package cmdguard

import "testing"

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
