package github

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These baselines are frozen: do not bump them and do not add to this comment.
// A PR that intentionally grows a count adds its own file under
// testdata/shape_admission.d instead (format: shape_growth_test.go), so two
// growing PRs never edit the same lines.
//
// Baselines for TestAdmissionGithubShapeDoesNotGrow, measured at v6 tip
// e7c0f9db6d (333 / 166 / 629 — the branch that introduces the test adds only
// _test.go files and a docs entry, nothing the walker counts). When v6 grows,
// the growing PR's entry file under testdata/shape_admission.d merges with it,
// so these constants plus the entries stay correct on their own: never re-pin
// them, or the growth is counted twice.
const (
	baselineClientFields     = 333
	baselineClientSetMethods = 166
	baselineRootGoFiles      = 629
)

// clientShape is what the walker measures for the package root.
type clientShape struct {
	rootGoFiles   int // non-test .go files directly in the package root
	clientField   int // fields on `type Client struct` (each name in a, b int counts)
	clientSetMeth int // Set*-named methods with a Client receiver in non-test root files
}

// TestAdmissionGithubShapeDoesNotGrow is the admission test asked for by
// hivecommons/hive#29107, modelled on the dashboard's
// pkg/dashboard/shape_admission_test.go (itself modelled on the ADR-0025
// single-writer guard): every GitHub-facing subsystem used to land as new
// fields and Set* methods on the one Client type in this package root, wired
// from cmd/hive/github_client_config.go, with no internal boundary left to
// grow into. The test pins the package's current shape to the baselines above
// and fails when any count grows:
//
//   - fields on `type Client struct`;
//   - methods with a Client receiver (pointer or value) whose name starts
//     with "Set", in non-test files of the package root;
//   - non-test .go files directly in the package root.
//
// Subpackages (pkg/github/automerge, pkg/github/requestwatch, …) are the
// intended home for new GitHub-facing subsystems and are not counted, so
// moving code out always improves the numbers and adding a subpackage costs
// nothing. Shrinking a count passes; add an entry with a negative count in the
// same PR so the ratchet only tightens. An intentional bump must add an entry
// to testdata/shape_admission.d, which makes the growth visible in review.
func TestAdmissionGithubShapeDoesNotGrow(t *testing.T) {
	root := githubPkgDir(t)
	shape := githubShape(t, root)
	admitted := admittedGithubShape(t, root)
	if shape.clientField > admitted.clientField {
		t.Errorf(
			"pkg/github: Client grew to %d fields (admitted %d). New subsystem state "+
				"belongs in a subpackage of pkg/github (see pkg/github/automerge or "+
				"pkg/github/requestwatch for the pattern), wired into Client through a "+
				"small interface or options struct — not more fields on the monolith. If "+
				"the growth is intentional and reviewed, %s\n\nRefs hivecommons/hive#29107.",
			shape.clientField, admitted.clientField, shapeGrowthFormat)
	}
	if shape.clientSetMeth > admitted.clientSetMeth {
		t.Errorf(
			"pkg/github: %d Set* methods now have a Client receiver (admitted %d). New "+
				"configuration belongs in a subpackage of pkg/github (see pkg/github/automerge "+
				"or pkg/github/requestwatch for the pattern) or an options struct passed to "+
				"the constructor — not another Set* method on the monolith wired from "+
				"cmd/hive/github_client_config.go. If the growth is intentional and "+
				"reviewed, %s\n\nRefs hivecommons/hive#29107.",
			shape.clientSetMeth, admitted.clientSetMeth, shapeGrowthFormat)
	}
	if shape.rootGoFiles > admitted.rootGoFiles {
		t.Errorf(
			"pkg/github: %d non-test .go files now sit directly in the package root "+
				"(admitted %d). Place new GitHub-facing subsystems in a subpackage of "+
				"pkg/github (see pkg/github/automerge or pkg/github/requestwatch for the "+
				"pattern) instead of a new file in the package root. If the growth is "+
				"intentional and reviewed, %s\n\nRefs hivecommons/hive#29107.",
			shape.rootGoFiles, admitted.rootGoFiles, shapeGrowthFormat)
	}
	if shape.clientField < admitted.clientField || shape.clientSetMeth < admitted.clientSetMeth || shape.rootGoFiles < admitted.rootGoFiles {
		t.Logf(
			"pkg/github shrank below the admitted shape (fields %d/%d, Set* methods "+
				"%d/%d, root files %d/%d): add an entry with negative counts to %s in "+
				"the same PR so the ratchet only tightens.",
			shape.clientField, admitted.clientField, shape.clientSetMeth, admitted.clientSetMeth,
			shape.rootGoFiles, admitted.rootGoFiles, shapeGrowthDir)
	}
}

