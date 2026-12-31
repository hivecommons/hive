package main

import (
	"context"

	"github.com/hivecommons/hive/crux"
)

// contextKicker is implemented by runtimes that can parent the delivery span
// to the caller's trace (the in-process agent manager, #28931).
type contextKicker interface {
	SendKickWithContext(ctx context.Context, name, message, source string) error
}

// sendKickWithTraceContext sends a kick with ctx when the runtime supports it
// and falls back to the context-less call otherwise (remote runtimes).
func sendKickWithTraceContext(ctx context.Context, rt crux.Runtime, name, message, source string) error {
	if ck, ok := rt.(contextKicker); ok {
		return ck.SendKickWithContext(ctx, name, message, source)
	}
	return rt.SendKickWithSource(name, message, source)
}
