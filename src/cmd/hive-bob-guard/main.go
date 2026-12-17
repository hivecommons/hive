// Command hive-bob-guard enforces command deny rules for IBM Bob
// (hivecommons/hive#24445).
//
//	hive-bob-guard check --deny RULE ...   Bob PreToolUse hook: reads the hook
//	                                       payload on stdin, exits 2 to block.
//	hive-bob-guard install --dir DIR       writes DIR/.bob/settings.json with
//	                                       the deny rules and the hook.
//
// The decision logic lives in crux/bobguard, shared with the hub-path launch.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/hivecommons/hive/crux/bobguard"
)

const (
	exitOK      = 0
	exitInstall = 1
)

type ruleList []string

func (r *ruleList) String() string     { return fmt.Sprint([]string(*r)) }
func (r *ruleList) Set(v string) error { *r = append(*r, v); return nil }

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: hive-bob-guard check|install ...")
		return bobguard.BlockExitCode
	}
	switch args[0] {
	case "check":
		return runCheck(args[1:], stdin, stderr)
	case "install":
		return runInstall(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "hive-bob-guard: unknown command %q\n", args[0])
	return bobguard.BlockExitCode
}

// runCheck never exits 0 on an error: Bob treats only exit 2 as a block.
func runCheck(args []string, stdin io.Reader, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var deny ruleList
	fs.Var(&deny, "deny", "deny rule (repeatable)")
	if err := fs.Parse(args); err != nil {
		return bobguard.BlockExitCode
	}
	d := bobguard.CheckHook(stdin, deny)
	if d.Denied {
		fmt.Fprintf(stderr, "Blocked by Hive: %s\n", d.Reason)
		return bobguard.BlockExitCode
	}
	return exitOK
}

func runInstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var deny ruleList
	dir := fs.String("dir", "", "workspace directory that receives .bob/settings.json")
	binary := fs.String("binary", "", "absolute path of this binary (default: the running executable)")
	fs.Var(&deny, "deny", "extra deny rule (repeatable); the host-state family is always added")
	if err := fs.Parse(args); err != nil {
		return exitInstall
	}
	if *dir == "" {
		fmt.Fprintln(stderr, "hive-bob-guard install: --dir is required")
		return exitInstall
	}
	bin := *binary
	if bin == "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(stderr, "hive-bob-guard install: %v\n", err)
			return exitInstall
		}
		bin = exe
	}
	rules := bobguard.DeniedFor(deny)
	if err := bobguard.InstallWorkspace(*dir, bin, rules); err != nil {
		fmt.Fprintf(stderr, "hive-bob-guard install: %v\n", err)
		return exitInstall
	}
	fmt.Fprintf(stdout, "bob deny rules applied in %s/.bob/settings.json: %d rules\n", *dir, len(rules))
	return exitOK
}
