package dashboard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"
)

func TestCopilotPinnedCLIModelsMatchCrux(t *testing.T) {
	// Canonicalization passes unknown IDs through and cannot detect an ID
	// present only in Crux. Read the declaration to enforce parity without
	// exposing the alias targets as part of Crux's public API.
	const path = "../../crux/copilot_models.go"
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var cruxIDs []string
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || len(spec.Names) != 1 || len(spec.Values) != 1 || spec.Names[0].Name != "copilotCLIAcceptedModels" {
			return true
		}
		list, ok := spec.Values[0].(*ast.CompositeLit)
		if !ok {
			t.Fatal("copilotCLIAcceptedModels must be a slice literal")
		}
		for _, element := range list.Elts {
			literal, ok := element.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				t.Fatal("copilotCLIAcceptedModels must contain string literals")
			}
			id, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatal(err)
			}
			cruxIDs = append(cruxIDs, id)
		}
		return false
	})
	if len(cruxIDs) == 0 {
		t.Fatalf("no copilotCLIAcceptedModels IDs found in %s", path)
	}

	var pickerIDs []string
	for _, id := range copilotPinnedCLIModels {
		if id != copilotAutoModel {
			pickerIDs = append(pickerIDs, id)
		}
	}
	slices.Sort(cruxIDs)
	slices.Sort(pickerIDs)
	if !slices.Equal(pickerIDs, cruxIDs) {
		t.Errorf("copilotPinnedCLIModels (excluding auto) = %q; copilotCLIAcceptedModels = %q", pickerIDs, cruxIDs)
	}
}
