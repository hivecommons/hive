package proxy

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// This file is ADR-0027 phase P1 (hivecommons/hive#21093): one metadata-only
// usage row per inference request the proxy carries, written to an append-only
// ledger. It changes no total: the cumulative InferenceSink path is untouched,
// and the token collector does not read this ledger in P1.
//
// Every field below is metadata. No prompt, completion, tool content, header,
// credential, URL or query string can reach a row: the event type carries
// scalars only and nothing here copies request or response bytes into it.
//
// Emission is observation-only. Nothing in this file can allow or deny a
// request: the emitter runs from a deferred hook after the response has been
// produced, and a ledger failure is logged locally and swallowed.

const (
	// WireMeasureSource is the measure_source of every row this file emits.
	WireMeasureSource = "wire"

	// wireOutcomeOK and wireOutcomeError are the only outcome values.
	wireOutcomeOK    = "ok"
	wireOutcomeError = "error"

	// wireBillingBasisUnknown is the P1 basis: the proxy cannot tell a metered
	// gateway bill from a subscription-covered request, so it never claims one.
	wireBillingBasisUnknown = "unknown"

	// wireProviderCopilot labels rows the Copilot sniff path observed, and
	// wireBackendCopilot is the backend name those rows carry.
	wireProviderCopilot = "github-copilot"
	wireBackendCopilot  = "copilot"

	// wireUsageDirName is a subdirectory of the metrics dir on purpose: the
	// token collector globs "<metrics dir>/*.jsonl" and must not scan this
	// append-only ledger as a session file.
	wireUsageDirName  = "wire-usage"
	wireUsageFileName = "ledger.jsonl"

	// wireUsageQueueDepth bounds the pending events between the request path
	// and the writer goroutine. A full queue drops events rather than blocking
	// the proxied request.
	wireUsageQueueDepth = 1024

	wireDirPerm  = 0o755
	wireFilePerm = 0o644

	// wireRequestIDBytes is the entropy of a minted request id (128 bits).
	wireRequestIDBytes = 16
)

// wireUsageNow is a clock seam for tests; production uses time.Now.
var wireUsageNow = time.Now

// wireFallbackSeq keeps a fallback request id unique if crypto/rand ever fails.
var wireFallbackSeq atomic.Uint64

// WireUsageEvent is one metadata-only observation of an inference request.
// The JSON field set is the complete allowed set: a serialization test asserts
// no other key can appear.
type WireUsageEvent struct {
	RequestID           string `json:"request_id"`
	Agent               string `json:"agent"`
	Backend             string `json:"backend"`
	Provider            string `json:"provider,omitempty"`
	Model               string `json:"model"`
	InputTokens         int64  `json:"input_tokens"`
	OutputTokens        int64  `json:"output_tokens"`
	CacheReadTokens     int64  `json:"cache_read_tokens"`
	CacheCreationTokens int64  `json:"cache_creation_tokens"`
	StartedAt           string `json:"started_at"`
	EndedAt             string `json:"ended_at"`
	Outcome             string `json:"outcome"`
	Attempts            int    `json:"attempts"`
	MeasureSource       string `json:"measure_source"`
	BillingBasis        string `json:"billing_basis"`
	PriceCatalogPin     string `json:"price_catalog_pin,omitempty"`
	// ProviderRequestID is the upstream's own request id when the response
	// provides one (a header or body id). It stays empty when the upstream
	// provides none; the proxy never invents one.
	ProviderRequestID string `json:"provider_request_id,omitempty"`
}

// WireUsageLedger receives one event per inference request. Implementations
// must not block: Record is called from the proxied request's completion path.
type WireUsageLedger interface {
	Record(WireUsageEvent)
}

// SetWireUsageLedger installs the append-only wire usage ledger. Until it is
// called (the default) the proxy mints no request id and emits nothing.
func (p *GitHubProxy) SetWireUsageLedger(l WireUsageLedger) {
	p.wireLedger = l
}

