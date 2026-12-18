package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
)

// memWireLedger is the in-memory WireUsageLedger the tests assert against.
type memWireLedger struct {
	mu  sync.Mutex
	evs []WireUsageEvent
}

func (m *memWireLedger) Record(ev WireUsageEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.evs = append(m.evs, ev)
}

func (m *memWireLedger) rows() []WireUsageEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]WireUsageEvent, len(m.evs))
	copy(out, m.evs)
	return out
}

func (m *memWireLedger) count() int { return len(m.rows()) }

func newWireUsageTestProxy(ledger WireUsageLedger, endpoint string) *GitHubProxy {
	p := newInferenceTestProxy()
	p.SetWireUsageLedger(ledger)
	p.inference.Set("agent", &InferenceRoute{Backend: "vllm", Endpoint: endpoint, Model: "test-model"})
	return p
}

func sendAnthropicMessages(t *testing.T, p *GitHubProxy, stream bool) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"model":"test","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`
	if stream {
		body = `{"model":"test","max_tokens":8,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18444/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "sk-hive-agent")
	w := httptest.NewRecorder()
	p.inferenceTranslatorHandler().ServeHTTP(w, req)
	return w
}

// One row per request, streaming and non-streaming alike.
func TestWireUsageLedgerOneRowPerRequest(t *testing.T) {
	upstream := startMockVLLM(t)
	defer upstream.Close()

	cases := []struct {
		name   string
		stream bool
		in     int64
		out    int64
	}{
		{name: "non-streaming", stream: false, in: 10, out: 5},
		{name: "streaming", stream: true, in: 10, out: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ledger := &memWireLedger{}
			p := newWireUsageTestProxy(ledger, upstream.URL)
			w := sendAnthropicMessages(t, p, tc.stream)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body %s", w.Code, w.Body.String())
			}
			rows := ledger.rows()
			if len(rows) != 1 {
				t.Fatalf("rows = %d, want exactly 1 (streaming must not emit per chunk)", len(rows))
			}
			ev := rows[0]
			if ev.RequestID == "" || !strings.HasPrefix(ev.RequestID, "wire-") {
				t.Fatalf("request_id = %q", ev.RequestID)
			}
			if ev.Agent != "agent" || ev.Backend != "vllm" || ev.Provider != "vllm" || ev.Model != "test-model" {
				t.Fatalf("identity = %+v", ev)
			}
			if ev.InputTokens != tc.in || ev.OutputTokens != tc.out {
				t.Fatalf("tokens = %d/%d, want %d/%d", ev.InputTokens, ev.OutputTokens, tc.in, tc.out)
			}
			if ev.Outcome != wireOutcomeOK {
				t.Fatalf("outcome = %q", ev.Outcome)
			}
			if ev.MeasureSource != WireMeasureSource || ev.BillingBasis != wireBillingBasisUnknown {
				t.Fatalf("provenance = %q/%q", ev.MeasureSource, ev.BillingBasis)
			}
			if ev.Attempts != 1 {
				t.Fatalf("attempts = %d", ev.Attempts)
			}
			if ev.StartedAt == "" || ev.EndedAt == "" {
				t.Fatalf("timestamps = %q/%q", ev.StartedAt, ev.EndedAt)
			}
		})
	}
}

// Each request gets its own id; a row's id is never reused.
func TestWireUsageLedgerMintsDistinctRequestIDs(t *testing.T) {
	upstream := startMockVLLM(t)
	defer upstream.Close()

	ledger := &memWireLedger{}
	p := newWireUsageTestProxy(ledger, upstream.URL)
	for i := 0; i < 3; i++ {
		if w := sendAnthropicMessages(t, p, false); w.Code != http.StatusOK {
			t.Fatalf("request %d status = %d", i, w.Code)
		}
	}
	rows := ledger.rows()
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	seen := make(map[string]bool, len(rows))
	for _, ev := range rows {
		if seen[ev.RequestID] {
			t.Fatalf("request_id %q reused", ev.RequestID)
		}
		seen[ev.RequestID] = true
	}
}

// A retried request is one row, with attempts counting the upstream sends.
func TestWireUsageLedgerRetryIsOneRowWithAttempts(t *testing.T) {
	var sends int
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sends++
		n := sends
		mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		if n == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":"rate limited"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":2}}`)
	}))
	defer upstream.Close()

	SetInferenceResilience(config.InferenceResilience{
		RetryEnabled: true,
		MaxRetries:   1,
		BaseDelay:    time.Millisecond,
		MaxDelay:     time.Millisecond,
	})
	t.Cleanup(func() { SetInferenceResilience(config.InferenceResilience{}) })

	ledger := &memWireLedger{}
	p := newWireUsageTestProxy(ledger, upstream.URL)
	if w := sendAnthropicMessages(t, p, false); w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body.String())
	}
	rows := ledger.rows()
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want exactly 1 across the retry", len(rows))
	}
	if rows[0].Attempts != 2 {
		t.Fatalf("attempts = %d, want 2", rows[0].Attempts)
	}
	if rows[0].InputTokens != 7 || rows[0].OutputTokens != 2 || rows[0].Outcome != wireOutcomeOK {
		t.Fatalf("row = %+v", rows[0])
	}
}

