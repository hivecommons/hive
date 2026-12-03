package substratebroker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestRequestMetricsAttributesStayBounded(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m := newRequestMetrics(mp.Meter(instrumentationName))
	prev := globalRequestMetrics
	globalRequestMetrics = func() requestMetrics { return m }
	t.Cleanup(func() {
		globalRequestMetrics = prev
		_ = mp.Shutdown(context.Background())
	})

	var reg Registry
	h := newTestHandler(t, &reg, nil)
	const secret = "s3cret-token"
	for _, tc := range []struct{ method, target string }{
		{http.MethodPost, PushPath + "?repo=" + testRepo + "&branch=" + testBranch},
		{http.MethodGet, PullsPath},
		{http.MethodPost, "/other/" + secret},
		{http.MethodPost, PullsPath},
	} {
		req := httptest.NewRequest(tc.method, tc.target, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+secret)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}

	allowed := map[attribute.Key]map[string]bool{
		attrRoute:       {routePush: true, routePulls: true, routeUnknown: true},
		attrStatusClass: {statusClass2xx: true, statusClass4xx: true, statusClass5xx: true},
		attrCode: {codeNone: true, codeBadRequest: true, codeUnauthorized: true, codeForbidden: true, codeNotFound: true,
			codeMethodNotAllow: true, codeTooLarge: true, codeUnprocessable: true, codeUnavailable: true, codeOther: true},
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	var points int
	for _, sm := range rm.ScopeMetrics {
		for _, mt := range sm.Metrics {
			var sets []attribute.Set
			switch data := mt.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range data.DataPoints {
					sets = append(sets, dp.Attributes)
				}
			case metricdata.Histogram[float64]:
				for _, dp := range data.DataPoints {
					sets = append(sets, dp.Attributes)
				}
			}
			for _, set := range sets {
				points++
				if set.Len() != len(allowed) {
					t.Errorf("%s: attribute set %v has %d keys, want %d", mt.Name, set.ToSlice(), set.Len(), len(allowed))
				}
				for _, kv := range set.ToSlice() {
					if !allowed[kv.Key][kv.Value.AsString()] {
						t.Errorf("%s: unbounded attribute %s=%q", mt.Name, kv.Key, kv.Value.AsString())
					}
				}
			}
		}
	}
	if points == 0 {
		t.Fatal("no data points recorded")
	}
}
