package webstatic

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// These bindings were the three "Cannot access … before initialization"
// boot failures on the generated dashboard (nav-group order, modal-scroll
// epsilon and shared ACMM eval state). Each is declared with let/const (or is
// read before its `var` initializer runs) and used by a function that the
// shell can call while the concatenated main script is still evaluating.
//
// The concatenation in manifest.txt is one classic script, so an identifier
// referenced by an earlier file than the one that declares it is in its
// temporal dead zone. This contract pins the ordering that prevents that:
// no textual reference may precede the declaration in the generated index.
func TestGeneratedIndexDeclaresTdzIdentifiersBeforeFirstUse(t *testing.T) {
	index, err := os.ReadFile("../static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	src := string(index)

	for _, id := range []string{"NAV_GROUP_DEFAULT_ORDER", "HIVE_MODAL_SCROLL_EPS", "_acmmEvalData"} {
		declRe := regexp.MustCompile(`\b(?:const|let|var)\s+` + regexp.QuoteMeta(id) + `\b`)
		decls := declRe.FindAllStringIndex(src, -1)
		if len(decls) != 1 {
			t.Fatalf("%s: found %d declarations in static/index.html, want exactly 1; run make dashboard-gen", id, len(decls))
		}
		declStart := decls[0][0]

		refRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(id) + `\b`)
		for _, ref := range refRe.FindAllStringIndex(src, -1) {
			if ref[0] < declStart {
				t.Fatalf("%s is referenced at byte %d, before its declaration at byte %d in static/index.html: "+
					"the declaring script must precede the first caller, or the concatenated script hits a temporal dead zone",
					id, ref[0], declStart)
			}
		}
	}
}

// The main dashboard script is served with defer (ExternalizeDashboardScript),
// so at evaluation time document.readyState is "interactive", not "loading".
// Every bootstrap that used to run inline in the else branch must therefore
// yield to a microtask: otherwise it runs the dashboard pipeline before later
// files in the same script have initialized their top-level declarations.
func TestDeferredMainScriptDefersBootstrapToMicrotask(t *testing.T) {
	index, err := os.ReadFile("../static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	src := string(index)

	wantDeferred := []string{
		"queueMicrotask(init)",
		"queueMicrotask(initNavGroups)",
		"queueMicrotask(initScrollStabilizer)",
	}
	for _, want := range wantDeferred {
		if !strings.Contains(src, want) {
			t.Errorf("static/index.html is missing %q; the deferred main script must not run bootstrap during evaluation", want)
		}
	}

	// Exact synchronous forms that regressed to TDZ. They only ran inline when
	// the main script was part of the parsing document (readyState "loading").
	unwanted := []string{
		"else init();",
		"} else {\n        initNavGroups();\n      }",
		"} else {\n      initScrollStabilizer();\n    }",
	}
	for _, bad := range unwanted {
		if strings.Contains(src, bad) {
			t.Errorf("static/index.html still runs bootstrap synchronously during script evaluation (%q); use queueMicrotask", bad)
		}
	}
}

// The shared ACMM mutable state must live before its first reader. It used to
// sit at the tail of js/plan-agent-controls.js, after js/sections.js already
// read it.
func TestAcmmStateDeclaredBeforeFirstReader(t *testing.T) {
	manifest, err := os.ReadFile("../static-src/" + IndexManifestName)
	if err != nil {
		t.Fatal(err)
	}
	files, err := ParseIndexManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	stateAt, readerAt := -1, -1
	for i, name := range files {
		switch name {
		case "js/acmm-state.js":
			stateAt = i
		case "js/sections.js":
			readerAt = i
		}
	}
	if stateAt < 0 {
		t.Fatal("static-src/manifest.txt does not list js/acmm-state.js")
	}
	if readerAt < 0 {
		t.Fatal("static-src/manifest.txt does not list js/sections.js; update this contract")
	}
	if stateAt >= readerAt {
		t.Fatalf("js/acmm-state.js (position %d) must load before js/sections.js (position %d), which reads _acmmEvalData", stateAt, readerAt)
	}
}
