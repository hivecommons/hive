package hivedefault_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

// updateGoldenEnv rewrites the golden file instead of comparing with it.
const updateGoldenEnv = "HIVE_UPDATE_GOLDEN"

const goldenPath = "testdata/hive-default.golden.json"

// goldenDefinition is everything hive-default resolves to. Model is the
// bundle itself; Resolved is what the compiler derives from it; Review is the
// built-in review set, which hive-default runs with but which lives in
// pkg/review, outside the bundle.
type goldenDefinition struct {
	Model    *workflowmodel.Model `json:"model"`
	Resolved goldenResolved       `json:"resolved"`
	Review   []goldenPerspective  `json:"reviewPerspectives"`
}

type goldenResolved struct {
	Hash          string                                  `json:"hash"`
	ColumnOf      map[string]string                       `json:"columnOf"`
	StateOfNumber map[int]string                          `json:"stateOfNumber"`
	Terminal      map[string]bool                         `json:"terminal"`
	Replies       map[string][]string                     `json:"replies"`
	Dispatch      map[string]workflowmodel.DispatchTarget `json:"dispatch"`
}

type goldenPerspective struct {
	Name         string `json:"name"`
	PromptSHA256 string `json:"promptSHA256"`
}

// TestHiveDefaultGolden pins hive-default's resolved definition: states,
// columns, transitions, gates, roles, replies, labels, agent grants and the
// built-in review perspectives with a hash of what each is told to look for.
// A change to any of them is a change to every repository that follows
// hive-default, so it has to show up as a diff of the golden file.
func TestHiveDefaultGolden(t *testing.T) {
	p := hivedefault.Profile()
	def := goldenDefinition{
		Model: hivedefault.Generate(),
		Resolved: goldenResolved{
			Hash: p.Hash, ColumnOf: p.ColumnOf, StateOfNumber: p.StateOfNumber,
			Terminal: p.Terminal, Replies: p.Replies, Dispatch: p.Dispatch,
		},
	}
	for _, persp := range review.DefaultPerspectives {
		def.Review = append(def.Review, goldenPerspective{Name: string(persp), PromptSHA256: workflowmodel.SHA256Hex([]byte(review.DefaultFocus(persp)))})
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(def); err != nil {
		t.Fatal(err)
	}
	if os.Getenv(updateGoldenEnv) != "" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden (set %s=1 to create it): %v", updateGoldenEnv, err)
	}
	if bytes.Equal(want, buf.Bytes()) {
		return
	}
	gotLines, wantLines := bytes.Split(buf.Bytes(), []byte("\n")), bytes.Split(want, []byte("\n"))
	for i := range min(len(gotLines), len(wantLines)) {
		if !bytes.Equal(gotLines[i], wantLines[i]) {
			t.Fatalf("hive-default changed; every repository without its own workflow follows it.\n%s:%d\n  golden: %s\n  now:    %s\nIf the change is intended, run this test with %s=1 and review the diff.", goldenPath, i+1, wantLines[i], gotLines[i], updateGoldenEnv)
		}
	}
	t.Fatalf("hive-default changed: %d lines, golden has %d. If the change is intended, run this test with %s=1 and review the diff.", len(gotLines), len(wantLines), updateGoldenEnv)
}
