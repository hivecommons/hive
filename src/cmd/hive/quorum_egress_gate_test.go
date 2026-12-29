package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/proxy"
)

func withQuorumEgressTiming(t *testing.T, wait, poll time.Duration) {
	t.Helper()
	prevWait, prevPoll := quorumEgressWait, quorumEgressPoll
	quorumEgressWait, quorumEgressPoll = wait, poll
	t.Cleanup(func() { quorumEgressWait, quorumEgressPoll = prevWait, prevPoll })
}

// closedLoopbackAddr is a loopback address nothing listens on.
func closedLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// TestQuorumEgressWaitsForProxy is #27834: the child must not start while the
// port its :443 traffic is redirected to refuses connections.
func TestQuorumEgressWaitsForProxy(t *testing.T) {
	withQuorumEgressTiming(t, time.Minute, time.Millisecond)
	addr := closedLoopbackAddr(t)
	done := make(chan error, 1)
	go func() { done <- waitForQuorumEgress(addr, nil)(context.Background()) }()
	select {
	case err := <-done:
		t.Fatalf("returned (%v) before the proxy was listening", err)
	case <-time.After(50 * time.Millisecond):
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting although the proxy is listening")
	}
}

func TestQuorumEgressWaitIsBounded(t *testing.T) {
	withQuorumEgressTiming(t, 5*time.Millisecond, time.Millisecond)
	var logs bytes.Buffer
	if err := waitForQuorumEgress(closedLoopbackAddr(t), slog.New(slog.NewTextHandler(&logs, nil)))(context.Background()); err != nil {
		t.Fatalf("a proxy that never comes up must not keep quorum from starting: %v", err)
	}
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("the give-up is not logged as an error: %q", logs.String())
	}
}

func TestQuorumEgressWaitEndsWithContext(t *testing.T) {
	withQuorumEgressTiming(t, time.Minute, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := waitForQuorumEgress(closedLoopbackAddr(t), nil)(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context's", err)
	}
}

// TestQuorumEgressProxyAddr pins the address the gate waits on to the proxy's
// listener and the entrypoint's redirect target, and pins that the redirect
// exempts only root and the proxy uid: the Quorum user stays behind the proxy.
func TestQuorumEgressProxyAddr(t *testing.T) {
	p, err := proxy.NewGitHubProxyEphemeral(slog.New(slog.DiscardHandler), "acme", []string{"widgets"})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.ListenAddr(); got != quorumEgressProxyAddr {
		t.Errorf("the proxy listens on %s, the gate waits on %s", got, quorumEgressProxyAddr)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "entrypoint.sh"))
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(quorumEgressProxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*PROXY_PORT=` + port + `$`).Match(raw) {
		t.Errorf("entrypoint.sh does not redirect to port %s", port)
	}
	exempt := regexp.MustCompile(`-A HIVE_PROXY6? -m owner --uid-owner (\S+) -j RETURN`).FindAllStringSubmatch(string(raw), -1)
	if len(exempt) == 0 {
		t.Fatal("the uid exemptions moved in entrypoint.sh; update this test")
	}
	for _, m := range exempt {
		if m[1] != "0" && m[1] != `"$PROXY_UID"` {
			t.Errorf("entrypoint.sh exempts uid %s from the forced egress; only root and the proxy uid may be", m[1])
		}
	}
}
