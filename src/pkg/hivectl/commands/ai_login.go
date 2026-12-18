package commands

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hivecommons/hive/pkg/hivectl/ailogin"
	"github.com/spf13/cobra"
)

// newClaudeLogin builds the driver behind `hivectl ai-login claude`. A
// package-level seam so tests point it at a fake claude CLI and fixture
// credential files instead of the developer's real login;
// defaultNewClaudeLogin is its untouched production value, which tests
// restore so one test's fake never leak into another's.
var (
	newClaudeLogin        = ailogin.DefaultClaudeLogin
	defaultNewClaudeLogin = ailogin.DefaultClaudeLogin
)

// newAILoginCommand implements `hivectl ai-login` (hivecommons/hive#24542):
// sign an AI tool in through a browser link, without a terminal. A client
// such as Forager runs the command, shows the contributor the open_url link,
// lets them finish sign-in in the browser, and pipes the pasted code back on
// stdin when the stream asks for it with need_code.
//
// The login itself is the tool's own flow, run with pipes instead of a TTY:
// for Claude Code that is `claude auth login`, which prints its OAuth URL and
// reads the pasted code from stdin. Credentials land where the contributor
// relay launcher already stages from (~/.claude/.credentials.json, access
// token only into the container), so the existing re-stage rules hold and no
// credential is printed, logged or passed on a command line.
func newAILoginCommand(env *commandEnv) *cobra.Command {
	aiLogin := &cobra.Command{
		Use:   "ai-login",
		Short: "Sign an AI tool in through a browser link, without a terminal",
		Long: "Run an AI tool's own sign-in flow with pipes instead of a terminal and\n" +
			"report the browser link and result as JSON lines (schema\n" +
			" hive.ai_login/v1), so a client without a terminal can drive the\n" +
			"sign-in: it opens the open_url link, and answers need_code by piping\n" +
			"the pasted code to this command's stdin. No token or code is ever\n" +
			"printed, logged or put on a command line.\n\n" +
			"Credentials land where the contributor relay launcher already stages\n" +
			"from, so a relay runs with the login made here and the container still\n" +
			"never sees a refresh token. Use --status to check the current sign-in\n" +
			"state without starting a flow.",
		Example: "  hivectl ai-login claude -o json\n" +
			"  hivectl ai-login claude --relay myrelay -o json\n" +
			"  hivectl ai-login claude --status -o json",
	}
	claude := &cobra.Command{
		Use:   "claude",
		Short: "Sign Claude Code in and stream the browser link as JSON lines",
		Long: "Run Claude Code's own sign-in (`claude auth login`) on this host and\n" +
			"stream its browser link as JSON lines. The flow needs the claude CLI\n" +
			"installed locally; the login it writes is the one the contributor\n" +
			"relay launcher stages into containers, so every relay on this machine\n" +
			"runs with it.\n\n" +
			"The stream is:\n" +
			"  {\"schema\":\"hive.ai_login/v1\",\"event\":\"open_url\",\"url\":\"https://claude.ai/oauth/authorize?...\"}\n" +
			"  {\"event\":\"need_code\"}   — pipe the pasted code to this command's stdin\n" +
			"  {\"event\":\"done\",\"ok\":true,\"account\":\"...\",\"expires_at\":\"RFC 3339\"}\n\n" +
			"With --status, no flow runs: the command reports the host-side login\n" +
			"the launcher stages from — signed_in, expiring (within 10 minutes of\n" +
			"expiry, the launcher's warning window), expired or signed_out.\n\n" +
			"The command runs until the sign-in completes or is interrupted; the\n" +
			"root --timeout does not apply to the human's browser round-trip.",
		Args:    argsNone(),
		Example: "  hivectl ai-login claude -o json\n  hivectl ai-login claude --status -o json",
	}
	var relay string
	var status bool
	claude.Flags().StringVar(&relay, "relay", "",
		"contributor relay the login is for; informational — the login is shared by every relay on this machine")
	claude.Flags().BoolVar(&status, "status", false,
		"report the current sign-in state as JSON instead of running the login flow")
	claude.RunE = func(cmd *cobra.Command, _ []string) error {
		login, err := newClaudeLogin()
		if err != nil {
			return err
		}
		if status {
			return printClaudeStatus(env, cmd, login.Status())
		}
		if env.options.output != "json" && env.options.output != "jsonl" {
			return &usageError{message: "ai-login streams JSON lines; pass --output json (or jsonl)\nExample: hivectl ai-login claude -o json"}
		}
		return runClaudeLoginStream(env, cmd, login)
	}
	aiLogin.AddCommand(claude)
	aiLogin.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Report the sign-in state and kind of every AI tool on this host",
		Long: "Report, for Claude Code, Codex and Gemini CLI, whether this host has a\n" +
			"login and which kind: a subscription (the tool's own account) or an API\n" +
			"key billed per use (schema hive.ai_login.status/v1). Only presence and\n" +
			"kind are read; no token or key is printed. Codex and Gemini report\n" +
			"state unknown, not signed_out, when nothing is found, because they can\n" +
			"keep a login in an OS keyring that hivectl cannot see.",
		Args:    argsNone(),
		Example: "  hivectl ai-login status -o json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			claude, err := newClaudeLogin()
			if err != nil {
				return err
			}
			host, err := ailogin.DefaultHost(claude)
			if err != nil {
				return err
			}
			report := host.Report()
			if env.options.output != "table" {
				return env.print(cmd, report)
			}
			out := cmd.OutOrStdout()
			for _, tool := range report.Tools {
				fmt.Fprintf(out, "%-7s %-11s %s\n", tool.Tool, tool.State, tool.Kind)
			}
			return nil
		},
	})
	return aiLogin
}

