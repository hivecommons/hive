// Package cmdguard is the backend-neutral shell-aware command guard. It
// parses a command the way a shell would (`bash -c`, `xargs`, `$(...)`,
// chained commands, env prefixes) and applies per-agent deny rules before the
// command runs. It also checks command text and file-tool path inputs for
// literal credential and token paths (hivecommons/hive#27900).
//
// The guard is a command-name floor, not a boundary: matching is lexical, so
// an indirect reference a rule does not spell out stays outside its reach.
// Backends wire it wherever they can observe a tool call before it runs (a
// PreToolUse-style hook; crux/bobguard renders it for Bob and Claude Code,
// whose hook payload and settings shapes it was extracted from). Backends
// with no such hook stay on their sandbox.
package cmdguard

import (
	"path"
	"slices"
	"strings"
	"unicode"
)

const (
	// maxCommandBytes bounds the parser; anything longer is refused.
	maxCommandBytes = 64 * 1024
	// maxDepth bounds nested `bash -c`, `$(...)` and wrapper recursion.
	maxDepth = 8
)

// Decision is the outcome of checking one command.
type Decision struct {
	Denied bool
	// Rule is the deny rule that matched; empty for parse-level refusals.
	Rule   string
	Reason string
}

// Options carries the backend-specific parts of a Guard.
type Options struct {
	// Protected names path markers that guard the enforcement mechanism's
	// own files: a command that writes them, or runs a non-read command
	// against them, is denied, while reads stay allowed. Nil (the default)
	// when the backend has no such files — the sensitive-path floor below
	// always applies regardless.
	Protected []string
}

// Guard applies one set of deny rules. Build it with New; the zero value
// enforces only the sensitive-path floor.
type Guard struct {
	rules     []rule
	protected []string
}

// New returns a Guard for the deny rules under opts.
func New(deny []string, opts Options) *Guard {
	return &Guard{rules: parseRules(deny), protected: opts.Protected}
}

// Decide reports whether command may run under the deny rules. It fails
// closed: a command it cannot parse, or whose command word is not statically
// known, is denied.
func Decide(deny []string, command string) Decision {
	return New(deny, Options{}).Decide(command)
}

// Decide reports whether command may run under the Guard's deny rules.
func (g *Guard) Decide(command string) Decision {
	return g.checkString(command, 0)
}

type rule struct {
	raw   string
	words []string
}

func parseRules(deny []string) []rule {
	var out []rule
	for _, d := range deny {
		raw := strings.TrimSpace(d)
		w := strings.Fields(strings.TrimSuffix(strings.TrimSuffix(raw, ":*"), "*"))
		if len(w) == 0 {
			continue
		}
		w[0] = path.Base(w[0])
		out = append(out, rule{raw: raw, words: w})
	}
	return out
}

func refuse(r, reason string) Decision { return Decision{Denied: true, Rule: r, Reason: reason} }

func (g *Guard) checkString(s string, depth int) Decision {
	if depth > maxDepth {
		return refuse("", "command nesting is too deep to inspect")
	}
	if len(s) > maxCommandBytes {
		return refuse("", "command is too long to inspect")
	}
	const sensitive = "command touches a sensitive credential or token path"
	if TouchesSensitivePath(s) {
		return refuse("", sensitive)
	}
	p, err := parse(s)
	if err != nil {
		return refuse("", "command could not be parsed: "+err.Error())
	}
	// Quoting can split a path in s that the shell joins back together.
	if slices.ContainsFunc(p.words, TouchesSensitivePath) {
		return refuse("", sensitive)
	}
	for _, sub := range p.subs {
		if d := g.checkString(sub, depth+1); d.Denied {
			return d
		}
	}
	for _, words := range p.cmds {
		if d := g.checkWords(words, depth); d.Denied {
			return d
		}
	}
	return g.checkProtectedPaths(s, p)
}

var reservedWords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "do": true,
	"while": true, "until": true, "!": true, "{": true, "}": true, "time": true,
	"coproc": true,
}

