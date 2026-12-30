package main

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteRelayResultLogsWriteFailure(t *testing.T) {
	var buf bytes.Buffer
	saved := slog.Default()
	t.Cleanup(func() { slog.SetDefault(saved) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))

	// The request's directory does not exist, so the result write fails.
	req := filepath.Join(t.TempDir(), "missing", "req-1.json")
	writeRelayResult(req, map[string]string{"ok": "true"})

	got := buf.String()
	if !strings.Contains(got, "level=WARN") || !strings.Contains(got, "could not write result file") || !strings.Contains(got, req) {
		t.Fatalf("expected a warning naming the request path, got %q", got)
	}
}

func TestWriteRelayResultLogsMarshalFailure(t *testing.T) {
	var buf bytes.Buffer
	saved := slog.Default()
	t.Cleanup(func() { slog.SetDefault(saved) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))

	req := filepath.Join(t.TempDir(), "req-2.json")
	writeRelayResult(req, make(chan int))

	if got := buf.String(); !strings.Contains(got, "could not marshal result") {
		t.Fatalf("expected a marshal warning, got %q", got)
	}
}
