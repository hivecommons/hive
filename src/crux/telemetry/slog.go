// slog.go bridges crux's slog output onto the OTel logs signal
// (hivecommons/crux#254). The bridge is installed at the one place the CLI
// builds its stderr logger (cli/loglevel.go), so every operational record
// crux already writes — with the level and attributes it already carries —
// reaches the collector alongside the traces and metrics from the same
// process, without a new log call site or a second level knob: Enabled
// stays the wrapped handler's decision, so stderr output (including its
// CRUX_LOG_LEVEL filtering) is byte-for-byte what it was. The copy sent to
// the collector has credential-shaped substrings redacted (logscrub); the
// stderr copy is unchanged.

package telemetry

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"

	"github.com/hivecommons/hive/crux/logscrub"
)

// SlogHandler returns a slog.Handler that emits every record through the OTel
// logs pipeline Init registered, in addition to passing the record to base,
// whose behaviour is unchanged. scope names the instrumentation scope the
// bridged records are attributed to. When Init installed no logs pipeline —
// no OTLP endpoint named one — base is returned as is: with the standard
// environment unset, the slog path is exactly what crux shipped before the
// bridge existed.
func SlogHandler(scope string, base slog.Handler) slog.Handler {
	if lp := loggerProvider.Load(); lp != nil {
		return &slogBridge{next: base, logger: lp.Logger(scope)}
	}
	return base
}

// slogBridge is a slog.Handler that fans each record out to an otel
// log.Logger and the wrapped handler. It keeps no mutex: WithAttrs and
// WithGroup return fresh handlers (the slog.Handler contract allows sharing
// immutable preformatted state) and Emit on an SDK logger is safe for
// concurrent use.
type slogBridge struct {
	next   slog.Handler
	logger log.Logger
	// group prefixes every attribute key the handler adds, mirroring the
	// "group.key" flattening slog's own text handler applies.
	group string
	// attrs are the WithAttrs captures, keys already group-prefixed.
	attrs []attribute.KeyValue
}

// Enabled defers to the wrapped handler alone: the bridge must not widen
// what slog emits, or a record CRUX_LOG_LEVEL filters off stderr would
// reappear in the collector. The OTel side carries no level of its own.
func (b *slogBridge) Enabled(ctx context.Context, level slog.Level) bool {
	return b.next.Enabled(ctx, level)
}

func (b *slogBridge) Handle(ctx context.Context, r slog.Record) error {
	var rec log.Record
	rec.SetTimestamp(r.Time)
	rec.SetObservedTimestamp(time.Now())
	rec.SetSeverity(otelSeverity(r.Level))
	rec.SetSeverityText(r.Level.String())
	rec.SetBody(attribute.StringValue(logscrub.ScrubString(r.Message)))
	rec.AddAttributes(b.attrs...)
	r.Attrs(func(a slog.Attr) bool {
		rec.AddAttributes(scrubAttrs(slogAttr(a, b.group))...)
		return true
	})
	b.logger.Emit(ctx, rec)
	return b.next.Handle(ctx, r)
}

func (b *slogBridge) WithAttrs(attrs []slog.Attr) slog.Handler {
	captured := make([]attribute.KeyValue, 0, len(attrs))
	for _, a := range attrs {
		captured = append(captured, scrubAttrs(slogAttr(a, b.group))...)
	}
	return &slogBridge{
		next:   b.next.WithAttrs(attrs),
		logger: b.logger,
		group:  b.group,
		attrs:  append(append([]attribute.KeyValue{}, b.attrs...), captured...),
	}
}

func (b *slogBridge) WithGroup(name string) slog.Handler {
	group := b.group
	if name != "" {
		if group == "" {
			group = name
		} else {
			group += "." + name
		}
	}
	return &slogBridge{next: b.next.WithGroup(name), logger: b.logger, group: group, attrs: b.attrs}
}

// otelSeverity maps a slog level onto the OTel severity bands by threshold,
// the way the two scales line up: slog levels are continuous, OTel bands are
// four levels wide, so a custom level between two bands lands in the one it
// has reached (slog.LevelWarn+2 is still a WARN).
func otelSeverity(level slog.Level) log.Severity {
	switch {
	case level >= slog.LevelError:
		return log.SeverityError1
	case level >= slog.LevelWarn:
		return log.SeverityWarn1
	case level >= slog.LevelInfo:
		return log.SeverityInfo1
	default:
		return log.SeverityDebug1
	}
}

// slogAttr converts one slog.Attr into zero or more OTel key-values: zero for
// the empty Attrs slog says handlers must ignore, one for scalars, and one per
// leaf for groups, flattened into prefix ("group.key" naming, like the text
// handler). Values OTel attributes cannot hold (uint64, durations, times,
// arbitrary payloads) are stringified rather than dropped, so the collector
// still sees them.
func slogAttr(a slog.Attr, prefix string) []attribute.KeyValue {
	a.Value = a.Value.Resolve()
	if a.Key == "" && a.Value.Kind() == slog.KindAny && a.Value.Any() == nil {
		// slog's rules: the zero Attr is ignored by handlers.
		return nil
	}
	key := a.Key
	if prefix != "" && key != "" {
		key = prefix + "." + key
	}
	switch a.Value.Kind() {
	case slog.KindGroup:
		// A group with an empty key inlines its children at the enclosing
		// prefix, as the text handler does.
		childPrefix := key
		if a.Key == "" {
			childPrefix = prefix
		}
		attrs := a.Value.Group()
		out := make([]attribute.KeyValue, 0, len(attrs))
		for _, ga := range attrs {
			out = append(out, slogAttr(ga, childPrefix)...)
		}
		return out
	case slog.KindString:
		return []attribute.KeyValue{attribute.String(key, a.Value.String())}
	case slog.KindInt64:
		return []attribute.KeyValue{attribute.Int64(key, a.Value.Int64())}
	case slog.KindUint64:
		return []attribute.KeyValue{attribute.String(key, strconv.FormatUint(a.Value.Uint64(), 10))}
	case slog.KindFloat64:
		return []attribute.KeyValue{attribute.Float64(key, a.Value.Float64())}
	case slog.KindBool:
		return []attribute.KeyValue{attribute.Bool(key, a.Value.Bool())}
	case slog.KindDuration:
		return []attribute.KeyValue{attribute.String(key, a.Value.Duration().String())}
	case slog.KindTime:
		return []attribute.KeyValue{attribute.String(key, a.Value.Time().Format(time.RFC3339Nano))}
	}
	// KindAny and anything else: render the value's text form.
	return []attribute.KeyValue{attribute.String(key, slogValueText(a.Value.Any()))}
}

// scrubAttrs redacts credential-shaped substrings from the string values of
// attrs before they leave the process. Only the OTel copy is scrubbed; the
// record handed to the wrapped stderr handler is untouched.
func scrubAttrs(attrs []attribute.KeyValue) []attribute.KeyValue {
	for i, kv := range attrs {
		if kv.Value.Type() == attribute.STRING {
			attrs[i].Value = attribute.StringValue(logscrub.ScrubString(kv.Value.AsString()))
		}
	}
	return attrs
}

// slogValueText renders a KindAny payload as text: errors and Stringers
// through their own methods, byte slices as text, everything else through
// fmt "%+v". It does not consult encoding.TextMarshaler, so it is not
// identical to slog's TextHandler for such values.
func slogValueText(v any) string {
	switch v := v.(type) {
	case nil:
		return "<nil>"
	case error:
		return v.Error()
	case interface{ String() string }:
		return v.String()
	case []byte:
		return string(v)
	default:
		return fmt.Sprintf("%+v", v)
	}
}
