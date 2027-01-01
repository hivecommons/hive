package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

// TestNoCodeAsksForHiveDefaultName proves that non-test Go code outside
// pkg/workflowmodel/hivedefault does not special-case the built-in workflow
// by its name ("hive-default" or hivedefault.Name), except for the schema
// OriginHiveDefault / HiveDefault constructor in pkg/workflowmodel and the
// read-only store.IsBuiltin guard in pkg/workflowmodel/store/store.go.
func TestNoCodeAsksForHiveDefaultName(t *testing.T) {
	fset := token.NewFileSet()
	for _, root := range []string{"..", "../../pkg"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if strings.HasSuffix(filepath.ToSlash(path), "pkg/workflowmodel/hivedefault") {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			slash := filepath.ToSlash(path)
			if strings.HasSuffix(slash, "pkg/workflowmodel/model.go") ||
				strings.HasSuffix(slash, "pkg/workflowmodel/defaults.go") ||
				strings.HasSuffix(slash, "pkg/workflowmodel/store/store.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BasicLit:
					if x.Kind == token.STRING {
						if unq, err := strconv.Unquote(x.Value); err == nil && unq == hivedefault.Name {
							pos := fset.Position(x.Pos())
							t.Errorf("%s:%d: non-test code contains %q", pos.Filename, pos.Line, hivedefault.Name)
						}
					}
				case *ast.SelectorExpr:
					if id, ok := x.X.(*ast.Ident); ok && id.Name == "hivedefault" && x.Sel.Name == "Name" {
						pos := fset.Position(x.Pos())
						t.Errorf("%s:%d: non-test code references hivedefault.Name", pos.Filename, pos.Line)
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestStageEngineWorkflowForUnboundPath verifies that workflow.unbound_path
// keeps unbound repositories on the nil-profile path by default, and resolves
// them to the built-in bundle when set to false.
func TestStageEngineWorkflowForUnboundPath(t *testing.T) {
	st := wfstore.Open(t.TempDir())
	cfg := &config.Config{
		Project:  config.ProjectConfig{Org: "acme", Repos: []string{"widgets"}},
		Workflow: config.WorkflowConfig{Enabled: new(true)},
	}
	if p := stageEngineWorkflowFor(cfg, st, discardLogger())("acme", "widgets"); p != nil {
		t.Fatalf("default unbound_path returned profile %+v, want nil", p)
	}
	off := false
	cfg.Workflow.UnboundPath = &off
	p := stageEngineWorkflowFor(cfg, st, discardLogger())("acme", "widgets")
	if p == nil || !p.BuiltIn || p.Name != hivedefault.Name {
		t.Fatalf("unbound_path=false returned %+v, want built-in profile", p)
	}
}

// A repository on the shipped bundle, unbound with unbound_path off or bound
// to hive-default by name, does what an unbound one does beside the workflow
// path: same stages and labels, and nothing taken from the hive's own agents.
func TestBuiltInBundleBehavesAsTheUnboundPath(t *testing.T) {
	st := wfstore.Open(t.TempDir())
	want := isolationRun(t, nil, isolationDefaultRepo)[isolationDefaultRepo]
	off := false
	for name, bindings := range map[string]map[string]string{
		"unbound": nil,
		"bound":   {isolationDefaultRepo: hivedefault.Name},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := isolationConfig(t, bindings)
			cfg.Workflow.UnboundPath = &off
			lookup := stageEngineWorkflowFor(cfg, st, discardLogger())
			if got := isolationRun(t, lookup, isolationDefaultRepo)[isolationDefaultRepo]; !reflect.DeepEqual(got, want) {
				t.Errorf("stages and labels\n bundle  %v\n unbound %v", got, want)
			}
			client := github.NewClient("", isolationOrg, []string{isolationDefaultRepo}, discardLogger(), "")
			client.SetStageWorkflowFor(lookup)
			for _, stage := range []stagelabels.Stage{stagelabels.Actionable, stagelabels.TriageNeeded, stagelabels.Claimed} {
				offered := &github.ActionableResult{Issues: github.IssueResultFromItems([]github.Issue{
					{Repo: isolationDefaultRepo, Number: isolationItem, Labels: []string{stage.Label()}},
				})}
				if _, withheld := scheduler.WithholdWorkflowOwned(offered, client); withheld != 0 {
					t.Errorf("%s: %d issue(s) taken from the hive's own agents", stage, withheld)
				}
			}
		})
	}
}

// A saved workflow is never the built-in one, even when its file still
// carries hive-default's provenance.
func TestSavedWorkflowIsNeverBuiltIn(t *testing.T) {
	st := wfstore.Open(t.TempDir())
	m := hivedefault.Generate()
	m.Metadata.Name = isolationWorkflow
	if _, err := st.Save(m, "test", time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	p, err := st.Profile(isolationWorkflow, hivedefault.Version)
	if err != nil {
		t.Fatal(err)
	}
	if p.BuiltIn {
		t.Error("a saved workflow passed as the built-in one")
	}
}
