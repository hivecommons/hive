package crux

import (
	"context"
	"regexp"
	"testing"
)

// generatedKickIDShape is the one shape every minted kick id keeps
// (hivecommons/hive#28931): "k-" plus 16 hex chars, so ids minted for a
// kick's spans and audit records and ids minted by the kick queue are
// indistinguishable in a backend and both pass the queue's id vocabulary.
var generatedKickIDShape = regexp.MustCompile(`^k-[0-9a-f]{16}$`)

func TestNewKickIDShape(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id, err := NewKickID()
		if err != nil {
			t.Fatalf("NewKickID: %v", err)
		}
		if !generatedKickIDShape.MatchString(id) {
			t.Fatalf("id %q does not match the generated shape k-<16 hex>", id)
		}
		if seen[id] {
			t.Fatalf("id %q minted twice", id)
		}
		seen[id] = true
	}
}

func TestContextWithKickID(t *testing.T) {
	if got := KickIDFromContext(ContextWithKickID(context.Background(), "k-abc")); got != "k-abc" {
		t.Fatalf("round trip = %q, want k-abc", got)
	}
	// An empty id leaves the context alone, and a context without one
	// reads as "" rather than panicking — both halves are load-bearing for
	// callers that mint span-local ids.
	if got := KickIDFromContext(ContextWithKickID(context.Background(), "")); got != "" {
		t.Fatalf("empty id stored %q", got)
	}
	if got := KickIDFromContext(context.Background()); got != "" {
		t.Fatalf("context without an id read %q", got)
	}
	// A nil context also reads as "" rather than panicking. SA1012 forbids
	// passing a nil literal where a context.Context is expected, so the
	// guard is exercised through a nil-valued context variable instead.
	var nilCtx context.Context
	if got := KickIDFromContext(nilCtx); got != "" {
		t.Fatalf("nil context read %q", got)
	}
}
