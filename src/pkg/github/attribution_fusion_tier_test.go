package github

import "testing"

func TestTrailerCarriesFusionTier(t *testing.T) {
	m := InvocationMeta{Backend: "copilot", Model: "auto", FusionTier: "high", Effort: "default"}
	want := "-- hive: backend=copilot model=auto fusion_tier=high effort=default"
	if got := m.Trailer(); got != want {
		t.Fatalf("Trailer() = %q, want %q", got, want)
	}
}

func TestTrailerOmitsUnsetFusionTier(t *testing.T) {
	m := InvocationMeta{Backend: "copilot", Model: "gpt-5", Effort: "high"}
	want := "-- hive: backend=copilot model=gpt-5 effort=high"
	if got := m.Trailer(); got != want {
		t.Fatalf("Trailer() = %q, want %q", got, want)
	}
}
