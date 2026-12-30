package main

import (
	"strings"
	"testing"
)

func names(fs []Finding) []string {
	var n []string
	for _, f := range fs {
		n = append(n, f.Name)
	}
	return n
}

func TestFindVacuous(t *testing.T) {
	src := `package x
import "testing"
func assertOK(t *testing.T) { t.Helper() }
func TestEmpty(t *testing.T) {}
func TestDiscard(t *testing.T) { _ = 1; t.Logf("x") }
func TestErr(t *testing.T) { t.Errorf("x") }
func TestFatalF(t *testing.T) { t.Fatal("x") }
func TestHelper(t *testing.T) { assertOK(t) }
func TestSub(t *testing.T) { t.Run("a", func(t *testing.T) { t.Error("x") }) }
func TestSubEmpty(t *testing.T) { t.Run("a", func(tt *testing.T) { _ = 1 }) }
// TestDoc is deliberate.
// vacuous: race-detector smoke test
func TestDoc(t *testing.T) {}
func TestInline(t *testing.T) {
	// vacuous: panic contract
}
func TestBench(b *testing.B) {}
func Testlower(t *testing.T) {}
func helper(t *testing.T) {}
`
	got, err := FindVacuous("x_test.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := "TestEmpty,TestDiscard,TestSubEmpty"
	if g := strings.Join(names(got), ","); g != want {
		t.Fatalf("findings = %s, want %s", g, want)
	}
}

func TestEvaluate(t *testing.T) {
	found := []Finding{{Path: "a_test.go", Name: "TestA"}, {Path: "b_test.go", Name: "TestB"}}
	base, err := ReadBaseline(strings.NewReader("# c\na_test.go TestA # why\nold_test.go TestOld\n"))
	if err != nil {
		t.Fatal(err)
	}
	fresh, stale := Evaluate(found, base)
	if len(fresh) != 1 || fresh[0].Name != "TestB" {
		t.Fatalf("fresh = %v, want only TestB", fresh)
	}
	if len(stale) != 1 || stale[0] != "old_test.go TestOld" {
		t.Fatalf("stale = %v", stale)
	}
}

func TestReadBaselineRejectsMalformed(t *testing.T) {
	if _, err := ReadBaseline(strings.NewReader("only-one-field\n")); err == nil {
		t.Fatal("want error for malformed line")
	}
	if _, err := ReadBaseline(strings.NewReader("a TestA\na TestA\n")); err == nil {
		t.Fatal("want error for duplicate line")
	}
}
