package commands

import (
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

const prAuthorAPIPrefix = "/api/evidence/pr-author"

// newEvidenceRecordModelCommand is the one call a session the hive did not
// launch makes so its pull request counts in the model statistics
// (hivecommons/hive#28260). It writes to the hive's audit log, not to the
// pull request, so nothing is added to a commit or a description.
func newEvidenceRecordModelCommand(env *commandEnv) *cobra.Command {
	var agent, backend, model, effort string
	cmd := &cobra.Command{
		Use:   "record-model owner/repo#N --backend NAME --model ID",
		Short: "Tell the hive which model wrote a pull request it did not launch",
		Long: "Record, in the hive's audit log, the backend and model that wrote a pull request opened by a session the\n" +
			"hive did not launch, so the model statistics count it. Only the pull request's GitHub author or an owner\n" +
			"of the hive can record it. Run it again to correct it. The pull request and its commits are not changed.",
		Args:    wrapArgs(cobra.ExactArgs(1)),
		Example: "  hivectl evidence record-model hivecommons/hive#28260 --backend claude --model claude-opus-5",
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := claimRefTarget([]string{strings.Replace(args[0], "/pull/", "#", 1)})
			if err != nil {
				return err
			}
			if backend == "" || model == "" {
				return &usageError{message: "--backend and --model are required"}
			}
			body := map[string]any{"backend": backend, "model": model}
			if agent != "" {
				body["agent"] = agent
			}
			if effort != "" {
				body["effort"] = effort
			}
			return env.do(cmd, http.MethodPost, prAuthorAPIPrefix+strings.TrimPrefix(path, claimsAPIPrefix), body)
		},
	}
	f := cmd.Flags()
	f.StringVar(&backend, "backend", "", "coding tool that ran the session, e.g. claude or codex (required)")
	f.StringVar(&model, "model", "", "model id the session used (required)")
	f.StringVar(&effort, "effort", "", "reasoning effort, when known")
	f.StringVar(&agent, "agent", "", "name for the session's role (default: local)")
	return cmd
}