// beginWireUsage starts one request's row. It returns nil when no ledger is
// installed, and every method on a nil *wireRequest is a no-op, so a
// disabled ledger costs one nil check per request.
func (p *GitHubProxy) beginWireUsage(agent, backend, model, provider string) *wireRequest {
	if p == nil || p.wireLedger == nil {
		return nil
	}
	now := wireUsageNow().UTC()
	return &wireRequest{
		p: p,
		ev: WireUsageEvent{
			RequestID:     mintWireRequestID(),
			Agent:         agent,
			Backend:       backend,
			Provider:      provider,
			Model:         model,
			StartedAt:     now.Format(time.RFC3339Nano),
			Attempts:      1,
			MeasureSource: WireMeasureSource,
			BillingBasis:  wireBillingBasisUnknown,
		},
	}
}

// wireProviderIDHeaderNames are the upstream headers that carry a provider's
// own request id. They are checked in order; the first usable value wins.
var wireProviderIDHeaderNames = []string{"x-request-id", "request-id", "openai-request-id"}

// wireProviderRequestID returns the upstream's own request id from a response
// header, or "" when none is present or the value is not id-shaped. It reads
// the header value only to copy the id into a row; it is never logged and no
// other header ever reaches the ledger.
func wireProviderRequestID(h http.Header) string {
	for _, name := range wireProviderIDHeaderNames {
		v := h.Get(name)
		if !wireProviderIDShapeOK(v) {
			continue
		}
		return v
	}
	return ""
}

// wireProviderIDShapeOK bounds an upstream id to printable ASCII of a sane
// length, so an unusual header value can never smuggle content or bloat a row.
func wireProviderIDShapeOK(v string) bool {
	const maxProviderIDLen = 128
	if v == "" || len(v) > maxProviderIDLen {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '.', c == ':':
		default:
			return false
		}
	}
	return true
}

// mintWireRequestID returns a random 128-bit id. It never invents a provider
// id: this is the ledger's own identity for the request.
func mintWireRequestID() string {
	var b [wireRequestIDBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail in practice; a clock-plus-counter value is
		// still a unique local id and never reveals request content.
		return fmt.Sprintf("wire-%d-%d", wireUsageNow().UnixNano(), wireFallbackSeq.Add(1))
	}
	return "wire-" + hex.EncodeToString(b[:])
}

// wireRequest accumulates one request's metadata and emits it exactly once, at
// completion. It is safe for the concurrent uses the streaming path makes
// (relay records usage while a deferred finish reads it).
type wireRequest struct {
	p  *GitHubProxy
	mu sync.Mutex
	ev WireUsageEvent
	// once guards the single emit: a second finish does nothing.
	once sync.Once
}

// attempt records that another upstream request was sent for this row.
func (w *wireRequest) attempt() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.ev.Attempts++
	w.mu.Unlock()
}

// setModel replaces the model when the response reports a concrete one (the
// Copilot sniff path resolves the "auto" sentinel this way).
func (w *wireRequest) setModel(model string) {
	if w == nil || model == "" {
		return
	}
	w.mu.Lock()
	w.ev.Model = model
	w.mu.Unlock()
}

// setProviderRequestID records the upstream's own request id when the response
// carries one. An absent id stays empty; none is invented.
func (w *wireRequest) setProviderRequestID(id string) {
	if w == nil || id == "" {
		return
	}
	w.mu.Lock()
	w.ev.ProviderRequestID = id
	w.mu.Unlock()
}

// observeUsage records the usage block seen so far. A usage block is
// cumulative per request, so a later observation replaces the earlier one.
func (w *wireRequest) observeUsage(input, output, cacheRead, cacheCreation int64) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.ev.InputTokens = input
	w.ev.OutputTokens = output
	w.ev.CacheReadTokens = cacheRead
	w.ev.CacheCreationTokens = cacheCreation
	w.mu.Unlock()
}

// succeed marks the request as a completed 2xx. Any request that does not call
// it (error, upstream failure, cancellation) emits with outcome error.
func (w *wireRequest) succeed() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.ev.Outcome = wireOutcomeOK
	w.mu.Unlock()
}

// finish emits the row once. It is intended to be deferred at request entry so
// every return path, including a cancelled one, emits.
func (w *wireRequest) finish() {
	if w == nil {
		return
	}
	w.mu.Lock()
	ev := w.ev
	if ev.Outcome == "" {
		ev.Outcome = wireOutcomeError
	}
	w.mu.Unlock()
	w.once.Do(func() {
		ev.EndedAt = wireUsageNow().UTC().Format(time.RFC3339Nano)
		w.p.recordWireUsage(ev)
	})
}

