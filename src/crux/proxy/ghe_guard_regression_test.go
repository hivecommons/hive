package proxy

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

const gheGuardTestHost = "ghe.guard-regression.example"

// Exercise the actual guard relay with a GHE Host, not github.com. In
// particular, the lookup must use the enterprise API and the caller's token.
func TestGHEGuardRefusesPersonPR(t *testing.T) {
	RegisterGitHubHost(gheGuardTestHost)
	t.Cleanup(func() { unregisterGitHubHost(gheGuardTestHost) })
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	p := newTestProxy()
	var lookups []string
	p.referenceLookup = func(u, token string) ([]byte, error) {
		if token != "lane-own-token" {
			return nil, fmt.Errorf("lookup token = %q", token)
		}
		lookups = append(lookups, u)
		if strings.Contains(u, "/pulls?") {
			return []byte(personPRJSON), nil
		}
		return []byte(personPRRepoJSON), nil
	}
	client, upstream, done := gheGuardRelay(t, p)
	body := laneCommitPush(t)
	go func() {
		_, _ = fmt.Fprintf(client, "POST /o/r.git/git-receive-pack HTTP/1.1\r\nHost: %s\r\nAuthorization: Basic eC1hY2Nlc3MtdG9rZW46bGFuZS1vd24tdG9rZW4=\r\nContent-Length: %d\r\n\r\n%s", gheGuardTestHost, len(body), body)
	}()
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatal(err)
	}
	response, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !bytes.Contains(response, []byte("#42")) {
		t.Fatalf("push response = %d %q, want refusal naming PR #42", resp.StatusCode, response)
	}
	<-done
	_ = upstream.SetReadDeadline(time.Now().Add(laneRelayTestTimeout))
	if b, _ := io.ReadAll(upstream); len(b) != 0 {
		t.Fatalf("refused push reached upstream: %q", b)
	}
	if len(lookups) < 2 {
		t.Fatalf("enterprise lookups = %v", lookups)
	}
	for _, u := range lookups {
		if !strings.HasPrefix(u, "https://"+gheGuardTestHost+"/api/v3/") {
			t.Errorf("lookup escaped the enterprise host: %q", u)
		}
	}
}

func gheGuardRelay(t *testing.T, p *GitHubProxy) (net.Conn, net.Conn, <-chan struct{}) {
	t.Helper()
	client, proxyClient := net.Pipe()
	upstream, proxyUpstream := net.Pipe()
	_ = client.SetDeadline(time.Now().Add(laneRelayTestTimeout))
	_ = upstream.SetDeadline(time.Now().Add(laneRelayTestTimeout))
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer proxyClient.Close()
		defer proxyUpstream.Close()
		p.relayLanePushGuarded(proxyClient, proxyUpstream, gheGuardTestHost, "scanner")
	}()
	t.Cleanup(func() { _ = client.Close(); _ = upstream.Close(); <-done })
	return client, upstream, done
}

func TestGHEGuardPassesFetchAPIAndLFS(t *testing.T) {
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/o/r.git/info/refs?service=git-upload-pack", ""},
		{"POST", "/o/r.git/git-upload-pack", "fetch body"},
		{"GET", "/api/v3/repos/o/r", ""},
		{"POST", "/o/r.git/info/lfs/objects/batch", `{"operation":"download"}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			p := newTestProxy()
			p.referenceLookup = func(u, token string) ([]byte, error) {
				return nil, fmt.Errorf("unexpected lookup %s", u)
			}
			client, upstream, _ := gheGuardRelay(t, p)
			go func() {
				_, _ = fmt.Fprintf(client, "%s %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer original-token\r\nX-Test: preserved\r\nContent-Length: %d\r\n\r\n%s", tc.method, tc.path, gheGuardTestHost, len(tc.body), tc.body)
			}()
			req, err := http.ReadRequest(bufio.NewReader(upstream))
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			if req.Method != tc.method || req.URL.RequestURI() != tc.path || req.Host != gheGuardTestHost || req.Header.Get("Authorization") != "Bearer original-token" || req.Header.Get("X-Test") != "preserved" || string(body) != tc.body {
				t.Fatalf("forwarded request = %s %s host=%s headers=%v body=%q", req.Method, req.URL.RequestURI(), req.Host, req.Header, body)
			}
			go func() {
				_, _ = io.WriteString(upstream, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
				_ = upstream.Close()
			}()
			resp, err := http.ReadResponse(bufio.NewReader(client), nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusOK || string(response) != "ok" {
				t.Fatalf("response = %v %q, %v", resp.Status, response, err)
			}
			_ = resp.Body.Close()
		})
	}
}
