package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/upstreamproxy"
)

func gheTestCertificate(t *testing.T, name string) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// A real TLS server behind a local CONNECT proxy lets boot validate a private
// CA and the requested hostname without relying on DNS or external services.
func TestGHEBootTrustAndFallback(t *testing.T) {
	t.Setenv("HIVE_PROXY_GHE_HOSTS", "")
	t.Setenv("HIVE_PROXY_LANE_GITHUB_TUNNEL", "")
	RegisterGitHubHost(gheGuardTestHost)
	t.Cleanup(func() { unregisterGitHubHost(gheGuardTestHost) })
	cert, ca := gheTestCertificate(t, gheGuardTestHost)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	defer server.Close()
	var connects atomic.Int32
	chain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != gheGuardTestHost+":443" {
			http.Error(w, "unexpected target", http.StatusBadRequest)
			return
		}
		connects.Add(1)
		up, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { _, _ = io.Copy(up, client); _ = up.Close() }()
		_, _ = io.Copy(client, up)
		_ = client.Close()
	}))
	defer chain.Close()
	sel, err := upstreamproxy.New(chain.URL, nil, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeCA := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	valid := writeCA("valid.pem", ca)
	_, otherCA := gheTestCertificate(t, gheGuardTestHost)
	wrong := writeCA("wrong.pem", otherCA)
	invalid := writeCA("invalid.pem", []byte("not a certificate"))
	for _, tc := range []struct {
		name, path string
		want       bool
	}{
		{"valid private CA", valid, true},
		{"missing bundle", "", false},
		{"unreadable bundle", filepath.Join(dir, "missing.pem"), false},
		{"invalid PEM", invalid, false},
		{"untrusted server", wrong, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundles := map[string]string{"unregistered.guard-regression.example": valid}
			if tc.path != "" {
				bundles[gheGuardTestHost] = tc.path
			}
			data, err := json.Marshal(bundles)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HIVE_PROXY_GHE_CA_BUNDLES", string(data))
			p := newTestProxy()
			p.SetUpstreamProxy(sel)
			before := connects.Load()
			p.checkGHEHosts()
			if got := p.lanePushGuardOnly(gheGuardTestHost, "scanner"); got != tc.want {
				t.Fatalf("guard enabled = %v, want %v", got, tc.want)
			}
			if p.lanePushGuardOnly("unregistered.guard-regression.example", "scanner") {
				t.Fatal("a bundle enabled an unregistered host")
			}
			if tc.want && connects.Load() == before {
				t.Fatal("guard enabled without a TLS boot check")
			}
			if tc.want {
				if verdict, reason := p.innerSNIRoute("192.0.2.1", gheGuardTestHost, "scanner"); verdict != innerSNIIntercept {
					t.Fatalf("enterprise SNI route = %v (%s), want interception", verdict, reason)
				}
				h := newSNIConnectHarness(t, p, gheGuardTestHost+":443", "scanner")
				_ = h.handshake(t, p, gheGuardTestHost)
				_ = h.client.Close()
				_ = h.tunnelFar.Close()
				_ = h.githubFar.Close()
				<-h.done
				p.laneGitHubTunnel = true
				if p.lanePushGuardOnly(gheGuardTestHost, "scanner") {
					t.Fatal("rollback did not restore tunnel")
				}
			}
		})
	}
}
