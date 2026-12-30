package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hivecommons/hive/crux/telemetry"
	"github.com/hivecommons/hive/pkg/apiproxy"
)

const (
	defaultProxyHost = "127.0.0.1"
	eventLogMode     = 0o600
	// serverHeaderTimeout cuts a connection whose request headers never
	// finish arriving. The header read completes before the client-auth gate
	// in ServeHTTP (pkg/apiproxy/proxy.go) ever runs, so without this bound a
	// caller that dribbles headers byte-by-byte holds each connection
	// indefinitely pre-auth; in the documented --host 0.0.0.0 mode that lets
	// an unauthenticated remote exhaust the process's file descriptors. 30s
	// matches the crux inference translator's httpReadTimeout
	// (crux/proxy/github_proxy_connect.go).
	serverHeaderTimeout = 30 * time.Second
	// serverIdleTimeout closes keep-alive connections that sit idle between
	// requests, so merely opening connections pins no file descriptors. It
	// never touches an in-flight request, so SSE streams are unaffected.
	serverIdleTimeout = 2 * time.Minute
	// shutdownGrace bounds the HTTP drain once SIGINT/SIGTERM arrives: the
	// proxy's SSE streams are long-lived, so an unbounded Shutdown would wait
	// on them forever. The telemetry flush bounds itself the same way
	// (crux/telemetry's 5s shutdownTimeout), so a dead collector cannot hold
	// the process open either.
	shutdownGrace = 5 * time.Second
	// telemetryService is the OTel service.name this process reports when
	// OTEL_SERVICE_NAME does not name one.
	telemetryService = "apiproxy"
)

// errMissingClientAuthToken reports the fail-closed startup contract: without a
// client auth token any co-resident loopback process could have its requests
// fulfilled with the host upstream key, so the proxy refuses to start.
var errMissingClientAuthToken = errors.New("PROXY_AUTH_TOKEN is required: without it the proxy would accept unauthenticated callers and grant them the host upstream key")

// openEventLog opens the event log for appending, owner-only. The log records
// inference payloads, so it must not be readable by other local users. The
// mode passed to OpenFile only applies when the file is created, so a log left
// world-readable by an earlier version is tightened with an explicit Chmod.
func openEventLog(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, eventLogMode)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(eventLogMode); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// clientAuthTokenFromEnv returns the token callers must present to the proxy,
// or an error when it is unset so the caller can fail closed.
func clientAuthTokenFromEnv(getenv func(string) string) (string, error) {
	token := getenv("PROXY_AUTH_TOKEN")
	if token == "" {
		return "", errMissingClientAuthToken
	}
	return token, nil
}

// upstreamAPIKeyFromEnv returns the credential the proxy swaps in on the
// outbound request when the caller has no upstream credential of its own.
func upstreamAPIKeyFromEnv(getenv func(string) string) string {
	return getenv("ANTHROPIC_API_KEY")
}

// newHTTPServer builds the inbound server with the timeouts this SSE-serving
// surface needs. ReadHeaderTimeout cuts a connection whose request headers
// never finish — the header read completes before the client-auth gate in
// ServeHTTP runs, so it is the only bound on a pre-auth slowloris — and
// IdleTimeout reaps keep-alive connections idle between requests. Neither
// touches an in-flight request. ReadTimeout/WriteTimeout stay deliberately
// unset: either would cut the proxy's long-lived SSE response streams
// mid-body, the same shape as the substrate broker's server
// (cmd/hive/substrate_broker_boot.go).
func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: serverHeaderTimeout,
		IdleTimeout:       serverIdleTimeout,
	}
}