var shells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true,
	"ash": true, "fish": true, "csh": true, "tcsh": true,
}

func isAssignment(w string) bool {
	i := strings.IndexByte(w, '=')
	if i <= 0 {
		return false
	}
	for j, r := range w[:i] {
		if r == '_' || unicode.IsLetter(r) || (j > 0 && unicode.IsDigit(r)) {
			continue
		}
		return false
	}
	return true
}

func isDynamicWord(w string) bool {
	return strings.ContainsAny(w, "$`*?[")
}

func skipPrefix(words []string) []string {
	for len(words) > 0 && (isAssignment(words[0]) || reservedWords[words[0]]) {
		words = words[1:]
	}
	return words
}

func (g *Guard) checkWords(words []string, depth int) Decision {
	if depth > maxDepth {
		return refuse("", "command nesting is too deep to inspect")
	}
	words = skipPrefix(words)
	if len(words) == 0 {
		return Decision{}
	}
	name := path.Base(strings.TrimLeft(words[0], `\`))
	if isDynamicWord(name) || name == "." || name == "/" {
		return refuse("", "command name is computed at run time ("+words[0]+") and cannot be checked")
	}
	if r, ok := g.match(name, words); ok {
		return refuse(r.raw, "matches deny rule \""+r.raw+"\"")
	}
	return g.unwrap(name, words, depth)
}

func (g *Guard) match(name string, words []string) (rule, bool) {
	for _, r := range g.rules {
		if r.words[0] == name && ruleMatches(r.words[1:], words[1:]) {
			return r, true
		}
	}
	return rule{}, false
}

func isShortCluster(w string) bool {
	return len(w) > 1 && w[0] == '-' && w[1] != '-'
}

// ruleMatches checks the words after the command name. Plain words must
// appear in order, so a rule such as `kubectl delete` still matches
// `kubectl -n prod delete pod`. Short-option clusters match as letter sets
// across all the command's short options, so `rm -rf` also matches `rm -fr`
// and `rm -r -f`.
func ruleMatches(want, have []string) bool {
	var plain []string
	var letters string
	for _, w := range want {
		if isShortCluster(w) {
			letters += w[1:]
		} else {
			plain = append(plain, w)
		}
	}
	i := 0
	var present string
	for _, h := range have {
		if isShortCluster(h) {
			present += h[1:]
		}
		if i < len(plain) && h == plain[i] {
			i++
		}
	}
	if i != len(plain) {
		return false
	}
	for _, l := range letters {
		if !strings.ContainsRune(present, l) {
			return false
		}
	}
	return true
}

// wrapper describes a program that runs another command: which short options
// take a value, and how many positional words precede the wrapped command.
type wrapper struct {
	valueOpts  string
	positional int
}

var wrappers = map[string]wrapper{
	"env":      {valueOpts: "uC"},
	"exec":     {valueOpts: "a"},
	"builtin":  {},
	"command":  {},
	"nohup":    {},
	"setsid":   {},
	"nice":     {valueOpts: "n"},
	"ionice":   {valueOpts: "cnp"},
	"stdbuf":   {valueOpts: "ioe"},
	"timeout":  {valueOpts: "sk", positional: 1},
	"watch":    {valueOpts: "n"},
	"flock":    {valueOpts: "wE", positional: 1},
	"sudo":     {valueOpts: "ughpCDRTU"},
	"doas":     {valueOpts: "uC"},
	"pkexec":   {},
	"xargs":    {valueOpts: "IniLPsdEa"},
	"unbuffer": {},
	"chroot":   {positional: 1},
	"strace":   {valueOpts: "eoPpsE"},
}

func (g *Guard) unwrap(name string, words []string, depth int) Decision {
	rest := words[1:]
	switch {
	case shells[name]:
		return g.unwrapShell(rest, depth)
	case name == "eval":
		return g.checkString(strings.Join(rest, " "), depth+1)
	case name == "su":
		return g.unwrapValue(rest, depth, "-c", "--command")
	case name == "find":
		return g.unwrapFind(rest, depth)
	}
	w, ok := wrappers[name]
	if !ok {
		return Decision{}
	}
	if name == "command" && hasAny(rest, "-v", "-V") {
		return Decision{}
	}
	switch name {
	case "env":
		if d := g.unwrapValue(rest, depth, "-S", "--split-string"); d.Denied {
			return d
		}
	case "flock":
		if d := g.unwrapValue(rest, depth, "-c", "--command"); d.Denied {
			return d
		}
	}
	inner, ambiguous := stripOptions(rest, w)
	if ambiguous {
		// An unknown long option may or may not take a value, so check every
		// word as a possible start of the wrapped command.
		for i := range rest {
			if d := g.checkWords(rest[i:], depth+1); d.Denied {
				return d
			}
		}
		return Decision{}
	}
	return g.checkWords(inner, depth+1)
}

// unwrapValue checks the command string that follows one of flags, in either
// `-c STR` or `--command=STR` form.
func (g *Guard) unwrapValue(args []string, depth int, flags ...string) Decision {
	for i, a := range args {
		for _, f := range flags {
			if a == f && i+1 < len(args) {
				return g.checkString(args[i+1], depth+1)
			}
			if strings.HasPrefix(f, "--") && strings.HasPrefix(a, f+"=") {
				return g.checkString(strings.TrimPrefix(a, f+"="), depth+1)
			}
		}
	}
	return Decision{}
}

func hasAny(words []string, set ...string) bool {
	for _, w := range words {
		for _, s := range set {
			if w == s {
				return true
			}
		}
	}
	return false
}

// stripOptions drops the wrapper's own options and positional words. The
// second result is true when an option of unknown arity was seen.
func stripOptions(args []string, w wrapper) ([]string, bool) {
	skip := w.positional
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return args[i+1:], false
		case strings.HasPrefix(a, "--"):
			if !strings.Contains(a, "=") {
				return nil, true
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if len(a) == 2 && strings.Contains(w.valueOpts, a[1:]) {
				i++
			}
		case isAssignment(a):
		case skip > 0:
			skip--
		default:
			return args[i:], false
		}
	}
	return nil, false
}

// unwrapShell checks the script of `sh -c SCRIPT`, including clustered flags
// such as `-lc` and `-ec`. A shell run without -c reads a file or stdin, which
// the hook cannot see; the docs list that as a limit.
func (g *Guard) unwrapShell(args []string, depth int) Decision {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			return Decision{}
		}
		if a == "--command" || (!strings.HasPrefix(a, "--") && strings.Contains(a, "c")) {
			if i+1 < len(args) {
				return g.checkString(args[i+1], depth+1)
			}
		}
	}
	return Decision{}
}

func (g *Guard) unwrapFind(args []string, depth int) Decision {
	for i, a := range args {
		switch a {
		case "-exec", "-execdir", "-ok", "-okdir":
			end := len(args)
			for j := i + 1; j < len(args); j++ {
				if args[j] == ";" || args[j] == "+" {
					end = j
					break
				}
			}
			if d := g.checkWords(args[i+1:end], depth+1); d.Denied {
				return d
			}
		}
	}
	return Decision{}
}

var readOnlyCommands = map[string]bool{
	"cat": true, "ls": true, "grep": true, "head": true, "tail": true, "wc": true,
	"stat": true, "file": true, "diff": true,
}

// checkProtectedPaths stops the agent from editing the settings and hook that
// enforce the deny rules; reading them stays allowed. It applies only the
// markers the backend passed in Options.Protected.
func (g *Guard) checkProtectedPaths(raw string, p parsed) Decision {
	if !g.touchesProtected(raw) && !slices.ContainsFunc(p.words, g.touchesProtected) {
		return Decision{}
	}
	if !strings.Contains(raw, ">") {
		readOnly := true
		for _, words := range p.cmds {
			if w := skipPrefix(words); len(w) > 0 && !readOnlyCommands[path.Base(w[0])] {
				readOnly = false
			}
		}
		if readOnly {
			return Decision{}
		}
	}
	return refuse("", "command touches a Hive-managed settings or hook file")
}
