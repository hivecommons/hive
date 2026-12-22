package apiproxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// useTestMetrics swaps the global proxy instruments for a ManualReader-backed
// set for the test's lifetime, mirroring crux/serve's metrics tests.
func useTestMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m := newProxyMetrics(mp.Meter(instrumentationName))
	prev := globalProxyMetrics
	globalProxyMetrics = func() proxyMetrics { return m }
	t.Cleanup(func() {
		globalProxyMetrics = prev
		_ = mp.Shutdown(context.Background())
	})
	return reader
}

func collectMetrics(t *testing.T, reader *sdkmetric.ManualReader) metricdata.ResourceMetrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return rm
}

// A proxied request is counted once by method and status class, with a
// duration point, and no attribute carries the request path or body.
func TestRequestMetricsByMethodAndStatusClass(t *testing.T) {
	reader := useTestMetrics(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstream.Close()

	p, err := New(upstream.URL, nil, "", testGateToken)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages/secret-model-xyz", strings.NewReader(`{"model":"secret-model-xyz"}`))
	req.Header.Set("X-Api-Key", testGateToken)
	p.ServeHTTP(httptest.NewRecorder(), req)

	rm := collectMetrics(t, reader)
	got := map[string]string{}
	var durations int
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				if m.Name != requestCountMetric {
					t.Errorf("unexpected counter %q", m.Name)
				}
				for _, dp := range data.DataPoints {
					if dp.Attributes.Len() != 2 {
						t.Errorf("attributes = %v, want exactly method and status_class", dp.Attributes)
					}
					method, _ := dp.Attributes.Value(attrMethod)
					class, _ := dp.Attributes.Value(attrStatusClass)
					got[method.AsString()] = class.AsString()
					for _, kv := range dp.Attributes.ToSlice() {
						if strings.Contains(kv.Value.Emit(), "secret-model-xyz") {
							t.Errorf("attribute %s=%q leaks the request path or body", kv.Key, kv.Value.Emit())
						}
					}
				}
			case metricdata.Histogram[float64]:
				if m.Name != requestDurationMetric || m.Unit != "s" {
					t.Errorf("unexpected histogram %q unit %q", m.Name, m.Unit)
				}
				durations += len(data.DataPoints)
			}
		}
	}
	if got[http.MethodPost] != statusClass4xx || len(got) != 1 {
		t.Errorf("points = %v, want one POST point, 4xx", got)
	}
	if durations != 1 {
		t.Errorf("duration points = %d, want 1", durations)
	}
}

// Both gate refusal lanes are counted, each with its bounded reason and the
// refusal status class, and nothing reaches the upstream.
func TestAuthRejectionMetricsByReason(t *testing.T) {
	reader := useTestMetrics(t)

	// Misconfigured proxy (no gate token): 503, no_token_configured.
	misconfigured, err := New("http://127.0.0.1:1", nil, "host-api-key", "")
	if err != nil {
		t.Fatal(err)
	}
	misconfigured.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/messages", nil))

	// Configured gate, caller without credentials: 401, missing_or_invalid_token.
	gated, err := New("http://127.0.0.1:1", nil, "", testGateToken)
	if err != nil {
		t.Fatal(err)
	}
	gated.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/messages", nil))

	rm := collectMetrics(t, reader)
	rejections := map[string]int64{}
	requests := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if data, ok := m.Data.(metricdata.Sum[int64]); ok {
				for _, dp := range data.DataPoints {
					switch m.Name {
					case authRejectionMetric:
						reason, _ := dp.Attributes.Value(attrReason)
						rejections[reason.AsString()] = dp.Value
					case requestCountMetric:
						class, _ := dp.Attributes.Value(attrStatusClass)
						requests[class.AsString()] = dp.Value
					}
				}
			}
		}
	}
	if rejections[rejectNoTokenConfigured] != 1 || rejections[rejectInvalidToken] != 1 || len(rejections) != 2 {
		t.Errorf("rejections = %v, want one %q and one %q", rejections, rejectNoTokenConfigured, rejectInvalidToken)
	}
	if requests[statusClass5xx] != 1 || requests[statusClass4xx] != 1 || len(requests) != 2 {
		t.Errorf("requests = %v, want one 5xx and one 4xx", requests)
	}
}

// A proxy error (unreachable upstream) is visible as a 5xx request point, not
// just in the logs.
func TestUpstreamErrorCountsAs5xx(t *testing.T) {
	reader := useTestMetrics(t)

	p, err := New("http://127.0.0.1:1", nil, "", testGateToken)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("{}"))
	req.Header.Set("X-Api-Key", testGateToken)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", w.Code)
	}

	rm := collectMetrics(t, reader)
	var got string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != requestCountMetric {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				class, _ := dp.Attributes.Value(attrStatusClass)
				got = class.AsString()
			}
		}
	}
	if got != statusClass5xx {
		t.Errorf("status class = %q, want %q", got, statusClass5xx)
	}
}

func TestBoundedMethod(t *testing.T) {
	for _, tc := range []struct{ method, want string }{
		{http.MethodGet, http.MethodGet},
		{http.MethodPost, http.MethodPost},
		{"BREW", methodOther},
		{"get", methodOther},
		{"", methodOther},
	} {
		if got := boundedMethod(tc.method); got != tc.want {
			t.Errorf("boundedMethod(%q) = %q, want %q", tc.method, got, tc.want)
		}
	}
}

func TestStatusClassBoundaries(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{
		{100, statusClass1xx},
		{204, statusClass2xx},
		{302, statusClass3xx},
		{401, statusClass4xx},
		{502, statusClass5xx},
		{599, statusClass5xx},
	} {
		if got := statusClass(tc.status); got != tc.want {
			t.Errorf("statusClass(%d) = %q, want %q", tc.status, got, tc.want)
		}
	}
}
