package proxy

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/auditchain"
)

// receiveEgress blocks until the audit sink has been handed one record.
func receiveEgress(t *testing.T, ch <-chan TunnelEgressRecord) TunnelEgressRecord {
	t.Helper()
	select {
	case rec := <-ch:
		return rec
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a tunnel egress audit row")
		return TunnelEgressRecord{}
	}
}

// echoTunnel starts a loopback echo server and drives one CONNECT tunnel
// through p.tunnelDirect, returning the CONNECT status line and the bytes
// echoed back. The client is closed at the end so the relay finishes and the
// post-connection audit row is emitted.
func echoTunnel(t *testing.T, p *GitHubProxy, payload string) (string, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.Copy(conn, conn)
	}()

	clientConn, proxyClient := net.Pipe()
	defer func() { _ = clientConn.Close() }()

	req, _ := http.NewRequest(http.MethodConnect, "http://"+ln.Addr().String(), nil)
	req.Host = ln.Addr().String()

	done := make(chan struct{})
	go func() {
		p.tunnelDirect(proxyClient, req)
		close(done)
	}()

	_ = clientConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReader(clientConn)
	status, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read CONNECT headers: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}

	if _, err := clientConn.Write([]byte(payload)); err != nil {
		t.Fatalf("write payload: %v", err)
	}
	echoed := make([]byte, len(payload))
	if _, err := io.ReadFull(reader, echoed); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	_ = clientConn.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("tunnel handler did not finish after the client closed")
	}
	return status, string(echoed)
}

// TestPermittedConnectUnaffectedByAudit is the operator's hard constraint: a
// CONNECT that is allowed today succeeds identically with the audit on and
// with a sink that fails. The sink failing must not fail, delay or alter the
// connection.
func TestPermittedConnectUnaffectedByAudit(t *testing.T) {
	const payload = "echo test"

	cases := map[string]func(*GitHubProxy){
		"audit off": func(*GitHubProxy) {},
		"failing sink": func(p *GitHubProxy) {
			p.SetTunnelEgressAuditFunc(func(TunnelEgressRecord) error {
				return errors.New("injected audit write failure")
			})
		},
		"panicking sink": func(p *GitHubProxy) {
			p.SetTunnelEgressAuditFunc(func(TunnelEgressRecord) error {
				panic("injected audit panic")
			})
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			p := newTestProxy()
			p.allowPrivateForward = true
			setup(p)

			status, echoed := echoTunnel(t, p, payload)
			if !strings.Contains(status, "200") {
				t.Fatalf("CONNECT status = %q, want 200", status)
			}
			if echoed != payload {
				t.Fatalf("echo = %q, want %q", echoed, payload)
			}
		})
	}
}

// TestTunnelDirectEmitsOneEgressRow pins the recorded metadata and the byte
// counts for a known payload.
func TestTunnelDirectEmitsOneEgressRow(t *testing.T) {
	p := newTestProxy()
	p.allowPrivateForward = true
	ch := make(chan TunnelEgressRecord, 4)
	p.SetTunnelEgressAuditFunc(func(rec TunnelEgressRecord) error {
		ch <- rec
		return nil
	})

	const payload = "echo test"
	_, echoed := echoTunnel(t, p, payload)
	if echoed != payload {
		t.Fatalf("echo = %q, want %q", echoed, payload)
	}

	rec := receiveEgress(t, ch)
	if rec.Kind != TunnelEgressKindConnect {
		t.Errorf("kind = %q, want %q", rec.Kind, TunnelEgressKindConnect)
	}
	if rec.Outcome != TunnelEgressOutcomeAllowed {
		t.Errorf("outcome = %q, want %q", rec.Outcome, TunnelEgressOutcomeAllowed)
	}
	if rec.Host != "127.0.0.1" {
		t.Errorf("host = %q, want 127.0.0.1", rec.Host)
	}
	if rec.Port == 0 {
		t.Error("port not recorded")
	}
	if rec.ResolvedIP != "127.0.0.1" {
		t.Errorf("resolved_ip = %q, want 127.0.0.1", rec.ResolvedIP)
	}
	if rec.BytesUp != int64(len(payload)) || rec.BytesDown != int64(len(payload)) {
		t.Errorf("bytes up/down = %d/%d, want %d/%d", rec.BytesUp, rec.BytesDown, len(payload), len(payload))
	}
	if rec.Start.IsZero() || rec.End.Before(rec.Start) {
		t.Errorf("timestamps start=%v end=%v", rec.Start, rec.End)
	}
	select {
	case extra := <-ch:
		t.Fatalf("want one row per tunnel, got an extra row: %+v", extra)
	default:
	}
}

