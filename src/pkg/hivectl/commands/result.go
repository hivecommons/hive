package commands

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// resultSchema names the object a state-changing command prints with
// --output json|yaml|jsonl (#24536). Fields are only ever added; removing or
// re-typing one bumps the major version. Readers ignore fields they do not
// know.
const resultSchema = "hive.result/v1"

// commandResult is the one object a state-changing command prints on stdout
// in a structured output format. Human text goes to stderr instead.
type commandResult struct {
	Schema   string       `json:"schema" yaml:"schema"`
	OK       bool         `json:"ok" yaml:"ok"`
	Command  string       `json:"command" yaml:"command"`
	Target   string       `json:"target" yaml:"target"`
	Changed  bool         `json:"changed" yaml:"changed"`
	Warnings []string     `json:"warnings" yaml:"warnings"`
	Error    *resultError `json:"error" yaml:"error"`
	// Data is the command's own structured payload, when it has one: the
	// server's answer to a revoke, the per-Hive rows of a hub adoption.
	Data any `json:"data,omitempty" yaml:"data,omitempty"`
}

// resultError's Code matches the process exit code (see errorCode).
type resultError struct {
	Code    string `json:"code" yaml:"code"`
	Message string `json:"message" yaml:"message"`
}

// resultRecorder collects what a state-changing command reports while it runs
// in a structured output format; commandEnv.result points at it for the run.
type resultRecorder struct {
	target   string
	changed  *bool
	warnings []string
	data     any
}

// structuredOutput reports whether --output asks for machine-readable output.
func structuredOutput(format string) bool {
	switch format {
	case "json", "yaml", "jsonl":
		return true
	default:
		return false
	}
}

// reportsResult makes cmd print one commandResult on stdout when --output is
// json, yaml or jsonl, on success and on failure alike. While the command
// runs, everything it would print on stdout goes to stderr, so stdout carries
// the result object and nothing else. The command's error is still returned,
// so the exit code is unchanged and matches error.code.
//
// The default target is the first positional argument; a command that resolves
// another one (a default profile, --all) names it with noteTarget.
func reportsResult(env *commandEnv, cmd *cobra.Command) *cobra.Command {
	return reportsResultWhen(env, cmd, nil)
}

// reportsResultWhen is reportsResult for a command that only changes state on
// some invocations: when is asked after flag parsing, and a false answer
// leaves the command's own output untouched, so a read keeps its shape.
func reportsResultWhen(env *commandEnv, cmd *cobra.Command, when func(*cobra.Command) bool) *cobra.Command {
	validate, run := cmd.Args, cmd.RunE
	report := func(c *cobra.Command, args []string, body func() error) error {
		if !structuredOutput(env.options.output) || (when != nil && !when(c)) {
			return body()
		}
		stdout := c.OutOrStdout()
		rec := &resultRecorder{}
		if len(args) > 0 {
			rec.target = args[0]
		}
		env.result = rec
		c.SetOut(c.ErrOrStderr())
		err := body()
		c.SetOut(stdout)
		env.result = nil
		res := rec.finish(strings.TrimPrefix(c.CommandPath(), c.Root().Name()+" "), err)
		if printErr := (printer{format: env.options.output, out: stdout}).print(res); printErr != nil && err == nil {
			return printErr
		}
		return err
	}
	if validate != nil {
		cmd.Args = func(c *cobra.Command, args []string) error {
			err := validate(c, args)
			if err == nil {
				return nil
			}
			return report(c, args, func() error { return err })
		}
	}
	cmd.RunE = func(c *cobra.Command, args []string) error {
		return report(c, args, func() error { return run(c, args) })
	}
	return cmd
}

func (r *resultRecorder) finish(command string, err error) commandResult {
	res := commandResult{
		Schema:   resultSchema,
		OK:       err == nil,
		Command:  command,
		Target:   r.target,
		Changed:  err == nil,
		Warnings: r.warnings,
		Data:     r.data,
	}
	if r.changed != nil {
		res.Changed = *r.changed
	}
	if res.Warnings == nil {
		res.Warnings = []string{}
	}
	if err != nil {
		res.Error = &resultError{Code: errorCode(err), Message: RedactTokens(err.Error())}
	}
	return res
}

// errorCode names the exit code ExitCode assigns to err.
func errorCode(err error) string {
	switch ExitCode(err) {
	case ExitUsage:
		return "usage"
	case ExitAuth:
		return "auth"
	case ExitConnection:
		return "connection"
	case ExitAPI:
		return "api"
	default:
		return "failure"
	}
}

// noteTarget names what the running command acted on.
func (e *commandEnv) noteTarget(target string) {
	if e.result != nil {
		e.result.target = target
	}
}

// noteChanged records whether the running command changed anything. Without
// it a result reports changed=true on success and false on failure.
func (e *commandEnv) noteChanged(changed bool) {
	if e.result != nil {
		e.result.changed = &changed
	}
}

// noteData sets the result object's payload without printing anything.
func (e *commandEnv) noteData(data any) {
	if e.result != nil {
		e.result.data = data
	}
}

// warn writes a warning to stderr and records it in the result.
func (e *commandEnv) warn(cmd *cobra.Command, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	_, _ = fmt.Fprintln(cmd.ErrOrStderr(), message)
	if e.result != nil {
		e.result.warnings = append(e.result.warnings, message)
	}
}
