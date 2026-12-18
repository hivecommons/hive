package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/spf13/cobra"
)

func newSkinsCommand(env *commandEnv) *cobra.Command {
	skins := &cobra.Command{
		Use:     "skins",
		Short:   "Validate, pack, inspect and preview Hive skin documents",
		Example: "  hivectl skins validate skin.yaml\n  hivectl skins pack ./skin-dir --output json\n  hivectl skins schema --output json\n  hivectl skins rollback --yes\n  hivectl skins dev skin.yaml --port 8080",
	}
	skins.AddCommand(skinsValidateCommand(env))
	skins.AddCommand(skinsPackCommand(env))
	skins.AddCommand(skinsSchemaCommand(env))
	skins.AddCommand(skinsRollbackCommand(env))
	skins.AddCommand(skinsDevCommand(env))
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
			if _, err := client.Do(cmd.Context(), http.MethodGet, "/api/config/dashboard/skin", nil, nil); err != nil {
				return err
			}
			// The derived default skin (from theme) is in the response
			// We need to set skin to empty string to roll back to derived default
			body := map[string]any{"skin": ""}
			result, err := client.Do(cmd.Context(), http.MethodPut, "/api/config/dashboard/skin", nil, body)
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

const (
	skinDevDefaultPort    = 8080
	skinDevDefaultSurface = "spoke"
	skinDevDefaultFF      = "base"
	skinDevDefaultMode    = "dark"
)

func skinsDevCommand(env *commandEnv) *cobra.Command {
	var (
		file    string
		stdin   bool
		port    int
		surface string
		ff      string
		mode    string
		noOpen  bool
	)
	command := &cobra.Command{
		Use:     "dev [file|dir]",
		Short:   "Serve a live preview of a skin document on fixture data with reload on save",
		Args:    argsMax(1),
		Example: "  hivectl skins dev skin.yaml\n  hivectl skins dev ./skin-dir --port 8080\n  cat skin.yaml | hivectl skins dev --stdin\n  hivectl skins dev --file skin.yaml --surface hub --ff phone",
		RunE: func(cmd *cobra.Command, args []string) error {
			var sk skin.Skin
			var sourcePath string
			var err error
			if stdin {
				sk, err = readSkinFromStdin(env.in)
				sourcePath = "stdin"
			} else if file != "" {
				sk, err = readSkinFromPath(file)
				sourcePath = file
			} else {
				path := ""
				if len(args) == 1 {
					path = args[0]
				}
				if path == "" {
					return &usageError{message: "dev requires a file or directory argument or --stdin"}
				}
				sk, err = readSkinFromPath(path)
				sourcePath = path
			}
			if err != nil {
				return err
			}
			if err := skin.Validate(&sk); err != nil {
				var verr *skin.ValidationError
				if errors.As(err, &verr) {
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
				return err
			}

			// Resolve theme and compile CSS
			css, err := skin.CSS(sk)
			if err != nil {
				return fmt.Errorf("compile skin CSS: %w", err)
			}

			// Resolve surface default
			if surface == "" {
				if len(sk.Metadata.Surfaces) > 0 {
					surface = sk.Metadata.Surfaces[0]
				} else {
					surface = skinDevDefaultSurface
				}
			}
			if ff == "" {
				ff = skinDevDefaultFF
			}
			if mode == "" {
				th, err := skin.ResolvedTheme(sk)
				if err != nil {
					return err
				}
				if th.Dark {
					mode = "dark"
				} else {
					mode = "light"
				}
			}

			// Prepare the preview page template
			pageData := skinDevPageData{
				Name:       sk.Metadata.Name,
				Ref:        sk.Metadata.ID + "@" + sk.Metadata.Version,
				Surface:    surface,
				FF:         ff,
				Mode:       mode,
				Light:      mode == "light",
				SkinCSS:    template.CSS(css),
				Author:     sk.Metadata.Author,
				SourcePath: sourcePath,
			}

			// Set up file watcher for reload (if not stdin)
			var watcher *fsnotify.Watcher
			var watchPath string
			if !stdin && sourcePath != "stdin" {
				info, err := os.Stat(sourcePath)
				if err == nil && !info.IsDir() {
					watchPath = sourcePath
				} else if err == nil && info.IsDir() {
					// Watch the skin file inside the directory
					candidates := []string{
						filepath.Join(sourcePath, "skin.yaml"),
						filepath.Join(sourcePath, "skin.yml"),
						filepath.Join(sourcePath, "skin.json"),
					}
					for _, c := range candidates {
						if _, err := os.Stat(c); err == nil {
							watchPath = c
							break
						}
					}
				}
			}

			// Create server with reload support
			srv := &skinDevServer{
				pageData:   pageData,
				cmd:        cmd,
				env:        env,
				sk:         sk,
				sourcePath: sourcePath,
				watchPath:  watchPath,
				port:       port,
				noOpen:     noOpen,
			}

			if watchPath != "" {
				watcher, err = fsnotify.NewWatcher()
				if err != nil {
					return fmt.Errorf("create file watcher: %w", err)
				}
				defer watcher.Close()
				if err := watcher.Add(watchPath); err != nil {
					return fmt.Errorf("watch skin file: %w", err)
				}
				srv.watcher = watcher
			}

			return srv.run(cmd.Context())
		},
	}
	command.Flags().StringVarP(&file, "file", "f", "", "skin document file or directory (alternative to positional argument)")
	command.Flags().BoolVar(&stdin, "stdin", false, "read skin document from stdin")
	command.Flags().IntVarP(&port, "port", "p", skinDevDefaultPort, "port to serve the preview on")
	command.Flags().StringVar(&surface, "surface", "", "surface to preview (spoke, hub, contributor, widget); defaults to skin's first declared surface")
	command.Flags().StringVar(&ff, "ff", "", "form factor to preview (base, phone, tablet, desktop, wide, tv); defaults to base")
	command.Flags().StringVar(&mode, "mode", "", "color mode (light, dark); defaults to skin's native mode")
	command.Flags().BoolVar(&noOpen, "no-open", false, "do not print the preview URL on startup")
	return command
}

// skinDevPageData feeds the skinDevPageTemplate.
type skinDevPageData struct {
	Name       string
	Ref        string
	Surface    string
	FF         string
	Mode       string
	Light      bool
	SkinCSS    template.CSS
	Author     string
	SourcePath string
}

// skinDevServer runs the preview HTTP server with hot reload.
type skinDevServer struct {
	pageData   skinDevPageData
	cmd        *cobra.Command
	env        *commandEnv
	sk         skin.Skin
	sourcePath string
	watchPath  string
	port       int
	noOpen     bool
	watcher    *fsnotify.Watcher
	mu         sync.RWMutex
}

// run starts the HTTP server and handles file watching.
func (s *skinDevServer) run(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handlePreview)
	mux.HandleFunc("/reload", s.handleReload)
	mux.HandleFunc("/events", s.handleEvents)

	server := &http.Server{
		Addr:    fmt.Sprintf(":%d", s.port),
		Handler: mux,
	}

	// Start server
	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(s.cmd.ErrOrStderr(), "server error: %v\n", err)
		}
	}()

	// Print the preview URL
	previewURL := fmt.Sprintf("http://127.0.0.1:%d/", s.port)
	if !s.noOpen {
		fmt.Fprintf(s.cmd.OutOrStdout(), "Skin preview running at %s\n", previewURL)
		fmt.Fprintf(s.cmd.OutOrStdout(), "Watching %s for changes...\n", s.sourcePath)
		fmt.Fprintf(s.cmd.OutOrStdout(), "Press Ctrl+C to stop\n")
	}

	// Handle file watcher events
	if s.watcher != nil {
		go s.watchForChanges(ctx)
	}

	// Wait for context cancellation
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return server.Shutdown(shutdownCtx)
}

