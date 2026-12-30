package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/spf13/cobra"
)

// newWorkflowCommand is `hivectl workflow` (hivecommons/hive#28667): the
// workflow-model library from the terminal. Reads are open to any dashboard
// user; copy and delete need the owner role the API already enforces.
func newWorkflowCommand(env *commandEnv) *cobra.Command {
	workflow := &cobra.Command{
		Use:     "workflow",
		Aliases: []string{"workflows"},
		Short:   "Inspect and manage the hive's workflow models",
		Example: "  hivectl workflow list\n  hivectl workflow get cncf-techdocs 1\n  hivectl workflow copy hive-default 1 my-lifecycle\n  hivectl workflow delete my-lifecycle 2 --yes",
	}
	workflow.AddCommand(workflowListCommand(env))
	workflow.AddCommand(workflowGetCommand(env))
	workflow.AddCommand(workflowCopyCommand(env))
	workflow.AddCommand(workflowDeleteCommand(env))
	return workflow
}

func workflowListCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the hive's workflow models",
		Args:    argsNone(),
		Example: "  hivectl workflow list --output json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			result, err := client.Do(cmd.Context(), http.MethodGet, "/api/workflows", nil, nil)
			if err != nil {
				return err
			}
			rows := workflowListRows(result)
			if env.options.output == "table" && len(rows) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No workflow models stored. The API answers 503 until the workflow store is enabled.")
				return nil
			}
			return env.print(cmd, rows)
		},
	}
}

// workflowListRows reads GET /api/workflows into table rows: one per
// catalogue entry, hive-default included. The slice is []any of
// map[string]any rows — the shape printer.printTable lays out as a table;
// a []map[string]any would fall through to its indented-JSON branch.
func workflowListRows(result any) []any {
	resp, _ := result.(map[string]any)
	if resp == nil {
		return nil
	}
	entries, _ := resp["workflows"].([]any)
	rows := make([]any, 0, len(entries))
	for _, e := range entries {
		entry, _ := e.(map[string]any)
		if entry == nil {
			continue
		}
		rows = append(rows, map[string]any{
			"name":       compactValue(entry["name"]),
			"version":    compactValue(entry["version"]),
			"source":     compactValue(entry["source"]),
			"provenance": compactValue(entry["provenance"]),
			"compiled":   compactValue(entry["compiled"]),
			"states":     compactValue(entry["states"]),
			"columns":    compactValue(entry["columns"]),
		})
	}
	return rows
}

func workflowGetCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "get <name> <version>",
		Short:   "Show one workflow model and its catalogue entry",
		Args:    argsExact(2),
		Example: "  hivectl workflow get cncf-techdocs 1 --output json",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			path := workflowPath(args[0], args[1])
			result, err := client.Do(cmd.Context(), http.MethodGet, path, nil, nil)
			if err != nil {
				return err
			}
			if env.options.output != "table" {
				return env.print(cmd, result)
			}
			resp, _ := result.(map[string]any)
			entry, _ := resp["entry"].(map[string]any)
			if entry == nil {
				return env.print(cmd, result)
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "%s@%s\n", compactValue(entry["name"]), compactValue(entry["version"]))
			_, _ = fmt.Fprintf(out, "source=%s provenance=%s compiled=%s states=%s columns=%s\n",
				compactValue(entry["source"]), compactValue(entry["provenance"]), compactValue(entry["compiled"]),
				compactValue(entry["states"]), compactValue(entry["columns"]))
			if d := compactValue(entry["description"]); d != "" {
				_, _ = fmt.Fprintf(out, "%s\n", d)
			}
			return nil
		},
	}
}

// workflowNameRe is the store's name rule (store.nameRe): a copy is refused
// client-side before any request when the new name cannot be saved anyway.
var workflowNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func workflowCopyCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "copy <name> <version> <new-name>",
		Short:   "Save a copy of a workflow model under a new name as its next free version",
		Args:    argsExact(3),
		Example: "  hivectl workflow copy hive-default 1 my-lifecycle",
		RunE: func(cmd *cobra.Command, args []string) error {
			name, version, target := args[0], args[1], args[2]
			if !workflowNameRe.MatchString(target) {
				return &usageError{message: "new name must be lower-case letters, digits and hyphens (max 64 characters)"}
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			data, _, err := client.Raw(cmd.Context(), http.MethodGet, workflowPath(name, version), nil, nil)
			if err != nil {
				return err
			}
			var resp struct {
				Model workflowmodel.Model `json:"model"`
			}
			if err := json.Unmarshal(data, &resp); err != nil {
				return fmt.Errorf("decode %s@%s: %w", name, version, err)
			}
			m := resp.Model
			if strings.TrimSpace(m.Metadata.Name) == "" {
				return fmt.Errorf("%s@%s has no model to copy", name, version)
			}
			// The same copy the dashboard's Duplicate makes: new name,
			// provenance local, the next free version, the origin named in
			// the description. meta.source is kept as the original's — it
			// records where the model came from, and stays read-only for
			// the same reason Provenance does.
			m.Metadata.Name = target
			m.Spec.Meta.Version = ""
			m.Spec.Meta.Provenance = workflowmodel.ProvenanceLocal
			d := strings.TrimSpace(m.Spec.Meta.Description)
			if d != "" {
				d += " "
			}
			m.Spec.Meta.Description = d + "(copy of " + name + "@" + version + ")"
			saved, err := client.Do(cmd.Context(), http.MethodPost, "/api/workflows", nil, &m)
			if err != nil {
				return err
			}
			if env.options.output == "table" {
				resp, _ := saved.(map[string]any)
				entry, _ := resp["entry"].(map[string]any)
				if entry != nil {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Saved %s@%s\n", compactValue(entry["name"]), compactValue(entry["version"]))
					return nil
				}
			}
			return env.print(cmd, saved)
		},
	}
}

func workflowDeleteCommand(env *commandEnv) *cobra.Command {
	var yes bool
	command := &cobra.Command{
		Use:     "delete <name> <version>",
		Short:   "Delete a saved workflow model (a bound model is refused)",
		Args:    argsExact(2),
		Example: "  hivectl workflow delete my-lifecycle 2 --yes",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireYes(yes, "hivectl workflow delete "+args[0]+" "+args[1]+" --yes"); err != nil {
				return err
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			result, err := client.Do(cmd.Context(), http.MethodDelete, workflowPath(args[0], args[1]), nil, nil)
			if err != nil {
				return err
			}
			return env.print(cmd, result)
		},
	}
	command.Flags().BoolVar(&yes, "yes", false, "confirm deletion without an interactive prompt")
	return command
}

// workflowPath builds the /api/workflows/{name}/{version} route with both
// segments escaped.
func workflowPath(name, version string) string {
	return "/api/workflows/" + url.PathEscape(name) + "/" + url.PathEscape(version)
}