// runClaudeLoginStream drives the login and writes the event stream, adding
// the final done event from the run's result. The stream's stdout carries
// only JSON lines; failure detail for the operator goes to stderr (redacted
// by main), never into the JSON.
func runClaudeLoginStream(env *commandEnv, cmd *cobra.Command, login *ailogin.ClaudeLogin) error {
	out := cmd.OutOrStdout()
	first := true
	emit := func(event ailogin.Event) error {
		if first {
			event.Schema = ailogin.Schema
			first = false
		}
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(out, string(data)); err != nil {
			return err
		}
		return nil
	}

	result, err := login.Run(cmd.Context(), env.in, emit)
	ok := err == nil
	if err == nil {
		_ = emit(ailogin.Event{Event: ailogin.EventDone, OK: &ok, Account: result.Account, ExpiresAt: result.ExpiresAt})
		return nil
	}

	// Close the stream with a machine-readable failure whose error text is
	// the fixed summary — child output and stderr tails stay off stdout.
	var loginErr *ailogin.LoginError
	summary := "the Claude Code sign-in failed"
	if errors.As(err, &loginErr) {
		summary = loginErr.Summary
		if loginErr.Detail != "" {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s\n", RedactTokens(loginErr.Detail))
		}
	}
	_ = emit(ailogin.Event{Event: ailogin.EventDone, OK: &ok, Error: summary})
	return err
}

// printClaudeStatus renders the sign-in state in the requested format; table
// gets human lines, everything else the structured view.
func printClaudeStatus(env *commandEnv, cmd *cobra.Command, status ailogin.ClaudeStatus) error {
	if env.options.output != "table" {
		return env.print(cmd, status)
	}
	out := cmd.OutOrStdout()
	account := status.Account
	if account == "" {
		account = "unknown"
	}
	switch status.State {
	case ailogin.StateSignedIn:
		fmt.Fprintf(out, "Claude Code: signed in as %s", account)
		if status.ExpiresAt != "" {
			fmt.Fprintf(out, " (expires %s)", status.ExpiresAt)
		} else {
			fmt.Fprint(out, " (no recorded expiry)")
		}
		fmt.Fprintln(out)
	case ailogin.StateExpiring:
		fmt.Fprintf(out, "Claude Code: signed in as %s, expiring at %s", account, status.ExpiresAt)
		fmt.Fprintln(out)
	case ailogin.StateExpired:
		fmt.Fprintf(out, "Claude Code: login expired at %s; run 'hivectl ai-login claude -o json' to sign in again", status.ExpiresAt)
		fmt.Fprintln(out)
	default:
		fmt.Fprintln(out, "Claude Code: not signed in; run 'hivectl ai-login claude -o json' to sign in through a browser link")
	}
	return nil
}