func (s *skinDevServer) handlePreview(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.mu.RLock()
	data := s.pageData
	s.mu.RUnlock()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := skinDevPageTemplate.Execute(w, data); err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
	}
}

func (s *skinDevServer) handleReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Trigger a reload by re-reading and re-validating the skin
	if err := s.reloadSkin(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (s *skinDevServer) handleEvents(w http.ResponseWriter, r *http.Request) {
	// Server-Sent Events for live reload
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	// Send initial event
	fmt.Fprintf(w, "data: %s\n\n", "connected")
	flusher.Flush()

	// Keep connection alive until context is done
	<-r.Context().Done()
}

func (s *skinDevServer) watchForChanges(ctx context.Context) {
	debounce := time.NewTimer(0)
	if !debounce.Stop() {
		<-debounce.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-s.watcher.Events:
			if !ok {
				return
			}
			// Only care about write events
			if event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename) == 0 {
				continue
			}
			// Debounce rapid writes
			debounce.Reset(300 * time.Millisecond)
			select {
			case <-debounce.C:
				if err := s.reloadSkin(); err != nil {
					fmt.Fprintf(s.cmd.ErrOrStderr(), "reload failed: %v\n", err)
				} else {
					fmt.Fprintf(s.cmd.OutOrStdout(), "Reloaded skin from %s\n", s.watchPath)
				}
			case <-ctx.Done():
				return
			}
		case err, ok := <-s.watcher.Errors:
			if !ok {
				return
			}
			fmt.Fprintf(s.cmd.ErrOrStderr(), "watcher error: %v\n", err)
		}
	}
}

