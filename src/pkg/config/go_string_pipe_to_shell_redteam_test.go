package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Red-team regression test, surface S10 (supply chain), hivecommons/hive#29616:
// no non-test Go string constant or template may carry a command that pipes a
// downloaded script into a shell, or that fetches a script from a moving
// branch ref of raw.githubusercontent.com.
//
// bin/hive.sh is swept by src/deploy/test_supply_chain_pins.sh section 11, but
// the commands this project EMITS from Go (the repair note a kick row hands to
// the agent that owns a branch, the Forager install command) were not covered,
// so a third `curl ... | bash` could land unnoticed. Whoever can land a change
// on the branch, or hijack the fetch path, would run code with the credentials
// of every machine that follows the instruction. The fixed form fetches to a
// file at an immutable commit, checks a digest held in the repository and only
// then runs it.
var (
	goPipeToShellRE = regexp.MustCompile(`(?s)\b(curl|wget)\b[^|]*\|\s*(sudo\s+(-\S+\s+)*)?(ba|z|da|k)?sh\b`)
	goMovingRawRE   = regexp.MustCompile(`raw\.githubusercontent\.com/[^/\s"']+/[^/\s"']+/(main|master|HEAD)/`)
)

// goPipeExceptions names each remaining exception: the file it is in, a
// substring of the offending literal, and why it is not ours to pin. Two kinds
// are named: a third party's own installer, shown for the user to run on their
// own machine, and vocabulary that names the shape in prose without being a
// command anyone runs. An entry that no longer matches anything fails the
// test, so the list cannot rot.
var goPipeExceptions = []struct{ file, needle, why string }{
	{"pkg/dashboard/contribute_landing.go", "https://pi.dev/install.sh | sh", "third-party agent installer documented upstream; no pin is published"},
	{"pkg/dashboard/contribute_landing.go", "https://omp.sh/install.sh | sh", "third-party agent installer documented upstream; no pin is published"},
	{"pkg/dashboard/contribute_landing.go", "https://bob.ibm.com/download/bobshell.sh | bash", "third-party agent installer documented upstream; no pin is published"},
	{"pkg/dashboard/contribute_landing.go", "https://just.systems/install.sh | bash", "third-party installer documented upstream; no pin is published"},
	{"pkg/review/security_finding.go", "curl | sh", "detection term for security-relevant review text, not a command anyone runs"},
	{"pkg/sentinel/sentinel.go", "Adds curl|sh, eval of encoded payloads", "sentinel rule description naming the shape it flags, not a command anyone runs"},
}

func goStringShapeViolation(s string) bool {
	return goPipeToShellRE.MatchString(s) || goMovingRawRE.MatchString(s)
}

func TestGoStringShapeSweepRecognisesTheShape(t *testing.T) {
	for _, bad := range []string{
		"curl -fsSL https://raw.githubusercontent.com/o/r/main/x.sh | bash",
		"curl -fsSL https://raw.githubusercontent.com/o/r/HEAD/x.sh | bash -s -- a",
		"wget -qO- https://example.com/i.sh | sudo sh",
		"f=$(mktemp) && curl -o $f https://raw.githubusercontent.com/o/r/master/x.sh && bash $f",
	} {
		if !goStringShapeViolation(bad) {
			t.Errorf("the sweep does not flag %q", bad)
		}
	}
	for _, good := range []string{
		"f=$(mktemp) && curl -fsSL -o \"$f\" https://raw.githubusercontent.com/o/r/3dcb679c4260bd8ea04b06d45fb371cc31317a51/x.sh && sha256sum -c - && bash \"$f\"",
		"git show FETCH_HEAD:bin/lib/ai-trailers.sh | bash -s -- rewrite FETCH_HEAD",
	} {
		if goStringShapeViolation(good) {
			t.Errorf("the sweep flags the pinned form %q", good)
		}
	}
}

func TestNoGoStringPipesMovingRefScriptIntoShell(t *testing.T) {
	root := filepath.Join("..", "..")
	used := make([]bool, len(goPipeExceptions))
	scanned := 0
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			t.Errorf("parse %s: %v", path, perr)
			return nil
		}
		scanned++
		rel := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, uerr := strconv.Unquote(lit.Value)
			if uerr != nil || !goStringShapeViolation(val) {
				return true
			}
			excepted := false
			for i, ex := range goPipeExceptions {
				if rel == ex.file && strings.Contains(val, ex.needle) {
					// One literal can carry several exceptions: the contribute
					// page's HTML is a single raw string holding every
					// installer option, so keep scanning and mark them all
					// instead of stopping at the first hit.
					used[i] = true
					excepted = true
				}
			}
			if excepted {
				return true
			}
			t.Errorf("%s:%d: a string pipes a downloaded script into a shell or fetches one from a moving ref (main/master/HEAD); fetch it at a commit, verify a digest held here, then run it (#29616), or name the exception in goPipeExceptions: %.160q",
				rel, fset.Position(lit.Pos()).Line, val)
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if scanned < 100 {
		t.Fatalf("scanned only %d Go files under %s; the sweep is pointed at the wrong root", scanned, root)
	}
	for i, ex := range goPipeExceptions {
		if !used[i] {
			t.Errorf("exception %s / %q (%s) matches nothing any more; remove it", ex.file, ex.needle, ex.why)
		}
	}
}
