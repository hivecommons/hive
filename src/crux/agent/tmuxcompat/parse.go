package tmuxcompat

import (
	"fmt"
	"strings"
)

// splitArgv divides client arguments into commands. As in tmux, an argument
// ending in ; ends a command, and \; stands for a literal ;.
func splitArgv(argv []string) [][]string {
	var cmds [][]string
	var cur []string
	for _, a := range argv {
		if !strings.HasSuffix(a, ";") {
			cur = append(cur, a)
			continue
		}
		a = a[:len(a)-1]
		if strings.HasSuffix(a, `\`) {
			cur = append(cur, a[:len(a)-1]+";")
			continue
		}
		if a != "" {
			cur = append(cur, a)
		}
		if len(cur) > 0 {
			cmds = append(cmds, cur)
		}
		cur = nil
	}
	if len(cur) > 0 {
		cmds = append(cmds, cur)
	}
	return cmds
}

// parseCommands reads commands from a string, as if-shell takes them.
func parseCommands(s string) ([][]string, error) {
	var cmds [][]string
	var cur []string
	var word strings.Builder
	inWord := false
	endWord := func() {
		if inWord {
			cur = append(cur, word.String())
			word.Reset()
			inWord = false
		}
	}
	endCommand := func() {
		endWord()
		if len(cur) > 0 {
			cmds = append(cmds, cur)
			cur = nil
		}
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case ' ', '\t':
			endWord()
		case ';', '\n':
			endCommand()
		case '\\':
			if i++; i < len(s) {
				word.WriteByte(s[i])
				inWord = true
			}
		case '\'':
			n := strings.IndexByte(s[i+1:], '\'')
			if n < 0 {
				return nil, fmt.Errorf("unterminated quote")
			}
			word.WriteString(s[i+1 : i+1+n])
			inWord = true
			i += n + 1
		case '"':
			inWord = true
			for i++; ; i++ {
				if i >= len(s) {
					return nil, fmt.Errorf("unterminated quote")
				}
				if s[i] == '"' {
					break
				}
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				word.WriteByte(s[i])
			}
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	endCommand()
	return cmds, nil
}

// flags are parsed command options.
type flags struct {
	set  map[byte]string
	args []string
}

func (f flags) has(c byte) bool {
	_, ok := f.set[c]
	return ok
}

// parseFlags reads options in getopt style; spec lists the letters, each
// followed by : if it takes a value. Options end at the first argument.
func parseFlags(name, spec string, args []string) (flags, error) {
	f := flags{set: map[byte]string{}}
	for len(args) > 0 {
		a := args[0]
		if a == "--" {
			args = args[1:]
			break
		}
		if len(a) < 2 || a[0] != '-' {
			break
		}
		args = args[1:]
		for i := 1; i < len(a); i++ {
			at := strings.IndexByte(spec, a[i])
			if at < 0 || a[i] == ':' {
				return f, fmt.Errorf("command %s: unknown flag -%c", name, a[i])
			}
			if at+1 == len(spec) || spec[at+1] != ':' {
				f.set[a[i]] = ""
				continue
			}
			if i+1 < len(a) {
				f.set[a[i]] = a[i+1:]
			} else if len(args) > 0 {
				f.set[a[i]], args = args[0], args[1:]
			} else {
				return f, fmt.Errorf("command %s: -%c expects an argument", name, a[i])
			}
			break
		}
	}
	f.args = args
	return f, nil
}
