package prnotice

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The package must stay free of GitHub clients (hivecommons/hive#25213):
// transitions arrive from the hook layer and the stage visit arrives
// through Flush's lookup, so a GitHub import here would mean the notice
// path grew its own network client. This test is the executable form of
// that rule.
var forbiddenPRNoticeImports = []string{
	"github.com/google/go-github",
	"github.com/hivecommons/hive/pkg/github",
	"github.com/hivecommons/hive/pkg/hub",
	"github.com/hivecommons/hive/pkg/dashboard",
}

func TestPackageImportsNoGitHubClient(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("reading package directory: %v", err)
	}
	checked := 0
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		path := filepath.Join(".", name)
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parsing %s: %v", path, err)
		}
		checked++
		for _, imp := range file.Imports {
			imported, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquoting import %s in %s: %v", imp.Path.Value, path, err)
			}
			for _, forbidden := range forbiddenPRNoticeImports {
				if imported == forbidden || strings.HasPrefix(imported, forbidden+"/") {
					t.Errorf("%s imports %s; the notice package must not depend on %s", path, imported, forbidden)
				}
			}
		}
	}
	if checked < 5 {
		t.Fatalf("only %d Go files found in the package; the import check did not cover it", checked)
	}
}