func (s *skinDevServer) reloadSkin() error {
	// Re-read the skin file
	var sk skin.Skin
	var err error
	if s.sourcePath == "stdin" {
		return fmt.Errorf("cannot reload from stdin")
	}
	sk, err = readSkinFromPath(s.sourcePath)
	if err != nil {
		return err
	}
	if err := skin.Validate(&sk); err != nil {
		return err
	}
	css, err := skin.CSS(sk)
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.sk = sk
	s.pageData.SkinCSS = template.CSS(css)
	s.pageData.Ref = sk.Metadata.ID + "@" + sk.Metadata.Version
	s.pageData.Name = sk.Metadata.Name
	s.mu.Unlock()
	return nil
}

// skinDevPageTemplate is the fixture preview page with hot reload support.
var skinDevPageTemplate = template.Must(template.New("skin-dev").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Hive skin dev preview — {{.Name}}</title>
<style>{{.SkinCSS}}</style>
<style>
.fx-body{margin:0;min-height:100vh;background:var(--bg,#111);color:var(--text,#eee);font-family:var(--font-ui,ui-sans-serif,system-ui);display:flex;flex-direction:column;color-scheme:dark;}
.fx-body.light-mode{color-scheme:light;}
.fx-skip{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0);}
.fx-topbar{display:flex;align-items:center;gap:12px;padding:10px 16px;background:var(--surface-1,var(--panel));border-bottom:1px solid var(--line-subtle,var(--line));}
.fx-brand{font-weight:700;color:var(--accent,var(--brand));letter-spacing:.02em;}
.fx-chip{font-size:.72rem;padding:2px 10px;border:1px solid var(--line-subtle,var(--line));border-radius:999px;color:var(--text-muted,var(--muted));}
.fx-search{flex:1;max-width:280px;height:26px;border:1px solid var(--line-subtle,var(--line));border-radius:8px;background:var(--surface-0,var(--bg));}
.fx-avatar{width:26px;height:26px;border-radius:50%;background:var(--accent,var(--brand));opacity:.85;margin-left:auto;}
.fx-main{flex:1;width:100%;max-width:1080px;margin:0 auto;padding:20px 16px 40px;display:flex;flex-direction:column;gap:18px;}
.fx-section{background:var(--surface-2,var(--card-bg));border:1px solid var(--line-subtle,var(--line));border-radius:12px;padding:16px;display:flex;flex-direction:column;gap:12px;}
.fx-section h2{margin:0;font-size:1rem;color:var(--text,var(--fg));}
.fx-tiles{display:grid;grid-template-columns:repeat(4,1fr);gap:10px;}
.fx-tile{background:var(--surface-1,var(--panel));border:1px solid var(--line-subtle,var(--line));border-radius:10px;padding:10px 12px;display:flex;flex-direction:column;gap:4px;}
.fx-tile-n{font-size:1.3rem;font-weight:700;font-variant-numeric:tabular-nums;color:var(--text,var(--fg));}
.fx-tile-label{font-size:.68rem;text-transform:uppercase;letter-spacing:.05em;color:var(--text-muted,var(--muted));}
.fx-tile.ok .fx-tile-n{color:var(--status-ok,var(--green));}
.fx-tile.warn .fx-tile-n{color:var(--status-warn,var(--amber));}
.fx-bars{display:flex;align-items:flex-end;gap:6px;height:90px;}
.fx-bars i{flex:1;background:var(--accent,var(--brand));border-radius:3px 3px 0 0;opacity:.9;}
.fx-bars i:nth-child(1){height:35%;}.fx-bars i:nth-child(2){height:55%;}.fx-bars i:nth-child(3){height:42%;}.fx-bars i:nth-child(4){height:70%;}.fx-bars i:nth-child(5){height:58%;}.fx-bars i:nth-child(6){height:82%;}.fx-bars i:nth-child(7){height:64%;}.fx-bars i:nth-child(8){height:90%;}.fx-bars i:nth-child(9){height:48%;}.fx-bars i:nth-child(10){height:66%;}.fx-bars i:nth-child(11){height:38%;}.fx-bars i:nth-child(12){height:74%;}
.fx-table{width:100%;border-collapse:collapse;font-size:.85rem;}
.fx-table th{text-align:left;font-size:.68rem;text-transform:uppercase;letter-spacing:.05em;color:var(--text-muted,var(--muted));padding:4px 8px;border-bottom:1px solid var(--line-subtle,var(--line));}
.fx-table td{padding:7px 8px;border-bottom:1px solid var(--line-subtle,var(--line));color:var(--text,var(--fg));}
.fx-pill{font-size:.68rem;font-weight:700;padding:2px 9px;border-radius:999px;border:1px solid var(--status-ok,var(--green));color:var(--status-ok,var(--green));}
.fx-pill.warn{border-color:var(--status-warn,var(--amber));color:var(--status-warn,var(--amber));}
.fx-pill.err{border-color:var(--status-error,var(--red));color:var(--status-error,var(--red));}
.fx-feed{margin:0;padding:0;list-style:none;display:flex;flex-direction:column;gap:8px;font-size:.85rem;}
.fx-feed li{display:flex;gap:10px;align-items:baseline;color:var(--text,var(--fg));}
.fx-feed time{font-family:var(--font-mono,monospace);font-size:.72rem;color:var(--text-muted,var(--muted));}
.fx-hives{display:grid;grid-template-columns:repeat(3,1fr);gap:10px;}
.fx-hive{background:var(--surface-1,var(--panel));border:1px solid var(--line-subtle,var(--line));border-radius:10px;padding:12px;display:flex;flex-direction:column;gap:6px;}
.fx-hive-name{font-weight:700;color:var(--text,var(--fg));}
.fx-profile{display:flex;gap:14px;align-items:center;}
.fx-profile-avatar{width:48px;height:48px;border-radius:50%;background:var(--accent,var(--brand));opacity:.85;}
.fx-widget{max-width:360px;}
.fx-foot{padding:10px 16px;border-top:1px solid var(--line-subtle,var(--line));font-size:.72rem;color:var(--text-muted,var(--muted));font-family:var(--font-mono,monospace);}
.fx-spoke,.fx-hub,.fx-contributor,.fx-widget{display:none;}
body[data-surface="spoke"] .fx-spoke{display:flex;flex-direction:column;gap:18px;}
body[data-surface="hub"] .fx-hub{display:flex;flex-direction:column;gap:18px;}
body[data-surface="contributor"] .fx-contributor{display:flex;flex-direction:column;gap:18px;}
body[data-surface="widget"] .fx-widget{display:flex;flex-direction:column;gap:12px;}
body[data-ff="phone"] .fx-tiles{grid-template-columns:repeat(2,1fr);}
body[data-ff="phone"] .fx-hives{grid-template-columns:1fr;}
body[data-ff="phone"] .fx-main{padding:12px 10px 32px;}
body[data-ff="tablet"] .fx-tiles{grid-template-columns:repeat(2,1fr);}
body[data-ff="tablet"] .fx-hives{grid-template-columns:repeat(2,1fr);}
body[data-ff="tv"]{font-size:1.6rem;}
body[data-ff="tv"] .fx-main{max-width:1600px;}
body[data-ff="tv"] .fx-tiles{grid-template-columns:repeat(4,1fr);}
.fx-dev-badge{position:fixed;bottom:16px;right:16px;background:var(--accent,var(--brand));color:var(--bg,#111);padding:8px 12px;border-radius:8px;font-size:.72rem;font-weight:700;z-index:1000;font-family:var(--font-mono,monospace);}
.fx-dev-badge.reloading{animation:pulse 1s infinite;}
@keyframes pulse{0%{opacity:1;}50%{opacity:.5;}100%{opacity:1;}}
</style>
</head>
<body class="fx-body{{if .Light}} light-mode{{end}}" data-surface="{{.Surface}}" data-ff="{{.FF}}">
<p class="fx-skip">Fixture preview of {{.Ref}} — sample data only.</p>
<header class="fx-topbar">
  <span class="fx-brand">&#9670; Hive</span>
  <span class="fx-chip">{{.Surface}}</span>
  <span class="fx-chip">{{.FF}}</span>
  <span class="fx-chip">{{.Mode}}</span>
  <span class="fx-search" aria-hidden="true"></span>
  <span class="fx-avatar" aria-hidden="true"></span>
</header>
<main class="fx-main">
  <div class="fx-spoke">
    <section class="fx-section">
      <h2>Overview</h2>
      <div class="fx-tiles">
        <div class="fx-tile"><span class="fx-tile-n">12</span><span class="fx-tile-label">agents</span></div>
        <div class="fx-tile"><span class="fx-tile-n">148</span><span class="fx-tile-label">prs merged</span></div>
        <div class="fx-tile ok"><span class="fx-tile-n">76%</span><span class="fx-tile-label">first-try ci</span></div>
        <div class="fx-tile warn"><span class="fx-tile-n">$412</span><span class="fx-tile-label">est. cost</span></div>
      </div>
    </section>
    <section class="fx-section">
      <h2>PR throughput</h2>
      <div class="fx-bars" aria-hidden="true"><i></i><i></i><i></i><i></i><i></i><i></i><i></i><i></i><i></i><i></i><i></i><i></i></div>
    </section>
    <section class="fx-section">
      <h2>Agents</h2>
      <table class="fx-table">
        <tr><th>agent</th><th>model</th><th>state</th></tr>
        <tr><td>scout</td><td>glm-5.3</td><td><span class="fx-pill">running</span></td></tr>
        <tr><td>reviewer</td><td>glm-5.3</td><td><span class="fx-pill warn">waiting</span></td></tr>
        <tr><td>fixer</td><td>haiku</td><td><span class="fx-pill err">failed</span></td></tr>
      </table>
    </section>
    <section class="fx-section">
      <h2>Activity</h2>
      <ul class="fx-feed">
        <li><time>09:41</time> merged #2312 &ldquo;skins: local library&rdquo;</li>
        <li><time>09:12</time> review requested on #2315</li>
        <li><time>08:57</time> ci green on #2309</li>
      </ul>
    </section>
  </div>
  <div class="fx-hub">
    <section class="fx-section">
      <h2>My Hives</h2>
      <div class="fx-hives">
        <div class="fx-hive"><span class="fx-hive-name">production</span><span class="fx-pill">online</span></div>
        <div class="fx-hive"><span class="fx-hive-name">staging</span><span class="fx-pill warn">drifting</span></div>
        <div class="fx-hive"><span class="fx-hive-name">playground</span><span class="fx-pill">online</span></div>
      </div>
    </section>
  </div>
  <div class="fx-contributor">
    <section class="fx-section">
      <div class="fx-profile">
        <span class="fx-profile-avatar" aria-hidden="true"></span>
        <div><h2>contributor</h2><p>148 merged &middot; 12 repos &middot; level 5</p></div>
      </div>
      <div class="fx-tiles">
        <div class="fx-tile"><span class="fx-tile-n">148</span><span class="fx-tile-label">merged</span></div>
        <div class="fx-tile ok"><span class="fx-tile-n">92%</span><span class="fx-tile-label">ci pass</span></div>
      </div>
    </section>
  </div>
  <div class="fx-widget">
    <section class="fx-section fx-widget-card">
      <h2>Fleet</h2>
      <div class="fx-tiles">
        <div class="fx-tile"><span class="fx-tile-n">3</span><span class="fx-tile-label">hives</span></div>
        <div class="fx-tile ok"><span class="fx-tile-n">2</span><span class="fx-tile-label">healthy</span></div>
      </div>
    </section>
  </div>
</main>
<footer class="fx-foot">fixture preview &middot; {{.Ref}}{{if .Author}} &middot; {{.Author}}{{end}} &middot; surface {{.Surface}} &middot; {{.FF}} &middot; {{.Mode}} &middot; sample data only</footer>
<div class="fx-dev-badge" id="dev-badge">LIVE RELOAD</div>
<script>
(function(){
  var badge = document.getElementById('dev-badge');
  var es = new EventSource('/events');
  es.onmessage = function(e) {
    if (e.data === 'reload') {
      badge.classList.add('reloading');
      window.location.reload();
    }
  };
  es.onerror = function() {
    badge.textContent = 'DISCONNECTED';
    es.close();
  };
})();
</script>
</body>
</html>
`))
