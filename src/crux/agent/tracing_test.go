package agent

import (
	"context"
	"log/slog"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

func TestSetSpanStarterRoutesRuntimeSpans(t *testing.T) {
	m := NewManager(nil, slog.Default(), ProjectContext{})

	var gotName string
	var gotAttrs []attribute.KeyValue
	m.SetSpanStarter(func(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
		gotName, gotAttrs = name, attrs
		return noop.NewTracerProvider().Tracer("test").Start(ctx, name)
	})
	if err := m.SendKick("missing", "hello"); err == nil {
		t.Fatal("SendKick on an unknown agent must fail")
	}
	if gotName != "agent.send_kick" {
		t.Fatalf("span name = %q, want agent.send_kick", gotName)
	}
	if len(gotAttrs) != 0 {
		t.Fatalf("span attrs = %v, want none before the kick target resolves", gotAttrs)
	}

	m.SetSpanStarter(nil)
	gotName = ""
	if err := m.SendKick("missing", "hello"); err == nil {
		t.Fatal("SendKick on an unknown agent must fail")
	}
	if gotName != "" {
		t.Fatal("cleared SpanStarter must not be called")
	}
	if _, span := m.startSpan(context.Background(), "agent.test"); span == nil {
		t.Fatal("default span starter returned a nil span")
	}
}

func TestSendKickSpanAgentNameOnlyAfterResolve(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	m := NewManager(map[string]config.AgentConfig{
		"known": {Backend: "claude"},
	}, slog.Default(), ProjectContext{})
	m.SetSpanStarter(func(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
		return tp.Tracer("test").Start(ctx, name, trace.WithAttributes(attrs...))
	})

	_ = m.SendKick("caller-garbage-name", "hello")
	_ = m.SendKick("known", "hello")

	spans := rec.Ended()
	if len(spans) != 2 {
		t.Fatalf("ended spans = %d, want 2", len(spans))
	}
	for _, kv := range spans[0].Attributes() {
		if kv.Key == "agent.name" {
			t.Fatalf("unknown-name span carries agent.name=%q", kv.Value.AsString())
		}
	}
	var got string
	for _, kv := range spans[1].Attributes() {
		if kv.Key == "agent.name" {
			got = kv.Value.AsString()
		}
	}
	if got != "known" {
		t.Fatalf("known-agent span agent.name = %q, want known", got)
	}
}

func TestSendKickWithContextParentsSpanToCaller(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	m := NewManager(nil, slog.Default(), ProjectContext{})
	m.SetSpanStarter(func(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
		return tp.Tracer("test").Start(ctx, name, trace.WithAttributes(attrs...))
	})

	ctx, parent := tp.Tracer("test").Start(context.Background(), "governor.kick")
	_ = m.SendKickWithContext(ctx, "missing", "hello", "governor-eval")
	parent.End()

	for _, s := range rec.Ended() {
		if s.Name() != "agent.send_kick" {
			continue
		}
		if s.Parent().SpanID() != parent.SpanContext().SpanID() || s.SpanContext().TraceID() != parent.SpanContext().TraceID() {
			t.Fatalf("agent.send_kick not joined to caller trace: parent=%v", s.Parent())
		}
		return
	}
	t.Fatal("no agent.send_kick span recorded")
}

// TestSendKickSpanStampsKickIDAndSource pins the join key (#28931): the
// id the dispatcher put on the context lands on the delivery span, a
// caller without one still gets a minted id, and the trigger names the
// kick's source so concurrent sources are distinguishable in a backend.
// The source attribute carries the trigger's class only: the node ids, run
// ids and repo names inside a full mention or action trigger never become
// span attributes (crux-cli.md, Telemetry).
func TestSendKickSpanStampsKickIDAndSource(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	m := NewManager(map[string]config.AgentConfig{
		"known": {Backend: "claude"},
	}, slog.Default(), ProjectContext{})
	m.SetSpanStarter(func(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
		return tp.Tracer("test").Start(ctx, name, trace.WithAttributes(attrs...))
	})

	_ = m.SendKickWithContext(crux.WithKickID(context.Background(), "kick-42"), "known", "hello", "governor-eval")
	_ = m.SendKick("known", "hello")
	// Real mention and action triggers (pkg/mention kickSource): the parts
	// after the first colon are join keys, not span values.
	_ = m.SendKickWithContext(context.Background(), "known", "hello", "mention:IC_kwDOABC123")
	_ = m.SendKickWithContext(context.Background(), "known", "hello", "action:hivecommons/hive:28983:1")

	spans := rec.Ended()
	if len(spans) != 4 {
		t.Fatalf("ended spans = %d, want 4", len(spans))
	}
	attr := func(i int, key string) string {
		for _, kv := range spans[i].Attributes() {
			if string(kv.Key) == key {
				return kv.Value.AsString()
			}
		}
		return ""
	}
	if got := attr(0, "kick.id"); got != "kick-42" {
		t.Fatalf("dispatch-stamped kick.id = %q, want kick-42", got)
	}
	if got := attr(0, "kick.source"); got != "governor-eval" {
		t.Fatalf("kick.source = %q, want governor-eval", got)
	}
	if got := attr(1, "kick.id"); got == "" {
		t.Fatal("a caller without a kick id must still get a minted one on the span")
	}
	if got := attr(1, "kick.source"); got != "send-kick" {
		t.Fatalf("default kick.source = %q, want send-kick", got)
	}
	if got := attr(2, "kick.source"); got != "mention" {
		t.Fatalf("mention kick.source = %q, want the mention class without the node id", got)
	}
	if got := attr(3, "kick.source"); got != "action" {
		t.Fatalf("action kick.source = %q, want the action class without repo, run id and attempt", got)
	}
}
