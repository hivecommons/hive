package substratebroker

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"net/url"
	"testing"
	"time"
)

func certWithURIs(t *testing.T, uris ...string) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	for _, u := range uris {
		parsed, err := url.Parse(u)
		if err != nil {
			t.Fatal(err)
		}
		tpl.URIs = append(tpl.URIs, parsed)
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestCheckGatewaySVID(t *testing.T) {
	verified := func(c *x509.Certificate) *tls.ConnectionState {
		return &tls.ConnectionState{PeerCertificates: []*x509.Certificate{c}, VerifiedChains: [][]*x509.Certificate{{c}}}
	}
	good := certWithURIs(t, DefaultGatewaySPIFFEID)
	if err := CheckGatewaySVID(verified(good), DefaultGatewaySPIFFEID); err != nil {
		t.Fatalf("the gateway's SVID: %v", err)
	}
	cases := map[string]struct {
		state *tls.ConnectionState
		want  string
	}{
		"no TLS":                 {nil, DefaultGatewaySPIFFEID},
		"no client certificate":  {&tls.ConnectionState{}, DefaultGatewaySPIFFEID},
		"presented, unverified":  {&tls.ConnectionState{PeerCertificates: []*x509.Certificate{good}}, DefaultGatewaySPIFFEID},
		"another workload":       {verified(certWithURIs(t, "spiffe://cluster.local/ns/ate-system/sa/atenet-router")), DefaultGatewaySPIFFEID},
		"two URI SANs":           {verified(certWithURIs(t, DefaultGatewaySPIFFEID, "spiffe://cluster.local/ns/x/sa/y")), DefaultGatewaySPIFFEID},
		"no URI SAN":             {verified(certWithURIs(t)), DefaultGatewaySPIFFEID},
		"no expected identity":   {verified(good), ""},
		"empty verified chain":   {&tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{}}}, DefaultGatewaySPIFFEID},
		"actor-shaped workload":  {verified(certWithURIs(t, "spiffe://cluster.local/actor/hive/hive-kick-x")), DefaultGatewaySPIFFEID},
		"prefix of the expected": {verified(certWithURIs(t, DefaultGatewaySPIFFEID+"-evil")), DefaultGatewaySPIFFEID},
	}
	for name, tc := range cases {
		if err := CheckGatewaySVID(tc.state, tc.want); !errors.Is(err, ErrGatewayIdentity) {
			t.Errorf("%s: err = %v, want ErrGatewayIdentity", name, err)
		}
	}
}

func TestGatewayTLSConfigVerifiesClientsOnlyWithCAs(t *testing.T) {
	cfg := GatewayTLSConfig(tls.Certificate{}, x509.NewCertPool())
	if cfg.ClientAuth != tls.VerifyClientCertIfGiven || cfg.ClientCAs == nil {
		t.Errorf("with client CAs: ClientAuth = %v", cfg.ClientAuth)
	}
	if cfg.MinVersion < tls.VersionTLS12 {
		t.Errorf("MinVersion = %x", cfg.MinVersion)
	}
	if cfg := GatewayTLSConfig(tls.Certificate{}, nil); cfg.ClientAuth != tls.NoClientCert {
		t.Errorf("without client CAs: ClientAuth = %v", cfg.ClientAuth)
	}
}
