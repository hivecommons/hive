package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// A transient batch failure must not WARN: repeated WARNs are self-reported
// fleet-wide as unclassified_error_repeated (hivecommons/hive#24651).
func TestLogGraphQLPRBatchFailureLevel(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		warn bool
	}{
		{name: "unexpected EOF", err: io.ErrUnexpectedEOF},
		{name: "wrapped unexpected EOF", err: fmt.Errorf("post: %w", io.ErrUnexpectedEOF)},
		{name: "EOF", err: io.EOF},
		{name: "deadline", err: context.DeadlineExceeded},
		{name: "canceled", err: context.Canceled},
		{name: "5xx", err: &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusBadGateway}}},
		{name: "graphql error", err: errors.New("graphql: boom"), warn: true},
		{name: "403", err: &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden}}, warn: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			logGraphQLPRBatchFailure(logger, "org/repo", tt.err)
			out := buf.String()
			if !strings.Contains(out, "github GraphQL PR batch failed") {
				t.Fatalf("missing log line: %q", out)
			}
			if got := strings.Contains(out, "level=WARN"); got != tt.warn {
				t.Fatalf("warn=%v, want %v: %q", got, tt.warn, out)
			}
		})
	}
	logGraphQLPRBatchFailure(nil, "org/repo", io.ErrUnexpectedEOF) // nil logger is a no-op
}
