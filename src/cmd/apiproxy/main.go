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

	"github.com/hivecommons/hive/pkg/apiproxy"
)

const (
	defaultProxyHost = "127.0.0.1"
	eventLogMode     = 0o600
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
		defer func() { _ = f.Close() }() // process runs under ListenAndServe until killed; defer is unreachable in normal operation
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// OTLP export when OTEL_EXPORTER_OTLP_* names an endpoint; a no-op
	// otherwise (hivecommons/hive#28159). Must run before any request triggers
	// pkg/apiproxy's sync.OnceValue meter lookup. A bad configuration costs
	// telemetry, never the proxy.
	flushTelemetry, err := initTelemetry(ctx)
	if err != nil {
		slog.Warn("apiproxy: telemetry disabled", "error", err)
	}
	defer flushTelemetry()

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
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ListenAndServe()
	}()
	slog.Info("apiproxy listening", "addr", addr, "upstream", *upstream)
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "error", err)
			flushTelemetry()
			os.Exit(1)
		}
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(sctx); err != nil {
			slog.Error("shutdown error", "error", err)
		}
	}
}
