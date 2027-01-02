package workflowmodel

import (
	"strings"
	"testing"
)

// The role policies a workflow names (hivecommons/hive#28663):
// spec.rolePolicies compiles, refuses names that cannot be policies, and a
// workflow that names none keeps the hive's own choice.

func TestCompileRolePoliciesValid(t *testing.T) {
	rs := RolePolicySpec{Policies: map[string]string{
		"scanner": "scanner-holdgated.md",
		"quality": "quality-measured.md",
	}}
	if errs := CompileRolePolicies(rs); len(errs) != 0 {
		t.Fatalf("errs %v", errs)
	}
	if errs := CompileRolePolicies(RolePolicySpec{}); errs != nil {
		t.Fatalf("empty errs %v", errs)
	}
}

func TestCompileRolePoliciesInvalid(t *testing.T) {
	for name, rs := range map[string]RolePolicySpec{
		"empty agent":  {Policies: map[string]string{"": "scanner-advisory.md"}},
		"empty name":   {Policies: map[string]string{"scanner": ""}},
		"not markdown": {Policies: map[string]string{"scanner": "scanner-advisory"}},
		// A policy name is joined into filesystem paths by the hive's
		// template lookup, so it must be a plain file name: separators
		// and parent traversal read outside the policy roots.
		"parent traversal": {Policies: map[string]string{"scanner": "../../secret.md"}},
		"separator":        {Policies: map[string]string{"scanner": "policies/scanner.md"}},
		"backslash":        {Policies: map[string]string{"scanner": `policies\scanner.md`}},
		"dot dot":          {Policies: map[string]string{"scanner": "..scanner.md"}},
		// A padded name is validated here exactly as it is resolved:
		// the lookup joins the name as written, so a name with
		// surrounding whitespace compiles only to stop every repository
		// bound to it at binding time. Refused here, the workflow
		// author sees it before the workflow runs.
		"leading space":  {Policies: map[string]string{"scanner": " scanner-advisory.md"}},
		"trailing space": {Policies: map[string]string{"scanner": "scanner-advisory.md "}},
		"newline":        {Policies: map[string]string{"scanner": "scanner-advisory.md\n"}},
	} {
		if errs := CompileRolePolicies(rs); len(errs) == 0 {
			t.Fatalf("%s compiled", name)
		}
	}
}

func TestCompileRolePoliciesDiagnostics(t *testing.T) {
	m := techdocs(t)
	m.Spec.RolePolicies = RolePolicySpec{Policies: map[string]string{"scanner": "scanner-advisory"}}
	_, diags, err := Compile(m)
	if err == nil {
		t.Fatal("must refuse")
	}
	var codes []string
	for _, d := range diags {
		codes = append(codes, d.Code)
	}
	if !contains(codes, CodeBadRolePolicy) {
		t.Fatalf("diagnostics %v", codes)
	}
}

// A model that names no policy keeps its hash, so hive-default's golden
// file does not change.
func TestRolePoliciesSpecKeepsExistingHash(t *testing.T) {
	before := techdocs(t).Hash()
	again := techdocs(t)
	again.Spec.RolePolicies = RolePolicySpec{}
	if again.Hash() != before {
		t.Fatal("an empty rolePolicies section must not change the hash")
	}
	again.Spec.RolePolicies = RolePolicySpec{Policies: map[string]string{"scanner": "scanner-advisory.md"}}
	if again.Hash() == before {
		t.Fatal("a named policy must change the hash")
	}
}

func TestCheckRolePolicies(t *testing.T) {
	has := func(name string) bool { return name != "missing.md" }
	policies := map[string]string{"scanner": "scanner-advisory.md", "quality": "missing.md"}
	err := CheckRolePolicies(policies, has)
	if err == nil || !strings.Contains(err.Error(), "missing.md") {
		t.Fatalf("err %v", err)
	}
	// Every name resolves.
	if err := CheckRolePolicies(map[string]string{"scanner": "scanner-advisory.md"}, has); err != nil {
		t.Fatal(err)
	}
	// Nothing named, or nothing to check with: passes.
	if err := CheckRolePolicies(nil, has); err != nil {
		t.Fatal(err)
	}
	if err := CheckRolePolicies(policies, nil); err != nil {
		t.Fatal(err)
	}
}

func TestProfileRolePolicyFor(t *testing.T) {
	m := techdocs(t)
	m.Spec.RolePolicies = RolePolicySpec{Policies: map[string]string{"scanner": "scanner-holdgated.md"}}
	p, _, err := Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	if !p.DeclaresRolePolicies() {
		t.Fatal("must declare")
	}
	if name, ok := p.RolePolicyFor("scanner"); !ok || name != "scanner-holdgated.md" {
		t.Fatalf("%q %v", name, ok)
	}
	if _, ok := p.RolePolicyFor("reviewer"); ok {
		t.Fatal("reviewer must fall back to the hive's choice")
	}
}
