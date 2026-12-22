package main

// Background reopen of a colony-only Customers store another process held at
// boot (#22690). During a pod handover the old pod keeps colony.db's lock
// until it exits; one failed open must not leave the section off for the new
// pod's whole life.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	cstore "github.com/hivecommons/colony/store"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/customers"
)

// fastCustomersReopenTiming shrinks the backoff so the retry tests run fast.
func fastCustomersReopenTiming(t *testing.T) {
	t.Helper()
	backoff, backoffMax := customersReopenBackoff, customersReopenBackoffMax
	customersReopenBackoff = 10 * time.Millisecond
	customersReopenBackoffMax = 40 * time.Millisecond
	t.Cleanup(func() { customersReopenBackoff, customersReopenBackoffMax = backoff, backoffMax })
}

// syncBuffer is a log sink safe for the retry goroutine.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func (b *syncBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

var errTestLocked = fmt.Errorf("customers: opening colony.db: %w", cstore.ErrLocked)

// The old pod holds colony.db past the boot open's lock wait and releases it
// later: the Customers store opens without a restart.
func TestCustomersReopenAfterColonyLockFrees(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the colony store's 5s lock timeout")
	}
	t.Setenv(config.EnvCustomersStore, "")
	fastCustomersReopenTiming(t)
	dir := t.TempDir()
	data := filepath.Join(dir, "customers")
	graph := filepath.Join(dir, "graph")
	// The old pod: a colony-only store holding colony.db's lock.
	holder, holderStop := wireCustomersAtMode(data, graph, customers.StoreColonyOnly, nil, nil)
	if holder == nil {
		t.Fatal("colony-only store did not wire")
	}
	var once sync.Once
	release := func() { once.Do(holderStop) }
	t.Cleanup(release)

	open := func() (*customersDashboard, func(), error) {
		return openCustomersAtMode(data, graph, customers.StoreColonyOnly, nil, nil)
	}
	// The boot open: locked, and the error says so.
	svc, _, err := open()
	if svc != nil || !errors.Is(err, cstore.ErrLocked) {
		t.Fatalf("boot open over a held lock = %v, %v; want no service and store.ErrLocked", svc, err)
	}

	timer := time.AfterFunc(500*time.Millisecond, release)
	defer timer.Stop()
	svc, stop := reopenCustomersWhenUnlocked(context.Background(), nil, open, time.Minute)
	if svc == nil {
		t.Fatal("the Customers store did not open after the lock was released")
	}
	t.Cleanup(stop)
}

// Only a lock is retried; the first retry logs at Warn and repeats at Debug
// (#23450); the store attaches when an attempt succeeds.
func TestCustomersReopenRetriesOnlyLock(t *testing.T) {
	fastCustomersReopenTiming(t)
	want := &customersDashboard{}
	calls := 0
	open := func() (*customersDashboard, func(), error) {
		calls++
		if calls < 3 {
			return nil, nil, errTestLocked
		}
		return want, func() {}, nil
	}
	var logs syncBuffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	got, stop := reopenCustomersWhenUnlocked(context.Background(), logger, open, time.Minute)
	if got != want || stop == nil {
		t.Fatalf("reopen = %v, want the store opened on the third attempt", got)
	}
	if calls != 3 {
		t.Fatalf("open called %d times, want 3", calls)
	}
	if n := strings.Count(logs.String(), "colony.db locked by another process; retrying"); n != 3 {
		t.Fatalf("logged %d retries, want one per attempt (3):\n%s", n, logs.String())
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Fatalf("logged %d Warn retries, want one (repeats at Debug):\n%s", n, logs.String())
	}

	calls = 0
	other := errors.New("customers: opening colony.db: unreadable")
	open = func() (*customersDashboard, func(), error) {
		calls++
		return nil, nil, other
	}
	if got, _ := reopenCustomersWhenUnlocked(context.Background(), nil, open, time.Minute); got != nil || calls != 1 {
		t.Fatalf("a non-lock error: service %v after %d opens, want none after 1", got, calls)
	}
}

// A lock still held past the wait leaves the section off, logging one Warn
// and Debug repeats, not more (#23450).
func TestCustomersReopenGivesUpAfterWait(t *testing.T) {
	fastCustomersReopenTiming(t)
	calls := 0
	open := func() (*customersDashboard, func(), error) {
		calls++
		return nil, nil, errTestLocked
	}
	var logs syncBuffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	got, _ := reopenCustomersWhenUnlocked(context.Background(), logger, open, 200*time.Millisecond)
	if got != nil {
		t.Fatal("a lock held past the wait opened a store")
	}
	if calls < 2 {
		t.Fatalf("only %d attempts before giving up, want a repeat", calls)
	}
	if n := strings.Count(logs.String(), "colony.db locked by another process; retrying"); n != calls {
		t.Fatalf("logged %d retries for %d attempts", n, calls)
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Fatalf("logged %d Warn retries, want one (repeats at Debug):\n%s", n, logs.String())
	}
	if !strings.Contains(logs.String(), "the Customers section stays off until a restart") {
		t.Fatalf("no give-up line:\n%s", logs.String())
	}
}

// Shutdown stops the retry.
func TestCustomersReopenStopsOnCancel(t *testing.T) {
	fastCustomersReopenTiming(t)
	ctx, cancel := context.WithCancel(context.Background())
	open := func() (*customersDashboard, func(), error) {
		cancel()
		return nil, nil, errTestLocked
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if got, _ := reopenCustomersWhenUnlocked(ctx, nil, open, time.Hour); got != nil {
			t.Error("opened after cancel")
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the retry did not stop when its context ended")
	}
}

// A colony.db another process holds is transient: each retry's open must not
// log the colony-only Error, only one Info until an open succeeds; any other
// open failure stays an Error (#22858).
func TestColonyOnlyLockedOpenLoggedOnceAtInfo(t *testing.T) {
	customersColonyLockLogged.Store(false)
	t.Cleanup(func() { customersColonyLockLogged.Store(false) })
	var logs syncBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	for range 5 {
		logColonyOnlyOpenFailure(logger, errTestLocked)
	}
	out := logs.String()
	if strings.Contains(out, "level=ERROR") || strings.Contains(out, "colony-only store unavailable") {
		t.Fatalf("a locked colony.db was logged as an error:\n%s", out)
	}
	if n := strings.Count(out, "level=INFO"); n != 1 {
		t.Fatalf("logged a locked colony.db %d times, want once:\n%s", n, out)
	}

	// A successful open re-arms the Info line for the next lock.
	customersColonyLockLogged.Store(false)
	logColonyOnlyOpenFailure(logger, errTestLocked)
	if n := strings.Count(logs.String(), "level=INFO"); n != 2 {
		t.Fatalf("after a reset, %d Info lines, want 2:\n%s", n, logs.String())
	}

	var errLogs syncBuffer
	logColonyOnlyOpenFailure(slog.New(slog.NewTextHandler(&errLogs, nil)), errors.New("customers: opening colony.db: unreadable"))
	if !strings.Contains(errLogs.String(), "level=ERROR") || !strings.Contains(errLogs.String(), "colony-only store unavailable") {
		t.Fatalf("a non-lock failure was not an error:\n%s", errLogs.String())
	}
}
