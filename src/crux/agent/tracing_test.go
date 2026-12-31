package agent

import (
	"context"
	"log/slog"
	"strings"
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

func TestSendKickSpanSourceSlugBounded(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	m := NewManager(map[string]config.AgentConfig{
		"known": {Backend: "claude"},
	}, slog.Default(), ProjectContext{})
	m.SetSpanStarter(func(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
		return tp.Tracer("test").Start(ctx, name, trace.WithAttributes(attrs...))
	})

	// A mention or action dispatch carries its join key after the slug; only
	// the slug may reach the span (#28931): node ids, repo names and CI run
	// ids are audit material, never span attributes.
	for _, tc := range []struct{ source, want string }{
		{"action:owner/repo:1234567890:1", "action"},
		{"mention:MDEyOklzc3VlQ29tbWVudDEy", "mention"},
		{"governor-eval", "governor-eval"},
		{"", "send-kick"},
	} {
		_ = m.SendKickWithContext(context.Background(), "known", "hello", tc.source)
	}

	var got []string
	for _, s := range rec.Ended() {
		if s.Name() != "agent.send_kick" {
			continue
		}
		for _, kv := range s.Attributes() {
			if kv.Key == crux.AttrHiveKickSource {
				got = append(got, kv.Value.AsString())
			}
		}
	}
	want := []string{"action", "mention", "governor-eval", "send-kick"}
	if len(got) != len(want) {
		t.Fatalf("hive.kick.source values = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hive.kick.source[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestSendKickWithContextStampsKickID(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	m := NewManager(nil, slog.Default(), ProjectContext{})
	m.SetSpanStarter(func(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
		return tp.Tracer("test").Start(ctx, name, trace.WithAttributes(attrs...))
	})

	// With the governor's id: both halves of the kick carry the same one
	// (#28931).
	ctx := crux.ContextWithKickID(context.Background(), "k-joinme")
	_ = m.SendKickWithContext(ctx, "missing", "hello", "governor-eval")
	// Without one (mention, hooks, CI-failure callers): the runtime mints a
	// span-local id, so every kick is identifiable in a backend.
	_ = m.SendKickWithContext(context.Background(), "missing", "hello", "governor-eval")

	var ids []string
	for _, s := range rec.Ended() {
		if s.Name() != "agent.send_kick" {
			continue
		}
		var got string
		for _, kv := range s.Attributes() {
			if kv.Key == crux.AttrHiveKickID {
				got = kv.Value.AsString()
			}
		}
		ids = append(ids, got)
	}
	if len(ids) != 2 {
		t.Fatalf("spans = %d; want one per kick", len(rec.Ended()))
	}
	if ids[0] != "k-joinme" {
		t.Fatalf("governor kick id = %q, want the context's k-joinme", ids[0])
	}
	if !strings.HasPrefix(ids[1], "k-") || len(ids[1]) < 3 {
		t.Fatalf("minted kick id = %q, want a generated k- id", ids[1])
	}
}
