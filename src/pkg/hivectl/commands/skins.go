package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/spf13/cobra"
)

func newSkinsCommand(env *commandEnv) *cobra.Command {
	skins := &cobra.Command{
		Use:     "skins",
		Short:   "Validate, pack, and inspect Hive skin documents",
		Example: "  hivectl skins validate skin.yaml\n  hivectl skins pack ./skin-dir --output json\n  hivectl skins schema --output json\n  hivectl skins rollback --yes",
	}
	skins.AddCommand(skinsValidateCommand(env))
	skins.AddCommand(skinsPackCommand(env))
	skins.AddCommand(skinsSchemaCommand(env))
	skins.AddCommand(skinsRollbackCommand(env))
	return skins
}

func skinsValidateCommand(env *commandEnv) *cobra.Command {
	var file string
	var stdin bool
	command := &cobra.Command{
		Use:     "validate [file]",
		Short:   "Validate a skin document (YAML or JSON) and print coded problems",
		Args:    argsMax(1),
		Example: "  hivectl skins validate skin.yaml\n  cat skin.yaml | hivectl skins validate --stdin\n  hivectl skins validate --file skin.yaml",
		RunE: func(cmd *cobra.Command, args []string) error {
			var sk skin.Skin
			var err error
			if stdin {
				sk, err = readSkinFromStdin(env.in)
			} else if file != "" {
				sk, err = readSkinFile(file)
			} else {
				path := ""
				if len(args) == 1 {
					path = args[0]
				}
				if path == "" {
					return &usageError{message: "validate requires a file argument or --stdin"}
				}
				sk, err = readSkinFile(path)
			}
			if err != nil {
				return err
			}
			if err := skin.Validate(&sk); err != nil {
				var verr *skin.ValidationError
				if !errors.As(err, &verr) {
					return err
				}
				if env.options.output == "table" {
					for _, p := range verr.Problems {
						fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n  field: %s\n  fix: %s\n\n", p.Code, p.Message, p.Field, p.Fix)
					}
					return &usageError{message: verr.Error()}
				}
				problems := make([]map[string]string, 0, len(verr.Problems))
				for _, p := range verr.Problems {
					problems = append(problems, map[string]string{
						"code": p.Code, "field": p.Field, "message": p.Message, "fix": p.Fix,
					})
				}
				return env.print(cmd, map[string]any{
					"ok":       false,
					"error":    verr.Error(),
					"problems": problems,
				})
			}
			if env.options.output == "table" {
				fmt.Fprintln(cmd.OutOrStdout(), "ok")
			}
			return env.print(cmd, map[string]any{"ok": true})
		},
	}
	command.Flags().StringVarP(&file, "file", "f", "", "skin document file (alternative to positional argument)")
	command.Flags().BoolVar(&stdin, "stdin", false, "read skin document from stdin")
	return command
}

func skinsPackCommand(env *commandEnv) *cobra.Command {
	var file string
	var stdin bool
	command := &cobra.Command{
		Use:     "pack [file|dir]",
		Short:   "Produce the canonical JSON bundle of a skin and print its digest",
		Args:    argsMax(1),
		Example: "  hivectl skins pack skin.yaml --output json\n  hivectl skins pack ./skin-dir --output json\n  cat skin.yaml | hivectl skins pack --stdin\n  hivectl skins pack --file skin.yaml",
		RunE: func(cmd *cobra.Command, args []string) error {
			var sk skin.Skin
			var err error
			if stdin {
				sk, err = readSkinFromStdin(env.in)
			} else if file != "" {
				sk, err = readSkinFromPath(file)
			} else {
				path := ""
				if len(args) == 1 {
					path = args[0]
				}
				if path == "" {
					return &usageError{message: "pack requires a file or directory argument or --stdin"}
				}
				sk, err = readSkinFromPath(path)
			}
			if err != nil {
				return err
			}
			if err := skin.Validate(&sk); err != nil {
				var verr *skin.ValidationError
				if errors.As(err, &verr) {
					problems := make([]map[string]string, 0, len(verr.Problems))
					for _, p := range verr.Problems {
						problems = append(problems, map[string]string{
							"code": p.Code, "field": p.Field, "message": p.Message, "fix": p.Fix,
						})
					}
					if env.options.output == "table" {
						for _, p := range verr.Problems {
							fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n  field: %s\n  fix: %s\n\n", p.Code, p.Message, p.Field, p.Fix)
						}
						return &usageError{message: verr.Error()}
					}
					return env.print(cmd, map[string]any{
						"ok":       false,
						"error":    verr.Error(),
						"problems": problems,
					})
				}
				return err
			}
			canonical, err := skin.Canonical(&sk)
			if err != nil {
				return err
			}
			digest, err := skin.Digest(&sk)
			if err != nil {
				return err
			}
			if env.options.output == "table" {
				fmt.Fprintln(cmd.OutOrStdout(), string(canonical))
				fmt.Fprintf(cmd.OutOrStdout(), "\n# digest: %s\n", digest)
				return nil
			}
			var parsed any
			if err := json.Unmarshal(canonical, &parsed); err != nil {
				return err
			}
			return env.print(cmd, map[string]any{
				"ok":     true,
				"skin":   parsed,
				"digest": digest,
				"canon":  string(canonical),
			})
		},
	}
	command.Flags().StringVarP(&file, "file", "f", "", "skin document file or directory (alternative to positional argument)")
	command.Flags().BoolVar(&stdin, "stdin", false, "read skin document from stdin")
	return command
}