// A cancelled stream emits one error row carrying the tokens observed before
// the cancellation.
func TestWireUsageLedgerCancelledStreamIsOneErrorRow(t *testing.T) {
	firstChunk := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		// A cumulative usage chunk arrives before the client goes away.
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"par"}}],`+
			`"usage":{"prompt_tokens":9,"completion_tokens":4}}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		close(firstChunk)
		<-r.Context().Done()
	}))
	defer upstream.Close()

	ledger := &memWireLedger{}
	p := newWireUsageTestProxy(ledger, upstream.URL)

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18444/v1/messages",
		strings.NewReader(`{"model":"test","max_tokens":8,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "sk-hive-agent")
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	req = req.WithContext(ctx)

	// The relay tallies a chunk's usage before it writes the chunk's
	// text_delta downstream, so seeing that delta means the partial usage is
	// recorded. A fixed sleep here flaked on loaded race runners (#24351).
	relayed := &signalOnWriteRecorder{ResponseRecorder: httptest.NewRecorder(), marker: "text_delta", seen: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		p.inferenceTranslatorHandler().ServeHTTP(relayed, req)
		close(done)
	}()

	select {
	case <-firstChunk:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream never delivered the first chunk")
	}
	select {
	case <-relayed.seen:
	case <-time.After(5 * time.Second):
		t.Fatal("relay never forwarded the first chunk")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return after cancellation")
	}

	rows := ledger.rows()
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want exactly 1 for a cancelled request", len(rows))
	}
	ev := rows[0]
	if ev.Outcome != wireOutcomeError {
		t.Fatalf("outcome = %q, want error", ev.Outcome)
	}
	if ev.InputTokens != 9 || ev.OutputTokens != 4 {
		t.Fatalf("partial tokens = %d/%d, want 9/4", ev.InputTokens, ev.OutputTokens)
	}
}

// signalOnWriteRecorder closes seen once the bytes written so far contain
// marker. It guards the recorder, which the handler writes from another
// goroutine.
type signalOnWriteRecorder struct {
	*httptest.ResponseRecorder
	marker string
	seen   chan struct{}

	mu   sync.Mutex
	buf  strings.Builder
	once sync.Once
}

func (r *signalOnWriteRecorder) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf.Write(b)
	if strings.Contains(r.buf.String(), r.marker) {
		r.once.Do(func() { close(r.seen) })
	}
	return r.ResponseRecorder.Write(b)
}

func (r *signalOnWriteRecorder) WriteHeader(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ResponseRecorder.WriteHeader(code)
}

func (r *signalOnWriteRecorder) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ResponseRecorder.Flush()
}

// A ledger that fails (or panics) never changes the proxied response.
func TestWireUsageLedgerFailureDoesNotAffectResponse(t *testing.T) {
	upstream := startMockVLLM(t)
	defer upstream.Close()

	failLedger := newWireUsageLedgerWithWriter(func(WireUsageEvent) error {
		return errors.New("disk full")
	}, slog.Default())
	defer failLedger.Close()
	panicLedger := &panicWireLedger{}

	for _, ledger := range []WireUsageLedger{failLedger, panicLedger} {
		p := newWireUsageTestProxy(ledger, upstream.URL)
		w := sendAnthropicMessages(t, p, false)
		if w.Code != http.StatusOK {
			t.Fatalf("%T: status = %d, body %s", ledger, w.Code, w.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("%T: response is not JSON: %v (%s)", ledger, err, w.Body.String())
		}
		if body["type"] != "message" {
			t.Fatalf("%T: response = %v", ledger, body["type"])
		}
	}
}

type panicWireLedger struct{}

func (*panicWireLedger) Record(WireUsageEvent) { panic("ledger blew up") }

// A non-inference request on the translator path (count_tokens, telemetry) is
// answered locally and writes no row.
func TestWireUsageLedgerNoEventForNonInferenceRequest(t *testing.T) {
	upstream := startMockVLLM(t)
	defer upstream.Close()

	ledger := &memWireLedger{}
	p := newWireUsageTestProxy(ledger, upstream.URL)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18444/v1/messages/count_tokens",
		strings.NewReader(`{"model":"test","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "sk-hive-agent")
	p.inferenceTranslatorHandler().ServeHTTP(httptest.NewRecorder(), req)
	if n := ledger.count(); n != 0 {
		t.Fatalf("rows = %d, want 0 for a non-inference request", n)
	}
}

// The Copilot sniff path emits the same one row per request, labelled with the
// Copilot backend and provider.
func TestWireUsageLedgerCopilotSniffOneRow(t *testing.T) {
	p, _ := newTestProxyWithCA(t)
	ledger := &memWireLedger{}
	p.SetWireUsageLedger(ledger)

	upstreamLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstreamLn.Close()
	go func() {
		conn, err := upstreamLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
		_ = req.Body.Close()
		respBody := `{"model":"gpt-5","choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":120,"completion_tokens":34}}`
		fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(respBody), respBody)
	}()
	upstreamConn, err := net.Dial("tcp", upstreamLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer upstreamConn.Close()

	clientLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer clientLn.Close()
	tlsCert, err := p.forgeCert("api.githubcopilot.com")
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(p.caX509)

	proxyDone := make(chan struct{})
	go func() {
		defer close(proxyDone)
		raw, err := clientLn.Accept()
		if err != nil {
			return
		}
		tlsConn := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{tlsCert}})
		if err := tlsConn.Handshake(); err != nil {
			return
		}
		p.proxyCopilotHTTP(tlsConn, upstreamConn, "api.githubcopilot.com", "worker1")
		_ = tlsConn.Close()
	}()

	clientConn, err := tls.Dial("tcp", clientLn.Addr().String(), &tls.Config{
		ServerName: "api.githubcopilot.com",
		RootCAs:    pool,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()
	reqBody := `{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`
	fmt.Fprintf(clientConn, "POST /chat/completions HTTP/1.1\r\nHost: api.githubcopilot.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(reqBody), reqBody)
	resp, err := http.ReadResponse(bufio.NewReader(clientConn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	<-proxyDone

	rows := ledger.rows()
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	ev := rows[0]
	if ev.Backend != wireBackendCopilot || ev.Provider != wireProviderCopilot || ev.Model != "gpt-5" {
		t.Fatalf("identity = %+v", ev)
	}
	if ev.InputTokens != 120 || ev.OutputTokens != 34 || ev.Outcome != wireOutcomeOK {
		t.Fatalf("row = %+v", ev)
	}
}

// The event struct cannot carry anything but the allowed metadata fields.
func TestWireUsageEventCarriesOnlyMetadata(t *testing.T) {
	ev := WireUsageEvent{
		RequestID:           "wire-1",
		Agent:               "agent",
		Backend:             "vllm",
		Provider:            "vllm",
		Model:               "test-model",
		InputTokens:         1,
		OutputTokens:        2,
		CacheReadTokens:     3,
		CacheCreationTokens: 4,
		StartedAt:           "2026-12-02T00:00:00Z",
		EndedAt:             "2026-12-02T00:00:01Z",
		Outcome:             wireOutcomeOK,
		Attempts:            1,
		MeasureSource:       WireMeasureSource,
		BillingBasis:        wireBillingBasisUnknown,
		PriceCatalogPin:     "abc123",
		ProviderRequestID:   "req-123",
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		"request_id": true, "agent": true, "backend": true, "provider": true,
		"model": true, "input_tokens": true, "output_tokens": true,
		"cache_read_tokens": true, "cache_creation_tokens": true,
		"started_at": true, "ended_at": true, "outcome": true, "attempts": true,
		"measure_source": true, "billing_basis": true, "price_catalog_pin": true,
		"provider_request_id": true,
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := make([]string, 0, len(allowed))
	for k := range allowed {
		want = append(want, k)
	}
	sort.Strings(want)
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("serialized keys = %v, want %v", keys, want)
	}
	for _, forbidden := range []string{"prompt", "completion", "headers", "header", "url", "path", "credential", "body"} {
		if _, ok := fields[forbidden]; ok {
			t.Fatalf("forbidden field %q is serializable", forbidden)
		}
	}
	// Every struct field is a scalar: no nested object can smuggle content.
	typ := reflect.TypeOf(WireUsageEvent{})
	for i := 0; i < typ.NumField(); i++ {
		switch typ.Field(i).Type.Kind() {
		case reflect.String, reflect.Int, reflect.Int64:
		default:
			t.Fatalf("field %s is not a scalar", typ.Field(i).Name)
		}
	}
}

// A provider id is copied only when it is id-shaped, and never invented.
func TestWireProviderRequestID(t *testing.T) {
	if got := wireProviderRequestID(http.Header{"X-Request-Id": {"req_abc-123.4:5"}}); got != "req_abc-123.4:5" {
		t.Fatalf("got %q", got)
	}
	if got := wireProviderRequestID(http.Header{"Request-Id": {"has space"}}); got != "" {
		t.Fatalf("malformed id accepted: %q", got)
	}
	if got := wireProviderRequestID(http.Header{}); got != "" {
		t.Fatalf("absent id invented: %q", got)
	}
}

// The file ledger appends one JSON line per event and creates its own
// subdirectory so the token collector's "*.jsonl" glob cannot pick it up.
func TestFileWireUsageLedgerAppendsJSONL(t *testing.T) {
	dir := t.TempDir()
	l := NewFileWireUsageLedger(dir, slog.Default())
	l.Record(WireUsageEvent{RequestID: "wire-a", Agent: "a", Outcome: wireOutcomeOK})
	l.Record(WireUsageEvent{RequestID: "wire-b", Agent: "b", Outcome: wireOutcomeError})
	l.Close()

	path := filepath.Join(dir, wireUsageDirName, wireUsageFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d, want 2: %q", len(lines), data)
	}
	for i, id := range []string{"wire-a", "wire-b"} {
		var ev WireUsageEvent
		if err := json.Unmarshal([]byte(lines[i]), &ev); err != nil {
			t.Fatalf("line %d is not JSON: %v", i, err)
		}
		if ev.RequestID != id {
			t.Fatalf("line %d request_id = %q, want %q", i, ev.RequestID, id)
		}
	}
	// The collector scans the metrics dir, not this subdirectory.
	if matches, _ := filepath.Glob(filepath.Join(dir, "*.jsonl")); len(matches) != 0 {
		t.Fatalf("ledger is visible to the collector glob: %v", matches)
	}
}
