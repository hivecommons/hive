package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/sandbox/substratebroker"
	"github.com/hivecommons/hive/pkg/config"
)

// writeBrokerTLS writes a self-signed certificate and key for host and
// returns their paths; the certificate doubles as a CA bundle.
func writeBrokerTLS(t *testing.T, host string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func brokerBootConfig(b *config.SandboxSubstrateBrokerConfig) *config.Config {
	// A hive_id by default, so each refusal case below is refused for its
	// own reason and not for a missing audience.
	cfg := &config.Config{HiveID: "hive-a"}
	cfg.AgentSandbox.Substrate = &config.SandboxSubstrateConfig{Atespace: "hive", Broker: b}
	return cfg
}

func TestSubstrateBrokerConfigDefaultsAndRefusals(t *testing.T) {
	if _, ok, err := substrateBrokerConfig(&config.Config{}); ok || err != nil {
		t.Fatalf("no block: ok %v err %v", ok, err)
	}
	if _, ok, _ := substrateBrokerConfig(brokerBootConfig(&config.SandboxSubstrateBrokerConfig{Enabled: true})); ok {
		t.Fatal("a block without a host configured a broker")
	}
	noID := brokerBootConfig(&config.SandboxSubstrateBrokerConfig{Host: "b.test", TLSCertFile: "c", TLSKeyFile: "k"})
	noID.HiveID = ""
	if _, ok, err := substrateBrokerConfig(noID); !ok || err == nil {
		t.Fatal("no hive_id and no audience: the default audience would not be unique to this hive")
	}
	explicit := brokerBootConfig(&config.SandboxSubstrateBrokerConfig{Host: "b.test", TLSCertFile: "c", TLSKeyFile: "k", Audience: "https://b.test/aud"})
	if s, _, err := substrateBrokerConfig(explicit); err != nil || s.audience != "https://b.test/aud" {
		t.Fatalf("explicit audience: %q %v", s.audience, err)
	}
	cfg := brokerBootConfig(&config.SandboxSubstrateBrokerConfig{Host: "Broker.Example.Test", TLSCertFile: "c", TLSKeyFile: "k"})
	cfg.HiveID = "hive-a"
	s, ok, err := substrateBrokerConfig(cfg)
	if !ok || err != nil {
		t.Fatalf("ok %v err %v", ok, err)
	}
	if s.audience != "https://broker.example.test/substrate-broker/hive-a" || s.issuer != substrateBrokerDefaultIssuer ||
		s.port != substrateBrokerDefaultPort || s.lifetime != substrateBrokerDefaultLifetime*time.Second ||
		s.gatewayID != substratebroker.DefaultGatewaySPIFFEID || s.requireGateway || s.issuerCAFile == "" {
		t.Errorf("defaults: %+v", s)
	}
	for name, b := range map[string]*config.SandboxSubstrateBrokerConfig{
		"host with a path":        {Host: "broker.example.test/x", TLSCertFile: "c", TLSKeyFile: "k"},
		"host with a port":        {Host: "broker.example.test:8443", TLSCertFile: "c", TLSKeyFile: "k"},
		"no TLS":                  {Host: "broker.example.test"},
		"lifetime too short":      {Host: "b.test", TLSCertFile: "c", TLSKeyFile: "k", TokenLifetimeS: 60},
		"lifetime too long":       {Host: "b.test", TLSCertFile: "c", TLSKeyFile: "k", TokenLifetimeS: 7200},
		"gateway check, no CA":    {Host: "b.test", TLSCertFile: "c", TLSKeyFile: "k", RequireGatewaySVID: true},
		"port out of range":       {Host: "b.test", TLSCertFile: "c", TLSKeyFile: "k", Port: 70000},
		"wildcard host":           {Host: "*.b.test", TLSCertFile: "c", TLSKeyFile: "k"},
		"userinfo-shaped host":    {Host: "u@b.test", TLSCertFile: "c", TLSKeyFile: "k"},
		"trailing dot":            {Host: "b.test.", TLSCertFile: "c", TLSKeyFile: "k"},
		"IP host":                 {Host: "10.0.0.5", TLSCertFile: "c", TLSKeyFile: "k"},
		"GitHub host":             {Host: "github.com", TLSCertFile: "c", TLSKeyFile: "k"},
		"negative token lifetime": {Host: "b.test", TLSCertFile: "c", TLSKeyFile: "k", TokenLifetimeS: -1},
	} {
		if _, ok, err := substrateBrokerConfig(brokerBootConfig(b)); !ok || err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Without the issuer's ClusterTrustBundle (a cluster that does not serve
// the API projects none) the broker does not start, and kicks run phase 2.
func TestWireSubstrateBrokerFailsClosed(t *testing.T) {
	t.Cleanup(func() { substratebroker.SetInstall(nil) })
	substratebroker.SetInstall(nil)
	certPath, keyPath := writeBrokerTLS(t, "broker.example.test")
	missing := filepath.Join(t.TempDir(), "absent-ca.crt")
	cfg := brokerBootConfig(&config.SandboxSubstrateBrokerConfig{
		Host: "broker.example.test", TLSCertFile: certPath, TLSKeyFile: keyPath, IssuerCAFile: missing, Listen: "127.0.0.1:0",
	})
	cfg.HiveID = "hive-a"
	// Everything else is valid, so only the trust bundle can stop it.
	if _, ok, err := substrateBrokerConfig(cfg); !ok || err != nil {
		t.Fatalf("config: ok %v err %v", ok, err)
	}
	b := &boot{cfg: cfg, logger: quietLogger()}
	b.wireSubstrateBroker()
	if substratebroker.CurrentInstall() != nil {
		t.Fatal("the broker started without the issuer's trust bundle")
	}
	notPEM := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(notPEM, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.cfg.AgentSandbox.Substrate.Broker.IssuerCAFile = notPEM
	b.wireSubstrateBroker()
	if substratebroker.CurrentInstall() != nil {
		t.Fatal("the broker started with an empty trust bundle")
	}
}

func TestWireSubstrateBrokerStarts(t *testing.T) {
	t.Cleanup(func() { substratebroker.SetInstall(nil) })
	certPath, keyPath := writeBrokerTLS(t, "broker.example.test")
	cfg := brokerBootConfig(&config.SandboxSubstrateBrokerConfig{
		Host: "broker.example.test", TLSCertFile: certPath, TLSKeyFile: keyPath, IssuerCAFile: certPath, Listen: "127.0.0.1:0",
	})
	cfg.HiveID = "hive-a"
	// Substrate's longest lifetime must still start the broker: the
	// verifier's slack is capped at its ceiling.
	cfg.AgentSandbox.Substrate.Broker.TokenLifetimeS = substrateBrokerMaxLifetime
	b := &boot{cfg: cfg, logger: quietLogger()}
	b.wireSubstrateBroker()
	in := substratebroker.CurrentInstall()
	if in == nil || in.Registry == nil {
		t.Fatal("the broker did not start")
	}
	if in.Host != "broker.example.test" || !strings.HasSuffix(in.Audience, "/hive-a") || len(in.Atespaces) != 1 || in.Atespaces[0] != "hive" {
		t.Errorf("install = %+v", in)
	}
}

// A renewed certificate is served on the next handshake without a restart.
func TestBrokerCertReloaderPicksUpRenewal(t *testing.T) {
	certPath, keyPath := writeBrokerTLS(t, "broker.example.test")
	r := &brokerCertReloader{certFile: certPath, keyFile: keyPath}
	first, err := r.load()
	if err != nil {
		t.Fatal(err)
	}
	newCert, newKey := writeBrokerTLS(t, "broker.example.test")
	for src, dst := range map[string]string{newCert: certPath, newKey: keyPath} {
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			t.Fatal(err)
		}
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(dst, later, later); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.get(nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Certificate[0]) == string(first.Certificate[0]) {
		t.Error("the renewed certificate was not picked up")
	}
	if err := os.WriteFile(certPath, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Hour)
	_ = os.Chtimes(certPath, later, later)
	if kept, err := r.get(nil); err != nil || string(kept.Certificate[0]) != string(got.Certificate[0]) {
		t.Errorf("a broken renewal did not keep the last good certificate: %v", err)
	}
}
