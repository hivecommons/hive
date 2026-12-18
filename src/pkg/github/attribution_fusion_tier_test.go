package github

import "testing"

func TestTrailerCarriesFusionTier(t *testing.T) {
	// Copilot Fusion (Auto): the CLI resolves the concrete model, so the
	// trailer says "auto(cli)", and the tier the relay declared rides beside
	// it. effort=default is the honest "hive set no effort" (#23915).
	m := InvocationMeta{Backend: "copilot", Model: "auto", FusionTier: "high", Effort: "default"}
	want := "-- hive: backend=copilot model=auto(cli) fusion_tier=high effort=default"
	if got := m.Trailer(); got != want {
		t.Fatalf("Trailer() = %q, want %q", got, want)
	}
}

func TestTrailerFusionRunWithoutTierSaysUnknown(t *testing.T) {
	// A Fusion run whose relay could not read the tier must not look like a
	// standard run: the key is present with an explicit unknown (#23915).
	m := InvocationMeta{Backend: "copilot", Model: "auto", Effort: "default"}
	want := "-- hive: backend=copilot model=auto(cli) fusion_tier=unknown effort=default"
	if got := m.Trailer(); got != want {
		t.Fatalf("Trailer() = %q, want %q", got, want)
	}
}

func TestTrailerOmitsFusionTierForNonFusionCopilot(t *testing.T) {
	m := InvocationMeta{Backend: "copilot", Model: "gpt-5", Effort: "high"}
	want := "-- hive: backend=copilot model=gpt-5 effort=high"
	if got := m.Trailer(); got != want {
		t.Fatalf("Trailer() = %q, want %q", got, want)
	}
}

func TestTrailerNonCopilotAutoHasNoFusionTier(t *testing.T) {
	// bob also self-selects with "auto", but that is not Copilot Fusion, so
	// neither the (cli) suffix nor fusion_tier applies.
	m := InvocationMeta{Backend: "bob", Model: "auto"}
	want := "-- hive: backend=bob model=auto"
	if got := m.Trailer(); got != want {
		t.Fatalf("Trailer() = %q, want %q", got, want)
	}
}

func TestParseAttributionTrailerKeepsCopilotFusionModel(t *testing.T) {
	body := "Fixes #1\n\n-- hive: agent=w backend=copilot model=auto(cli) fusion_tier=high effort=default"
	meta, ok := ParseAttributionTrailer(body)
	if !ok {
		t.Fatal("trailer not parsed")
	}
	if meta.Model != "auto" {
		t.Fatalf("Model = %q, want auto (the requested value, not the rendered provenance)", meta.Model)
	}
	if meta.FusionTier != "high" {
		t.Fatalf("FusionTier = %q, want high", meta.FusionTier)
	}
	if meta.Effort != "default" {
		t.Fatalf("Effort = %q, want default", meta.Effort)
	}
}
