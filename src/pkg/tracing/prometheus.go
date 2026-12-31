package tracing

// Prometheus exposition of the RED request instruments and the hub's
// tunnel-failure, connection and dropped-pending-webhook counters
// (#28204, #28530, #29018).
//
// The hub and dashboard request instruments record through the global
// MeterProvider, which used to exist only with an OTLP collector configured.
// With Config.Prometheus set, Init also attaches a manual reader, and the
// token-gated /metrics handlers render what it collects. Nothing is pushed
// anywhere: the data leaves the process only in answer to an authenticated
// scrape.
//
// Like pkg/dashboard/metrics_prometheus.go this writes the text format
// directly instead of depending on prometheus/client_golang.

import (
	"context"
	"crypto/subtle"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

const (
	metricsEnabledEnv = "HIVE_METRICS_ENABLED"
	metricsTokenEnv   = "HIVE_METRICS_TOKEN" // #nosec G101 -- env var name, not a credential

	// PrometheusContentType is the Content-Type of the text exposition format.
	PrometheusContentType = "text/plain; version=0.0.4; charset=utf-8"

	// prometheusPrefix namespaces every series, as on the rest of /metrics.
	prometheusPrefix = "hive_"
)

// prometheusInstruments names the instruments /metrics exposes. It is an
// allowlist because every attribute of these seven is a bounded enum, which
// does not hold for all instruments on the global MeterProvider (repository
// names, free-text reasons). The names are the Metric* constants of pkg/hub
// and pkg/dashboard, which import this package. Besides the RED pairs this
// includes the hub's tunnel-failure and connection counters (#28530): both
// carry only bounded enums (a fixed failure-reason set; method + route
// pattern), and they are the series an operator scraping the hub needs to
// see tunnels break. It also includes the hub's dropped-pending-webhook
// counter (#29018), whose only attribute is its two-value reason enum.
var prometheusInstruments = map[string]bool{
	"hub.requests":                true,
	"hub.request.duration":        true,
	"hub.tunnel.failures":         true,
	"hub.connections":             true,
	"hub.webhook.pending.dropped": true,
	"dashboard.requests":          true,
	"dashboard.request.duration":  true,
}

// prometheusSource is the reader behind /metrics and the hive_id it reports.
type prometheusSource struct {
	reader *sdkmetric.ManualReader
	hiveID string
}

// activePrometheus is set while a MeterProvider with a Prometheus reader is
// installed.
var activePrometheus atomic.Pointer[prometheusSource]

// MetricsEnabled reports whether HIVE_METRICS_ENABLED turns /metrics on.
func MetricsEnabled(getenv func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(getenv(metricsEnabledEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// MetricsToken returns the bearer token guarding /metrics ("" when unset).
func MetricsToken(getenv func(string) string) string {
	return strings.TrimSpace(getenv(metricsTokenEnv))
}

// AuthorizeMetrics checks a /metrics request against want, the configured
// bearer token. It answers the request and returns false when the scrape is
// refused. It fails closed: with no token configured every request gets 403
// (#3399, #3785).
func AuthorizeMetrics(w http.ResponseWriter, r *http.Request, want string) bool {
	if want == "" {
		http.Error(w, "metrics are enabled (HIVE_METRICS_ENABLED) but no HIVE_METRICS_TOKEN is configured; refusing to serve metrics unauthenticated", http.StatusForbidden)
		return false
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="hive-metrics"`)
		http.Error(w, "metrics require a bearer token", http.StatusUnauthorized)
		return false
	}
	return true
}

// newPrometheusReader creates the reader /metrics collects from. The returned
// activate publishes it and returns the function that withdraws it again.
func newPrometheusReader(cfg Config) (reader *sdkmetric.ManualReader, activate func() func(context.Context) error) {
	src := &prometheusSource{reader: sdkmetric.NewManualReader(), hiveID: cfg.HiveID}
	return src.reader, func() func(context.Context) error {
		activePrometheus.Store(src)
		return func(context.Context) error {
			activePrometheus.CompareAndSwap(src, nil)
			return nil
		}
	}
}

// initPrometheusOnly installs a MeterProvider that serves /metrics alone, for
// a process with no OTLP pipeline. It is a no-op unless cfg.Prometheus is set.
// Instruments /metrics does not expose are dropped, so they cost as little as
// they do on the no-op provider.
func initPrometheusOnly(cfg Config) func(context.Context) error {
	if !cfg.Prometheus {
		return noopShutdown
	}
	reader, activate := newPrometheusReader(cfg)
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(reader),
		sdkmetric.WithView(func(i sdkmetric.Instrument) (sdkmetric.Stream, bool) {
			return sdkmetric.Stream{
				Name:        i.Name,
				Description: i.Description,
				Unit:        i.Unit,
				Aggregation: sdkmetric.AggregationDrop{},
			}, !prometheusInstruments[i.Name]
		}),
	)
	otel.SetMeterProvider(mp)
	return joinShutdown(activate(), mp.Shutdown)
}

// WritePrometheus writes the request metrics in the Prometheus text format,
// each series labelled with hiveID, or with the Config.HiveID given to Init
// when hiveID is empty. It writes nothing when Init did not arm the reader.
func WritePrometheus(ctx context.Context, w io.Writer, hiveID string) error {
	src := activePrometheus.Load()
	if src == nil {
		return nil
	}
	if hiveID == "" {
		hiveID = src.hiveID
	}
	var rm metricdata.ResourceMetrics
	if err := src.reader.Collect(ctx, &rm); err != nil {
		return fmt.Errorf("collecting request metrics: %w", err)
	}
	var families []string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if !prometheusInstruments[m.Name] {
				continue
			}
			if f := prometheusFamily(m, hiveID); f != "" {
				families = append(families, f)
			}
		}
	}
	sort.Strings(families)
	_, err := io.WriteString(w, strings.Join(families, ""))
	return err
}

// prometheusFamily renders one instrument with its HELP and TYPE lines. Only
// the two shapes the exposed instruments have are supported: an int64 counter
// and an explicit-bucket float64 histogram.
func prometheusFamily(m metricdata.Metrics, hiveID string) string {
	name := prometheusPrefix + prometheusName(m.Name)
	if m.Unit == "s" {
		name += "_seconds"
	}
	var typ string
	var series []string
	switch data := m.Data.(type) {
	case metricdata.Sum[int64]:
		typ = "counter"
		name += "_total"
		for _, dp := range data.DataPoints {
			series = append(series, fmt.Sprintf("%s{%s} %d\n", name, prometheusLabels(hiveID, dp.Attributes), dp.Value))
		}
	case metricdata.Histogram[float64]:
		typ = "histogram"
		for _, dp := range data.DataPoints {
			series = append(series, prometheusHistogram(name, prometheusLabels(hiveID, dp.Attributes), dp))
		}
	default:
		return ""
	}
	// The SDK returns data points in map order; sort for a stable exposition.
	sort.Strings(series)
	return fmt.Sprintf("# HELP %s %s\n# TYPE %s %s\n", name, m.Description, name, typ) + strings.Join(series, "")
}

// prometheusHistogram renders one histogram series. OTel bucket counts are
// per bucket; Prometheus buckets are cumulative.
func prometheusHistogram(name, labels string, dp metricdata.HistogramDataPoint[float64]) string {
	var b strings.Builder
	var cumulative uint64
	for i, bound := range dp.Bounds {
		cumulative += dp.BucketCounts[i]
		fmt.Fprintf(&b, "%s_bucket{%s,le=\"%s\"} %d\n", name, labels, prometheusFloat(bound), cumulative)
	}
	fmt.Fprintf(&b, "%s_bucket{%s,le=\"+Inf\"} %d\n", name, labels, dp.Count)
	fmt.Fprintf(&b, "%s_sum{%s} %s\n", name, labels, prometheusFloat(dp.Sum))
	fmt.Fprintf(&b, "%s_count{%s} %d\n", name, labels, dp.Count)
	return b.String()
}

func prometheusFloat(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

// prometheusName replaces every character a metric or label name may not
// contain with an underscore.
func prometheusName(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, name)
}

// prometheusLabelEscaper applies the only escapes the text format defines for
// a label value.
var prometheusLabelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func prometheusLabels(hiveID string, attrs attribute.Set) string {
	var b strings.Builder
	write := func(name, value string) {
		fmt.Fprintf(&b, `%s="%s"`, name, prometheusLabelEscaper.Replace(strings.ToValidUTF8(value, "\uFFFD")))
	}
	write("hive_id", hiveID)
	for _, kv := range attrs.ToSlice() {
		b.WriteByte(',')
		write(prometheusName(string(kv.Key)), kv.Value.String())
	}
	return b.String()
}