func main() {
	// Operational logging is leveled slog JSON on stderr, matching cmd/hive.
	// stderr keeps it separate from the JSONL event stream, which shares
	// stdout when no --log file is given, so the two never interleave.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))

	port := flag.Int("port", 9000, "port to listen on")
	host := flag.String("host", defaultProxyHost, "host address to listen on (default localhost; set to 0.0.0.0 to expose externally)")
	upstream := flag.String("upstream", "https://api.anthropic.com", "upstream API URL")
	logFile := flag.String("log", "", "log file path (default: stdout)")
	flag.Parse()

	var logWriter *json.Encoder
	if *logFile != "" {
		f, err := openEventLog(*logFile)
		if err != nil {
			slog.Error("failed to open log file", "error", err)
			os.Exit(1)
		}
		defer func() { _ = f.Close() }() // closed when the shutdown lane returns from ListenAndServe
		logWriter = json.NewEncoder(f)
	} else {
		logWriter = json.NewEncoder(os.Stdout)
	}

	handler := func(evt apiproxy.Event) {
		entry := struct {
			Timestamp string          `json:"ts"`
			Agent     string          `json:"agent,omitempty"`
			Direction string          `json:"direction"`
			Method    string          `json:"method,omitempty"`
			Path      string          `json:"path"`
			Status    int             `json:"status,omitempty"`
			Model     string          `json:"model,omitempty"`
			SSEType   string          `json:"sse_type,omitempty"`
			BodySize  int             `json:"body_size"`
			Body      json.RawMessage `json:"body,omitempty"`
		}{
			Timestamp: evt.Timestamp.Format(time.RFC3339),
			Agent:     evt.Agent,
			Direction: evt.Direction,
			Method:    evt.Method,
			Path:      evt.Path,
			Status:    evt.Status,
			Model:     evt.Model,
			SSEType:   evt.SSEType,
			BodySize:  len(evt.Body),
		}
		if evt.SSEType != "" && len(evt.Body) > 0 {
			entry.Body = evt.Body
		}
		if err := logWriter.Encode(entry); err != nil {
			slog.Error("apiproxy: failed to write event log entry", "error", err)
		}
	}

	clientAuthToken, err := clientAuthTokenFromEnv(os.Getenv)
	if err != nil {
		slog.Error("refusing to start", "error", err)
		os.Exit(1)
	}
	upstreamAPIKey := upstreamAPIKeyFromEnv(os.Getenv)
	proxy, err := apiproxy.New(*upstream, handler, upstreamAPIKey, clientAuthToken)
	if err != nil {
		slog.Error("failed to create proxy", "error", err)
		os.Exit(1)
	}

	addr := fmt.Sprintf("%s:%d", *host, *port)
	mux := http.NewServeMux()
	// Liveness only, and deliberately unauthenticated: /healthz is the one
	// route that escapes the client auth gate so a supervisor can tell
	// "process up" from "upstream unreachable" without holding the gate
	// token. It answers from the process alone — no upstream call, no
	// state — so probing it can never spend the host upstream key.
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("/", proxy)

	// OTLP export when OTEL_EXPORTER_OTLP_* names an endpoint; a no-op
	// otherwise (hivecommons/hive#28159). Until this the request instruments
	// in pkg/apiproxy recorded to OTel's global no-op providers in every
	// deployment. A bad configuration costs telemetry, never the proxy.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	flush, err := telemetry.InitFor(ctx, telemetryService, "")
	if err != nil {
		slog.Error("apiproxy: telemetry disabled", "error", err)
	}
	defer flush()

	// SIGINT/SIGTERM cancels ctx: in-flight requests drain (bounded by
	// shutdownGrace), then ListenAndServe returns and the deferred flush
	// exports what the process recorded.
	srv := newHTTPServer(addr, mux)
	go func() {
		<-ctx.Done()
		drainCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		_ = srv.Shutdown(drainCtx)
	}()
	slog.Info("apiproxy listening", "addr", addr, "upstream", *upstream)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server error", "error", err)
		// os.Exit skips the deferred flush; keep the export contract on this
		// lane too. Nothing can have been recorded before the listener bound,
		// but the call is idempotent and bounded either way.
		flush()
		os.Exit(1)
	}
}