// recordWireUsage hands one event to the ledger and never fails the request:
// a panic or error from a ledger implementation is logged and swallowed.
func (p *GitHubProxy) recordWireUsage(ev WireUsageEvent) {
	if p == nil || p.wireLedger == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			if p.logger != nil {
				p.logger.Warn("wire usage ledger panicked; event dropped", "agent", ev.Agent, "panic", r)
			}
		}
	}()
	p.wireLedger.Record(ev)
}

// FileWireUsageLedger appends events to <dir>/wire-usage/ledger.jsonl from a
// single writer goroutine. Record never blocks the caller: a full queue drops
// the event and logs it, and a write error is logged and skipped.
type FileWireUsageLedger struct {
	logger *slog.Logger
	ch     chan WireUsageEvent
	// writeLine is the publication seam: production appends one JSON line to
	// the ledger file; tests substitute a collector.
	writeLine func(WireUsageEvent) error
	mu        sync.RWMutex
	closed    bool
	done      chan struct{}
	wg        sync.WaitGroup
}

// NewFileWireUsageLedger returns a ledger appending to dir/wire-usage. The
// directory and file are created on first write; construction cannot fail.
func NewFileWireUsageLedger(dir string, logger *slog.Logger) *FileWireUsageLedger {
	return newWireUsageLedger(appendWireUsageToFile(dir), logger)
}

// newWireUsageLedgerWithWriter is the test seam: a ledger whose event sink is
// writeLine instead of the file.
func newWireUsageLedgerWithWriter(writeLine func(WireUsageEvent) error, logger *slog.Logger) *FileWireUsageLedger {
	return newWireUsageLedger(writeLine, logger)
}

func newWireUsageLedger(writeLine func(WireUsageEvent) error, logger *slog.Logger) *FileWireUsageLedger {
	l := &FileWireUsageLedger{
		logger:    logger,
		ch:        make(chan WireUsageEvent, wireUsageQueueDepth),
		writeLine: writeLine,
		done:      make(chan struct{}),
	}
	l.wg.Add(1)
	go l.run()
	return l
}

// appendWireUsageToFile returns the line writer for the ledger under dir. The
// file is opened lazily on the writer goroutine so a bad dir cannot block
// startup; a failed open is logged and the event dropped on every write.
func appendWireUsageToFile(dir string) func(WireUsageEvent) error {
	var (
		mu sync.Mutex
		f  *os.File
	)
	return func(ev WireUsageEvent) error {
		mu.Lock()
		defer mu.Unlock()
		if f == nil {
			path := filepath.Join(dir, wireUsageDirName, wireUsageFileName)
			if err := os.MkdirAll(filepath.Dir(path), wireDirPerm); err != nil {
				return err
			}
			var err error
			f, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, wireFilePerm)
			if err != nil {
				return err
			}
		}
		line, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		_, err = f.Write(append(line, '\n'))
		return err
	}
}

// Record enqueues one event. It never blocks: when the queue is full the event
// is dropped with a local log line, which is the required fail-open behavior.
func (l *FileWireUsageLedger) Record(ev WireUsageEvent) {
	if l == nil {
		return
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.closed {
		return
	}
	select {
	case l.ch <- ev:
	default:
		l.logger.Warn("wire usage ledger queue full; event dropped", "agent", ev.Agent, "request_id", ev.RequestID)
	}
}

// run drains the queue until Close.
func (l *FileWireUsageLedger) run() {
	defer l.wg.Done()
	for ev := range l.ch {
		if err := l.writeLine(ev); err != nil {
			l.logger.Warn("wire usage ledger write failed; event dropped",
				"agent", ev.Agent, "request_id", ev.RequestID, "error", err)
		}
	}
}

// Close stops accepting events, drains the queue and returns once the writer
// has finished. Events recorded after Close are dropped.
func (l *FileWireUsageLedger) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		<-l.done
		return
	}
	l.closed = true
	close(l.ch)
	l.mu.Unlock()
	l.wg.Wait()
	close(l.done)
}
