package testutil

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// This file enforces the crux/config alias seam (hivecommons/hive#28395,
// src/docs/design/crux.md). The agent-runtime configuration types live in the
// nested crux module (src/crux/config); the root module reaches them through
// src/pkg/config, which re-exports them as aliases. Two halves:
//
//  1. TestCruxConfigDirectImportRatchet: per package, the number of non-test
//     Go files that import crux/config directly. A new direct import fails and
//     names the pkg/config alias to use. Exact, like the other ratchets here.
//  2. TestCruxConfigAliasCompleteness: every exported top-level symbol of
//     crux/config must be re-exported by pkg/config, or be listed in
//     cruxConfigUnaliased. A new crux/config symbol with no alias fails, so the
//     seam is updated in the same change.
//
// Both halves skip when the nested src/crux module is absent
// (skipWithoutNestedCruxModule).

const cruxConfigImportPath = "github.com/hivecommons/hive/crux/config"

// cruxConfigDirectImportBaseline is the per-package count of non-test files
// importing crux/config directly (pkg/config, the seam itself, and the crux
// module are exempt). Lower an entry when you remove an import; never raise.
//
// pkg/intent and pkg/ioscan cannot move to pkg/config: pkg/config imports them
// (intent_defaults.go, ioscan_config.go), so aliasing through it is an import
// cycle. cmd/hive is the composition root that wires the nested module.
var cruxConfigDirectImportBaseline = map[string]int{
	"cmd/hive":   12,
	"pkg/intent": 1,
	"pkg/ioscan": 2,
}

// cruxConfigUnaliased lists exported crux/config symbols that pkg/config does
// not re-export yet. It only shrinks: add the alias to pkg/config/crux_aliases.go
// and delete the entry (a stale entry fails too).
var cruxConfigUnaliased = map[string]bool{
	"AddExtraCredentialEnvVars":               true,
	"AgentSandboxTimeoutEnv":                  true,
	"AgyDefaultEffort":                        true,
	"AgyLaunchEffort":                         true,
	"AuthFailoverConfig":                      true,
	"AuthFailoverRoute":                       true,
	"BackendCrux":                             true,
	"BackendEnvVar":                           true,
	"BinaryEnvVar":                            true,
	"CheckoutAllowlistEnvVar":                 true,
	"CheckoutDirEnvVar":                       true,
	"CheckoutMaxBytesEnvVar":                  true,
	"CheckoutTokenEnvVar":                     true,
	"ContinuousCadence":                       true,
	"DefaultBinary":                           true,
	"DefaultInferenceConnectTimeoutS":         true,
	"DefaultInferenceIdleStreamTimeoutS":      true,
	"DefaultInferenceResponseHeaderTimeoutS":  true,
	"DefaultInferenceRetryBaseDelayMS":        true,
	"DefaultInferenceRetryEnabled":            true,
	"DefaultInferenceRetryMaxDelayS":          true,
	"DefaultInferenceRetryMaxRetries":         true,
	"DefaultInferenceToolResultMaxBytes":      true,
	"DefaultKiroAPIKeyFile":                   true,
	"DefaultMode":                             true,
	"DefaultSandboxFailedWorkspaceRetentionS": true,
	"DefaultSandboxJobStartGraceS":            true,
	"DefaultSandboxMaxConcurrent":             true,
	"DefaultSandboxTimeoutS":                  true,
	"DefaultSandboxVerifyTimeoutS":            true,
	"DefaultServeSocket":                      true,
	"DefaultServeSocketDir":                   true,
	"DefaultSessionRecycleMaxAge":             true,
	"DefaultSessionRecycleMaxRSSMB":           true,
	"DefaultSessionRecycleMinIdle":            true,
	"EnvInferenceConnectTimeoutS":             true,
	"EnvInferenceIdleStreamTimeoutS":          true,
	"EnvInferenceResponseHeaderTimeoutS":      true,
	"EnvInferenceRetryBaseDelayMS":            true,
	"EnvInferenceRetryEnabled":                true,
	"EnvInferenceRetryMaxDelayS":              true,
	"EnvInferenceRetryMaxRetries":             true,
	"EnvInferenceToolResultMaxBytes":          true,
	"ExtraCredentialEnvVars":                  true,
	"GatewayAPIKeyFileField":                  true,
	"InferenceResilience":                     true,
	"InferenceResilienceConfig":               true,
	"IsReservedSandboxPodMetadataKey":         true,
	"KeySourceEnvPrefix":                      true,
	"KeySourceFilePrefix":                     true,
	"KiroAPIKeyEnvVar":                        true,
	"KiroAPIKeyFile":                          true,
	"KiroAPIKeyFileEnv":                       true,
	"KiroModelPrefix":                         true,
	"LiteLLMAPIKeyFileField":                  true,
	"MaxInferenceRetryMaxRetries":             true,
	"MaxInferenceTimeoutS":                    true,
	"MaxInferenceToolResultMaxBytes":          true,
	"MaxJobAffinityTerms":                     true,
	"MaxJobAffinityValues":                    true,
	"MaxSandboxPreflightCommandBytes":         true,
	"MaxSandboxSetupCommandBytes":             true,
	"MaxSandboxTimeoutS":                      true,
	"MinInferenceToolResultMaxBytes":          true,
	"MinSandboxTimeoutS":                      true,
	"Mode":                                    true,
	"ModeEnvVar":                              true,
	"ModeInProcess":                           true,
	"ModeSidecar":                             true,
	"Modes":                                   true,
	"ParseMode":                               true,
	"ParseSupervision":                        true,
	"ReadKiroAPIKey":                          true,
	"ResolveReasoningEffort":                  true,
	"RuntimeConfig":                           true,
	"RuntimeConfigFromEnv":                    true,
	"SandboxJobAdmissionRequire":              true,
	"SandboxJobAdmissionWarn":                 true,
	"SandboxJobRuntimeClassEnv":               true,
	"SandboxJobStartGraceEnv":                 true,
	"SandboxJobWorkspaceClaim":                true,
	"SandboxJobWorkspaceCopy":                 true,
	"SandboxVenvCacheConfig":                  true,
	"SandboxVenvCacheOverride":                true,
	"ServeConfig":                             true,
	"ServeOperatorNameEnvVar":                 true,
	"ServeSocketDirMode":                      true,
	"ServeSocketDirName":                      true,
	"ServeSocketEnvVar":                       true,
	"ServeSocketMode":                         true,
	"ServeSocketName":                         true,
	"ServeTokenEnvVar":                        true,
	"ServerEnvVar":                            true,
	"SessionRecycleBackoff":                   true,
	"SetOpenShellPreflight":                   true,
	"SetSubstratePreflight":                   true,
	"SuperviseChild":                          true,
	"SuperviseEnvVar":                         true,
	"SuperviseExternal":                       true,
	"Supervision":                             true,
	"TokenSource":                             true,
	"UsesKiroAPIKey":                          true,
	"ValidateRuntimeClassName":                true,
	"ValidateSandboxJobNamespace":             true,
	"ValidateVenvCacheDir":                    true,
}