// githubPkgDir returns this package's directory: the test binary runs with the
// package root as its working directory, and walking up to the module's go.mod
// keeps that assumption checkable rather than silent.
func githubPkgDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			pkg := filepath.Join(dir, "pkg", "github")
			if _, err := os.Stat(filepath.Join(pkg, "client.go")); err != nil {
				t.Fatalf("github package not found at %s: %v", pkg, err)
			}
			return pkg
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above " + dir)
		}
		dir = parent
	}
}

// githubShape walks the non-test .go files directly inside root (no
// subdirectories — those are separate packages and the escape valve the
// admission test leaves open) and counts the Client shape.
func githubShape(t *testing.T, root string) clientShape {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var shape clientShape
	clientDecls := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(root, e.Name())
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		shape.rootGoFiles++
		for _, decl := range f.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, spec := range gd.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || ts.Name.Name != "Client" {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					clientDecls++
					for _, fld := range st.Fields.List {
						n := len(fld.Names)
						if n == 0 {
							n = 1 // embedded field
						}
						shape.clientField += n
					}
				}
			}
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || len(fd.Recv.List) != 1 {
				continue
			}
			if receiverIsClient(fd.Recv.List[0].Type) && strings.HasPrefix(fd.Name.Name, "Set") {
				shape.clientSetMeth++
			}
		}
	}
	if clientDecls != 1 {
		t.Fatalf("found %d 'type Client struct' declarations under %s, want exactly 1", clientDecls, root)
	}
	return shape
}

// receiverIsClient reports whether a method receiver's base type is Client,
// for both `func (c *Client)` and `func (c Client)` forms.
func receiverIsClient(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.StarExpr:
		id, ok := e.X.(*ast.Ident)
		return ok && id.Name == "Client"
	case *ast.Ident:
		return e.Name == "Client"
	}
	return false
}

// TestGithubShapeAdmissionWalkerCounts pins the walker itself: a synthetic
// package must produce the expected counts, and the escapes that would
// quietly grow the real Client (a test file, a subpackage, a method on
// another type or without the Set prefix, a multi-name or embedded field)
// must be classified the way the admission test assumes.
func TestGithubShapeAdmissionWalkerCounts(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cli.go", "package github\n"+
		"type Client struct {\n"+
		"	A, B string\n"+ // 2 fields
		"	mu syncMutex\n"+ // 1 field
		"	*C\n"+ // embedded, 1 field
		"}\n"+
		"func (c *Client) SetFoo() {}\n"+
		"func (c Client) SetBar() {}\n"+
		"func (c *Client) GetBaz() {}\n"+
		"func (o other) SetQux() {}\n")
	write("extra.go", "package github\n"+
		"func (c *Client) SetQuux() {}\n"+
		"func (c *Client) NotASetter() {}\n"+
		"type unrelated struct{ X int }\n")
	write("cli_test.go", "package github\n"+
		"func (c *Client) SetInTestFile() {}\n"+
		"type Client struct{ Y int }\n") // test files never count
	write("sub/inner.go", "package sub\n"+
		"func (c *Client) SetInSubpackage() {}\n"+
		"type Client struct{ Z int }\n") // subpackages never count
	write("notes.txt", "not go\n")

	shape := githubShape(t, root)
	if shape.rootGoFiles != 2 {
		t.Errorf("rootGoFiles = %d, want 2 (non-test .go files in the package root only)", shape.rootGoFiles)
	}
	if shape.clientField != 4 {
		t.Errorf("clientField = %d, want 4 (A, B, mu and the embedded C)", shape.clientField)
	}
	if shape.clientSetMeth != 3 {
		t.Errorf("clientSetMeth = %d, want 3 (SetFoo, SetBar, SetQuux)", shape.clientSetMeth)
	}
}
