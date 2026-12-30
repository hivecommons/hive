package wirecontract

import "testing"

// TestWireContractValues pins the literal values the cross-package contracts
// declare (hivecommons/hive#28450): these exact strings are what the writers
// set and the readers look for, so an accidental rename must fail here
// rather than pass every per-package test and break the seam at runtime.
func TestWireContractValues(t *testing.T) {
	if got, want := GatewayOriginalStatusHeader, "X-Hive-Status"; got != want {
		t.Fatalf("GatewayOriginalStatusHeader = %q, want %q", got, want)
	}
	if got, want := HiveIDFile, "/data/hive-id"; got != want {
		t.Fatalf("HiveIDFile = %q, want %q", got, want)
	}
}