func cruxConfigRoots() []string {
	return []string{filepath.Join("..", "..", "pkg"), filepath.Join("..", "..", "cmd"), filepath.Join("..", "..", "internal")}
}

// skipWithoutNestedCruxModule skips the calling test when the nested
// src/crux/config module is absent. The v7 line cuts src/crux entirely (Crux
// is the external github.com/hivecommons/crux dependency there), so the
// v6 -> v7 sync merges carry this file into trees that have no nested module
// to enumerate and no imports of the nested crux/config path to count
// (hivecommons/hive#28430): the alias-completeness half failed there with
// "no Go files in ../../crux/config", and the direct-import ratchet would
// read every entry of cruxConfigDirectImportBaseline as stale (nothing
// imports the nested path on a crux-less tree). On this line the directory
// exists and both tests run unchanged.
//
// The skip is not a silencing path here: src/go.mod replaces
// github.com/hivecommons/hive/crux with the nested ./crux directory and
// pkg/config imports crux/config, so removing the directory to trip the skip
// fails the build loudly. A Stat error other than NotExist, and a present
// but empty directory, still fail in the tests themselves.
func skipWithoutNestedCruxModule(t *testing.T) {
	t.Helper()
	cruxDir := filepath.Join("..", "..", "crux", "config")
	if _, err := os.Stat(cruxDir); os.IsNotExist(err) {
		t.Skipf("no nested crux module at %s: the crux/config seam is not measured on the external-module line", cruxDir)
	}
}

func parseGoFile(t *testing.T, path string) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}
	return f
}

