//go:build !libghostty

package sessionbackend

import "fmt"

// NewLibghostty in a default build: the backend is opt-in at build time
// too, so the cgo/libghostty-vt dependency (pinned libghostty-vt 1.1.0,
// zig 0.17.1, ~8.5 min native build — docs/libghostty-pilot.md) never
// enters the default binary. Build with -tags libghostty to enable.
func NewLibghostty() (Backend, error) {
	return nil, fmt.Errorf("%w: rebuild with -tags libghostty", ErrUnavailable)
}