func skinsSchemaCommand(env *commandEnv) *cobra.Command {
	command := &cobra.Command{
		Use:     "schema",
		Short:   "Emit the JSON Schema for skin documents",
		Args:    argsNone(),
		Example: "  hivectl skins schema --output json > skin.schema.json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			schema, err := skin.SchemaJSON()
			if err != nil {
				return err
			}
			if env.options.output == "table" {
				_, err = cmd.OutOrStdout().Write(schema)
				return err
			}
			var parsed any
			if err := json.Unmarshal(schema, &parsed); err != nil {
				return err
			}
			return env.print(cmd, parsed)
		},
	}
	return command
}

func skinsRollbackCommand(env *commandEnv) *cobra.Command {
	var yes bool
	command := &cobra.Command{
		Use:     "rollback",
		Short:   "Roll the hive's selected skin back to the previous/default selection",
		Args:    argsNone(),
		Example: "  hivectl skins rollback --yes",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireYes(yes, "hivectl skins rollback --yes"); err != nil {
				return err
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			// First, get the current config to see what the derived default is
			result, err := client.Do(cmd.Context(), http.MethodGet, "/api/config/dashboard/skin", nil, nil)
			if err != nil {
				return err
			}
			// The derived default skin (from theme) is in the response
			// We need to set skin to empty string to roll back to derived default
			body := map[string]any{"skin": ""}
			result, err = client.Do(cmd.Context(), http.MethodPut, "/api/config/dashboard/skin", nil, body)
			if err != nil {
				return err
			}
			return env.print(cmd, result)
		},
	}
	command.Flags().BoolVar(&yes, "yes", false, "confirm rollback without an interactive prompt")
	return command
}

func readSkinFile(path string) (skin.Skin, error) {
	var sk skin.Skin
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return sk, &usageError{message: fmt.Sprintf("skin file not found: %s", path)}
		}
		return sk, err
	}
	return parseSkinData(b, path)
}

func readSkinFromPath(path string) (skin.Skin, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return skin.Skin{}, &usageError{message: fmt.Sprintf("path not found: %s", path)}
		}
		return skin.Skin{}, err
	}
	if info.IsDir() {
		// Look for a skin.yaml or skin.yml or skin.json in the directory
		candidates := []string{
			filepath.Join(path, "skin.yaml"),
			filepath.Join(path, "skin.yml"),
			filepath.Join(path, "skin.json"),
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				return readSkinFile(c)
			}
		}
		return skin.Skin{}, &usageError{message: fmt.Sprintf("no skin.yaml, skin.yml, or skin.json found in %s", path)}
	}
	return readSkinFile(path)
}

func readSkinFromStdin(r io.Reader) (skin.Skin, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return skin.Skin{}, err
	}
	return parseSkinData(b, "stdin")
}

func parseSkinData(data []byte, source string) (skin.Skin, error) {
	var sk skin.Skin
	// Try JSON first
	if err := json.Unmarshal(data, &sk); err == nil {
		return sk, nil
	}
	// Try YAML
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return sk, fmt.Errorf("%s: not valid JSON or YAML", source)
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		return sk, fmt.Errorf("%s: must be a single mapping document", source)
	}
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&sk); err != nil {
		return sk, fmt.Errorf("%s: %w", source, err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return sk, fmt.Errorf("%s: must contain exactly one YAML document", source)
	}
	return sk, nil
}