// importAlias returns the local name file uses for importPath, or "".
func importAlias(file *ast.File, importPath string) string {
	for _, spec := range file.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil || p != importPath {
			continue
		}
		if spec.Name == nil {
			return filepath.Base(importPath)
		}
		if spec.Name.Name == "." || spec.Name.Name == "_" {
			return ""
		}
		return spec.Name.Name
	}
	return ""
}

func TestCruxConfigDirectImportRatchet(t *testing.T) {
	skipWithoutNestedCruxModule(t)

	got := map[string][]string{}
	for _, root := range cruxConfigRoots() {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel := cruxRelPath(root, path)
			if d.IsDir() {
				if d.Name() == "testdata" || cruxInside(rel) || rel == "pkg/config" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			if importAlias(parseGoFile(t, path), cruxConfigImportPath) != "" {
				pkg := filepath.ToSlash(filepath.Dir(rel))
				got[pkg] = append(got[pkg], filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", root, err)
		}
	}
	measured := map[string]bool{}
	for p := range got {
		measured[p] = true
	}
	var failures []string
	for _, pkg := range sortedKeysUnion(cruxConfigDirectImportBaseline, measured) {
		n, want := len(got[pkg]), cruxConfigDirectImportBaseline[pkg]
		files := append([]string(nil), got[pkg]...)
		sort.Strings(files)
		switch {
		case n > want:
			failures = append(failures, fmt.Sprintf("%s has %d non-test files importing crux/config directly, above its baseline of %d. "+
				"Import github.com/hivecommons/hive/pkg/config and use its alias (add one to pkg/config/crux_aliases.go if missing):\n%s",
				pkg, n, want, indentList(files)))
		case n < want:
			failures = append(failures, cruxStaleBaseline("cruxConfigDirectImportBaseline", pkg, want, n))
		}
	}
	if len(failures) > 0 {
		t.Fatalf("crux/config seam ratchet (hivecommons/hive#28395):\n\n%s", strings.Join(failures, "\n\n"))
	}
}

// exportedTopLevel returns the exported top-level names declared in file
// (types, funcs without receivers, consts, vars).
func exportedTopLevel(file *ast.File) []string {
	var out []string
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.IsExported() {
				out = append(out, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if s.Name.IsExported() {
						out = append(out, s.Name.Name)
					}
				case *ast.ValueSpec:
					for _, n := range s.Names {
						if n.IsExported() {
							out = append(out, n.Name)
						}
					}
				}
			}
		}
	}
	return out
}

func TestCruxConfigAliasCompleteness(t *testing.T) {
	skipWithoutNestedCruxModule(t)

	cruxDir := filepath.Join("..", "..", "crux", "config")
	cfgDir := filepath.Join("..", "..", "pkg", "config")

	exported := map[string]bool{}
	for _, path := range goFilesIn(t, cruxDir) {
		for _, n := range exportedTopLevel(parseGoFile(t, path)) {
			exported[n] = true
		}
	}
	if len(exported) == 0 {
		t.Fatalf("no exported symbols found in %s", cruxDir)
	}

	aliased := map[string]bool{}
	for _, path := range goFilesIn(t, cfgDir) {
		file := parseGoFile(t, path)
		alias := importAlias(file, cruxConfigImportPath)
		if alias == "" {
			continue
		}
		for sym := range cruxSelectorsOf(file, alias) {
			aliased[sym] = true
		}
	}

	var missing, stale []string
	for sym := range exported {
		if !aliased[sym] && !cruxConfigUnaliased[sym] {
			missing = append(missing, sym)
		}
	}
	for sym := range cruxConfigUnaliased {
		switch {
		case !exported[sym]:
			stale = append(stale, sym+" (no longer exported by crux/config)")
		case aliased[sym]:
			stale = append(stale, sym+" (now aliased)")
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 {
		t.Errorf("crux/config exports symbols with no alias in pkg/config; add them to pkg/config/crux_aliases.go:\n%s", indentList(missing))
	}
	if len(stale) > 0 {
		t.Errorf("cruxConfigUnaliased has stale entries; delete them:\n%s", indentList(stale))
	}
}

// goFilesIn lists the non-test .go files directly in dir.
func goFilesIn(t *testing.T, dir string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no Go files in %s: %v", dir, err)
	}
	var out []string
	for _, p := range paths {
		if !strings.HasSuffix(p, "_test.go") {
			out = append(out, p)
		}
	}
	return out
}
