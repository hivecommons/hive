package github

import "testing"

// hivecommons/hive#27321: a merge policy's verdict is not a failing test.
func TestIsPolicyVerdictCheck(t *testing.T) {
	for name, want := range map[string]bool{
		"tide": true, "enforce-guardrails": true, "DCO": true, "dco": true, NativeQueuePolicyCheck: true, " Native-Queue-Policy ": true,
		"build-and-test": false, "coverage": false, "test (dashboard 5/7)": false, "": false,
	} {
		if got := IsPolicyVerdictCheck(name); got != want {
			t.Errorf("IsPolicyVerdictCheck(%q) = %v, want %v", name, got, want)
		}
	}
}
