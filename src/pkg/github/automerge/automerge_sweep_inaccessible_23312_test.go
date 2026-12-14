package automerge

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// #23312: a repo that answers 404 on every sweep is a standing condition and
// must WARN once, not once per sweep.
func TestSweepInaccessibleRepoWarnsOncePerStreak(t *testing.T) {
	var gone atomic.Bool
	gone.Store(true)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gone.Load() {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte("[]"))
	}))
	defer api.Close()
	var logs bytes.Buffer
	c := newAutoMergeSweepClient(api.URL)
	c.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sweep := func() {
		if _, err := c.SweepQueuedAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	warns := func() int {
		n := 0
		for _, l := range strings.Split(logs.String(), "\n") {
			if strings.Contains(l, "level=WARN") && strings.Contains(l, "skipped inaccessible repo") {
				n++
			}
		}
		return n
	}
	for i := 0; i < 5; i++ {
		sweep()
	}
	if got := warns(); got != 1 {
		t.Fatalf("WARNs after 5 sweeps of a 404 repo = %d, want 1\n%s", got, logs.String())
	}
	gone.Store(false)
	sweep()
	gone.Store(true)
	sweep()
	if got := warns(); got != 2 {
		t.Fatalf("WARNs after the repo recovered and vanished again = %d, want 2", got)
	}
}
