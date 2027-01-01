package hivedefault

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// updateGoldenEnv rewrites the shipped file instead of comparing with it.
const updateGoldenEnv = "HIVE_UPDATE_GOLDEN"

// bundledPath is the shipped file, laid out as the store lays out a model.
var bundledPath = filepath.Join(Name, Version+".json")

func encodeModel(t *testing.T, m *workflowmodel.Model) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The shipped file is byte for byte what the engine's own tables generate, so
// a new stage in the engine fails here until the file has it (#28654). Only
// the lineage block is the file's own: the tables do not know it.
func TestBundledFileIsTheGeneratedModel(t *testing.T) {
	got, err := os.ReadFile(bundledPath)
	if err != nil {
		t.Fatal(err)
	}
	var shipped workflowmodel.Model
	if err := json.Unmarshal(got, &shipped); err != nil {
		t.Fatal(err)
	}
	generated := Generate()
	generated.Metadata.Lineage = shipped.Metadata.Lineage
	want := encodeModel(t, generated)
	if os.Getenv(updateGoldenEnv) != "" {
		if err := os.WriteFile(bundledPath, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is not what the stage table generates. Every repository without its own workflow follows it. If the change is intended, run this test with %s=1, then run the package again so its golden file follows, and review both diffs.", bundledPath, updateGoldenEnv)
	}
	if !bytes.Equal(got, bundled) {
		t.Fatalf("%s is not the file built into the binary", bundledPath)
	}
}

// What a hive runs from the file is what it ran from the generator: the model
// and everything the compiler derives from it, unexported fields included.
func TestBundledProfileIsTheGeneratedProfile(t *testing.T) {
	m, err := load(bundled)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.Spec, Generate().Spec) {
		t.Fatal("the shipped file decodes to a different spec than the generator builds")
	}
	// The lineage block is the file's own (the tables do not know it), and the
	// compiled profile carries it, so the generated model borrows it here.
	generated := Generate()
	generated.Metadata.Lineage = m.Metadata.Lineage
	want, _, err := workflowmodel.Compile(generated)
	if err != nil {
		t.Fatal(err)
	}
	if got := Profile(); !reflect.DeepEqual(got, want) {
		t.Fatal("the shipped file compiles to a different profile than the generator's")
	}
}

// A file that is missing, damaged, somebody else's or does not compile leaves
// a hive on the generated model instead of stopping it.
func TestUnusableFileFallsBackToTheGenerator(t *testing.T) {
	other := Generate()
	other.Metadata.Name = "other"
	broken := Generate()
	broken.Spec.Transitions[0].To = "nowhere"
	want := encodeModel(t, Generate())
	for _, c := range []struct {
		name, reason string
		file         []byte
	}{
		{"missing", "decode", nil},
		{"truncated", "decode", bundled[:len(bundled)/2]},
		{"another workflow", "file holds other@", encodeModel(t, other)},
		{"does not compile", "compile", encodeModel(t, broken)},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, err := loadOrGenerate(c.file)
			if err == nil || !strings.Contains(err.Error(), c.reason) {
				t.Fatalf("err = %v, want one naming %q", err, c.reason)
			}
			if !bytes.Equal(encodeModel(t, m), want) {
				t.Fatal("the fallback is not the generated model")
			}
			if _, _, err := workflowmodel.Compile(m); err != nil {
				t.Fatalf("the fallback does not compile: %v", err)
			}
		})
	}
}

// A caller that edits the model edits its own copy.
func TestModelSharesNothing(t *testing.T) {
	m := Model()
	m.Spec.States[0].Label = "edited"
	m.Spec.Columns[0].States[0] = "edited"
	if !bytes.Equal(encodeModel(t, Model()), bundled) {
		t.Fatal("editing a returned model changed hive-default")
	}
}
