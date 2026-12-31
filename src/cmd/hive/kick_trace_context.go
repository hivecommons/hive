package main

import (
	"context"
	"fmt"
	"time"

	"github.com/hivecommons/hive/crux"
)

// sendKickWithTraceContext sends a kick with ctx when the runtime supports it
// (crux.ContextKicker, hivecommons/hive#28931) and falls back to the
// context-less call otherwise.
func sendKickWithTraceContext(ctx context.Context, rt crux.Runtime, name, message, source string) error {
	if ck, ok := rt.(crux.ContextKicker); ok {
		return ck.SendKickWithContext(ctx, name, message, source)
	}
	return rt.SendKickWithSource(name, message, source)
}

// newKickID mints the id that joins the two halves of one governor kick
// (hivecommons/hive#28931): the agent.kick span, the runtime's
// agent.send_kick span, the "audit: governor kicking agent" line and the
// dashboard audit record. It delegates to the one shared generator
// (crux.NewKickID), the same one the kick queue's records use, so ids from
// either source keep the same shape.
func newKickID() string {
	if id, err := crux.NewKickID(); err == nil {
		return id
	}
	// A kick id is telemetry, never a delivery precondition: an
	// unavailable CSPRNG falls back to a time-derived id rather than
	// blocking the kick. Fixed width — "k-" plus 16 hex, the generated
	// shape — so the fallback cannot be told apart by length and stays
	// within the kick queue's id vocabulary.
	return fmt.Sprintf("k-%016x", time.Now().UnixNano())
}

// kickTraceContext returns the boot context a kick's trace identity rides on
// for callers that have no span of their own yet (mention, hooks, release
// feeds). The delivery leg then roots its own span, as before, and joins a
// span the moment one covers the caller's handling.
func (b *boot) kickTraceContext() context.Context {
	if b == nil || b.ctx == nil {
		return context.Background()
	}
	return b.ctx
}
