package meetllm

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestStatusErrorText(t *testing.T) {
	if got := (&StatusError{Code: 503}).Error(); got != "meeting-llm: model returned 503" {
		t.Fatalf("plain status text %q", got)
	}
	got := (&StatusError{Code: 403, Body: "seat expired"}).Error()
	if !strings.Contains(got, "403") || !strings.Contains(got, "seat expired") {
		t.Fatalf("status text with a body %q", got)
	}
}

func TestStatusCode(t *testing.T) {
	for _, c := range []struct {
		err  error
		code int
		ok   bool
	}{
		{&StatusError{Code: 502}, 502, true},
		{fmt.Errorf("wrapped: %w", &StatusError{Code: 401}), 401, true},
		{errors.New("plain"), 0, false},
		{nil, 0, false},
	} {
		code, ok := StatusCode(c.err)
		if code != c.code || ok != c.ok {
			t.Errorf("StatusCode(%v) = %d,%v want %d,%v", c.err, code, ok, c.code, c.ok)
		}
	}
}

func TestIsProviderFailure(t *testing.T) {
	for code, want := range map[int]bool{
		500: true, 502: true, 503: true, 504: true, 401: true, 403: true,
		400: false, 404: false, 429: false,
	} {
		if got := IsProviderFailure(&StatusError{Code: code}); got != want {
			t.Errorf("IsProviderFailure(%d) = %v, want %v", code, got, want)
		}
	}
	if IsProviderFailure(errors.New("plain")) {
		t.Error("a plain error is not a provider failure")
	}
}

func TestIsTransientStatus(t *testing.T) {
	for code, want := range map[int]bool{
		408: true, 425: true, 429: true, 500: true, 502: true, 503: true, 504: true,
		400: false, 401: false, 403: false, 404: false, 200: false,
	} {
		if got := IsTransientStatus(code); got != want {
			t.Errorf("IsTransientStatus(%d) = %v, want %v", code, got, want)
		}
	}
}
