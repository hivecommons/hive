package commands

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/spf13/cobra"
)

// githubSignInCommand accepts a GitHub user token from another client
// (#24539), so a contributor machine without the gh CLI can register, log in
// and run a relay. It reads the token the way `github token set` does — stdin
// or a hidden prompt, never argv or a flag value — verifies it with GitHub
// before saving, and never prints it.
func githubSignInCommand(env *commandEnv) *cobra.Command {
	var stdin bool
	command := &cobra.Command{
		Use:   "github-sign-in",
		Short: "Store a GitHub sign-in made by another client, so gh is not needed",
		Long: "Reads one GitHub user access token with the scopes " + strings.Join(hivectl.RequiredGitHubScopes, ",") +
			" from stdin, verifies it with GitHub, and stores it owner-only in the contributor config directory." +
			" The contributor commands and the relay launch then use it instead of the gh CLI.",
		Args: argsNoSecret,
		Example: "  printf '%s' \"$TOKEN\" | hivectl contribute github-sign-in --stdin -o json\n" +
			"  hivectl contribute github-sign-in    # prompts without echo",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !validOutput(env.options.output) {
				return &usageError{message: fmt.Sprintf("invalid --output %q; expected table, json, yaml, or jsonl", env.options.output)}
			}
			store, err := hivectl.DefaultProfileStore()
			if err != nil {
				return err
			}
			data, err := readGitHubToken(env.in, cmd.ErrOrStderr(), stdin)
			if err != nil {
				return err
			}
			token := strings.TrimSpace(string(data))
			if token == "" {
				return &usageError{message: "the token input was empty"}
			}
			if strings.ContainsAny(token, " \t\r\n") {
				return &usageError{message: "the token input must be a single token with no whitespace inside"}
			}
			return scrubToken(storeGitHubSignIn(cmd, env, store, token), token)
		},
	}
	command.Flags().BoolVar(&stdin, "stdin", false, "read the token from stdin (hidden when stdin is a terminal)")
	command.SetFlagErrorFunc(flagErrorNoSecret)
	return command
}

// storeGitHubSignIn verifies the token and saves it only when GitHub accepts
// it with the required scopes; a refused token leaves any earlier sign-in in
// place.
func storeGitHubSignIn(cmd *cobra.Command, env *commandEnv, store *hivectl.ProfileStore, token string) error {
	signIn, err := hivectl.VerifyGitHubToken(cmd.Context(), token)
	if err != nil {
		return err
	}
	if err := store.SaveGitHubSignIn(signIn.Login, token); err != nil {
		return err
	}
	if env.options.output != "table" {
		return env.print(cmd, signIn)
	}
	expires := "does not expire"
	if signIn.ExpiresAt != nil {
		expires = "expires " + signIn.ExpiresAt.Format("2006-01-02 15:04 MST")
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "✓ Signed in to GitHub as %s (scopes: %s; %s)\n  stored in %s and %s; hivectl and the relay launch use it instead of gh\n",
		signIn.Login, strings.Join(signIn.Scopes, ", "), expires, store.GitHubSignInDir(), store.GitHubAuthEnvPath())
	return err
}

// githubSignOutResult is `github-sign-out`'s structured answer.
type githubSignOutResult struct {
	OK      bool `json:"ok" yaml:"ok"`
	Removed bool `json:"removed" yaml:"removed"`
}

func githubSignOutCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "github-sign-out",
		Short:   "Remove the GitHub sign-in stored by github-sign-in (gh is used again)",
		Args:    argsNone(),
		Example: "  hivectl contribute github-sign-out",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !validOutput(env.options.output) {
				return &usageError{message: fmt.Sprintf("invalid --output %q; expected table, json, yaml, or jsonl", env.options.output)}
			}
			store, err := hivectl.DefaultProfileStore()
			if err != nil {
				return err
			}
			removed, err := store.RemoveGitHubSignIn()
			if err != nil {
				return err
			}
			if env.options.output != "table" {
				return env.print(cmd, githubSignOutResult{OK: true, Removed: removed})
			}
			if !removed {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), "No stored GitHub sign-in; hivectl uses gh.")
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "✓ Removed the stored GitHub sign-in; hivectl uses gh again. Restart a running relay to drop the token from it.")
			return err
		},
	}
}
