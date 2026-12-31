package crux

import (
	"context"
	"strings"
	"testing"
)

func TestNewKickIDDistinctAndShaped(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id := NewKickID()
		if id == "" {
			t.Fatal("NewKickID returned empty")
		}
		if len(id) <= len("kick-") {
			t.Fatalf("id %q too short", id)
		}
		if id[:5] != "kick-" {
			t.Fatalf("id %q lacks the kick- prefix", id)
		}
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
}

// TestKickIDFallbackDistinctAndShaped pins the crypto/rand-failure path of
// NewKickID: the id degrades to a pid- and counter-qualified tail rather
// than failing the kick — telemetry must never be a delivery precondition.
func TestKickIDFallbackDistinctAndShaped(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id := kickIDFallback()
		if id == "" {
			t.Fatal("kickIDFallback returned empty")
		}
		if id[:5] != "kick-" {
			t.Fatalf("id %q lacks the kick- prefix", id)
		}
		if seen[id] {
			t.Fatalf("duplicate fallback id %q", id)
		}
		seen[id] = true
	}
}

func TestKickIDRoundTripsThroughContext(t *testing.T) {
	if got := KickIDFromContext(context.Background()); got != "" {
		t.Fatalf("empty context id = %q, want \"\"", got)
	}
	ctx := WithKickID(context.Background(), "kick-1")
	if got := KickIDFromContext(ctx); got != "kick-1" {
		t.Fatalf("id = %q, want kick-1", got)
	}
}

// TestKickSourceClass pins the telemetry contract: the span attribute
// carries a trigger's bounded class, never the node ids, run ids, repo
// names or free text a full trigger holds (crux-cli.md, Telemetry).
func TestKickSourceClass(t *testing.T) {
	cases := []struct {
		trigger, want string
	}{
		{"governor-eval", "governor-eval"},
		{"send-kick", "send-kick"},
		{"canary-refusal-retry", "canary-refusal-retry"},
		{"startup", "startup"},
		{"mention", "mention"},
		// A mention's node id and an action's repo, run id and attempt are
		// join keys for the audit log and dedupe store, not span values.
		{"mention:IC_kwDOABC123", "mention"},
		{"action:hivecommons/hive:28983:1", "action"},
		// No known shape: still bounded, still valid UTF-8. The byte cap
		// lands mid-rune for the second case and must back off to the
		// character boundary ("ümlaut" is 7 bytes, so 17 y's fit).
		{strings.Repeat("x", 100), strings.Repeat("x", kickSourceClassMax)},
		{"ümlaut" + strings.Repeat("y", 40), "ümlaut" + strings.Repeat("y", kickSourceClassMax-7)},
		{":leading-colon", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := KickSourceClass(c.trigger); got != c.want {
			t.Fatalf("KickSourceClass(%q) = %q, want %q", c.trigger, got, c.want)
		}
	}
}

// ctxKicker and plainKicker stand in for the two halves of the runtime
// fleet: one that parents the delivery span to the caller's trace, one that
// only knows the context-less calls.
type ctxKicker struct {
	Runtime
	gotCtx context.Context
	gotArg string
}

func (c *ctxKicker) SendKickWithContext(ctx context.Context, name, message, source string) error {
	c.gotCtx, c.gotArg = ctx, name+"/"+message+"/"+source
	return nil
}

type plainKicker struct {
	Runtime
	plain, withSource int
}

func (p *plainKicker) SendKick(name, message string) error {
	p.plain++
	return nil
}

func (p *plainKicker) SendKickWithSource(name, message, source string) error {
	p.withSource++
	return nil
}

func TestSendKickWithContextRoutesByRuntime(t *testing.T) {
	ctx := WithKickID(context.Background(), "kick-9")

	ck := &ctxKicker{}
	if err := SendKickWithContext(ctx, ck, "alpha", "hello", "governor-eval"); err != nil {
		t.Fatal(err)
	}
	if ck.gotArg != "alpha/hello/governor-eval" {
		t.Fatalf("context kicker saw %q", ck.gotArg)
	}
	if KickIDFromContext(ck.gotCtx) != "kick-9" {
		t.Fatal("context kicker did not receive the caller's context")
	}

	pk := &plainKicker{}
	if err := SendKickWithContext(ctx, pk, "alpha", "hello", ""); err != nil {
		t.Fatal(err)
	}
	if err := SendKickWithContext(ctx, pk, "alpha", "hello", "governor-eval"); err != nil {
		t.Fatal(err)
	}
	// An empty source keeps the fallback on SendKick — its per-runtime
	// default source is the caller's business — and a source names
	// SendKickWithSource.
	if pk.plain != 1 || pk.withSource != 1 {
		t.Fatalf("plain kicker calls: SendKick=%d SendKickWithSource=%d, want 1 and 1", pk.plain, pk.withSource)
	}
}