// TestRefusedConnectEmitsRow records the destination of a CONNECT the
// destination guard refuses, with no bytes transferred.
func TestRefusedConnectEmitsRow(t *testing.T) {
	p := newTestProxy() // allowPrivateForward stays false: loopback is refused
	ch := make(chan TunnelEgressRecord, 4)
	p.SetTunnelEgressAuditFunc(func(rec TunnelEgressRecord) error {
		ch <- rec
		return nil
	})

	clientConn, proxyClient := net.Pipe()
	defer func() { _ = clientConn.Close() }()
	req, _ := http.NewRequest(http.MethodConnect, "http://127.0.0.1:9", nil)
	req.Host = "127.0.0.1:9"
	go p.tunnelDirect(proxyClient, req)

	_ = clientConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp := make([]byte, 4096)
	n, _ := clientConn.Read(resp)
	if !strings.Contains(string(resp[:n]), "403") {
		t.Fatalf("response = %q, want 403", string(resp[:n]))
	}

	rec := receiveEgress(t, ch)
	if rec.Kind != TunnelEgressKindConnect || rec.Outcome != TunnelEgressOutcomeRefused {
		t.Errorf("kind/outcome = %q/%q, want connect/refused", rec.Kind, rec.Outcome)
	}
	if rec.Host != "127.0.0.1" || rec.Port != 9 {
		t.Errorf("host:port = %s:%d, want 127.0.0.1:9", rec.Host, rec.Port)
	}
	if rec.ResolvedIP != "127.0.0.1" {
		t.Errorf("resolved_ip = %q, want 127.0.0.1", rec.ResolvedIP)
	}
	if rec.BytesUp != 0 || rec.BytesDown != 0 {
		t.Errorf("bytes = %d/%d, want 0/0 for a refused connection", rec.BytesUp, rec.BytesDown)
	}
}

// TestPlainForwardEmitsOneEgressRow covers the plain-HTTP forward path.
func TestPlainForwardEmitsOneEgressRow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	p := newTestProxy()
	p.allowPrivateForward = true
	ch := make(chan TunnelEgressRecord, 4)
	p.SetTunnelEgressAuditFunc(func(rec TunnelEgressRecord) error {
		ch <- rec
		return nil
	})

	const payload = "hello"
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/echo?token=secret", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp := plainForwardRoundTrip(t, p, req)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != payload {
		t.Fatalf("forward = %d %q, want 200 %q", resp.StatusCode, body, payload)
	}

	rec := receiveEgress(t, ch)
	if rec.Kind != TunnelEgressKindPlainHTTP {
		t.Errorf("kind = %q, want %q", rec.Kind, TunnelEgressKindPlainHTTP)
	}
	if rec.Outcome != TunnelEgressOutcomeAllowed {
		t.Errorf("outcome = %q, want %q", rec.Outcome, TunnelEgressOutcomeAllowed)
	}
	if rec.Host != "127.0.0.1" {
		t.Errorf("host = %q, want 127.0.0.1", rec.Host)
	}
	if rec.ResolvedIP != "127.0.0.1" {
		t.Errorf("resolved_ip = %q, want 127.0.0.1", rec.ResolvedIP)
	}
	if rec.BytesUp != int64(len(payload)) || rec.BytesDown != int64(len(payload)) {
		t.Errorf("bytes up/down = %d/%d, want %d/%d", rec.BytesUp, rec.BytesDown, len(payload), len(payload))
	}
	// The record must not leak the URL or its query string.
	if strings.Contains(rec.Detail(), "token=secret") || strings.Contains(rec.Detail(), "?") || strings.Contains(rec.Detail(), "/echo") {
		t.Errorf("detail leaked URL material: %q", rec.Detail())
	}
}

// TestInspectedConnectEmitsNoEgressRow: the tunnel audit is for the tunnel
// paths only. A CONNECT to a host the proxy inspects (api.github.com) must not
// produce a row.
func TestInspectedConnectEmitsNoEgressRow(t *testing.T) {
	p := newTestProxy()
	ch := make(chan TunnelEgressRecord, 1)
	p.SetTunnelEgressAuditFunc(func(rec TunnelEgressRecord) error {
		ch <- rec
		return nil
	})

	clientConn, proxyClient := net.Pipe()
	_ = clientConn.Close() // the 200 write fails and the handler returns
	req, _ := http.NewRequest(http.MethodConnect, "https://api.github.com:443", nil)
	req.Host = "api.github.com:443"
	p.handleConnectDirect(proxyClient, req)

	select {
	case rec := <-ch:
		t.Fatalf("inspected CONNECT produced a tunnel egress row: %+v", rec)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestTunnelEgressRowsVerifyWithChain proves the row the production sink
// writes is accepted by the existing hash-chain verifier.
func TestTunnelEgressRowsVerifyWithChain(t *testing.T) {
	rec := TunnelEgressRecord{
		Agent:      "coder",
		Kind:       TunnelEgressKindConnect,
		Host:       "example.com",
		Port:       443,
		ResolvedIP: "93.184.216.34",
		BytesUp:    10,
		BytesDown:  20,
		Start:      time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
		End:        time.Date(2026, 12, 2, 10, 0, 1, 0, time.UTC),
		Outcome:    TunnelEgressOutcomeAllowed,
	}
	row, err := json.Marshal(map[string]any{
		"ts":     rec.Start.UTC().Format(time.RFC3339),
		"user":   "system",
		"action": AuditActionProxyTunnelEgress,
		"detail": rec.Detail(),
		"agent":  rec.Agent,
	})
	if err != nil {
		t.Fatalf("marshal row: %v", err)
	}
	sealed, _, err := auditchain.Seal(row, auditchain.Link{})
	if err != nil {
		t.Fatalf("seal row: %v", err)
	}
	report := auditchain.VerifyLines("audit.jsonl", sealed)
	if !report.OK() || report.Chained != 1 {
		t.Fatalf("chain did not verify the egress row: %+v", report)
	}
}
