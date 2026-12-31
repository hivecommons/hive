package forge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"testing"
)

// TestIsUnavailable: a 5xx or 429 answer, a timeout or a network error is a
// forge outage; a 403, 404 or plain error is not (hivecommons/hive#29101).
func TestIsUnavailable(t *testing.T) {
	status := func(code int) error {
		return fmt.Errorf("forgejo: read token user: %w", &giteaStatusError{label: "forgejo", endpoint: "/user", status: code, body: "<html>"})
	}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"nil":      {nil, false},
		"503":      {status(http.StatusServiceUnavailable), true},
		"500":      {status(http.StatusInternalServerError), true},
		"502":      {status(http.StatusBadGateway), true},
		"429":      {status(http.StatusTooManyRequests), true},
		"403":      {status(http.StatusForbidden), false},
		"404":      {status(http.StatusNotFound), false},
		"401":      {status(http.StatusUnauthorized), false},
		"deadline": {fmt.Errorf("get: %w", context.DeadlineExceeded), true},
		"net":      {&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, true},
		"plain":    {errors.New("boom"), false},
	} {
		if got := IsUnavailable(tc.err); got != tc.want {
			t.Errorf("%s: IsUnavailable = %v, want %v", name, got, tc.want)
		}
	}
}
