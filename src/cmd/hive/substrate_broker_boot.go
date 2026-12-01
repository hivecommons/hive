package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
	"github.com/hivecommons/hive/crux/sandbox/substratebroker"
	"github.com/hivecommons/hive/pkg/config"
)

// Substrate phase 3 (ADR-0026, hivecommons/hive#17933): hive's broker
// listener. It starts only when the global agent_sandbox.substrate.broker
// block names a host, and agents still opt in one by one. Any failure here
// is logged and leaves every Substrate kick on phase 2 (credential-free
// actor, hive pushes after the kick); it never stops boot.

const (
	substrateBrokerDefaultListen   = ":8479"
	substrateBrokerDefaultPort     = 443
	substrateBrokerDefaultIssuer   = "https://idp.ate-system.svc"
	substrateBrokerDefaultLifetime = 600
	substrateBrokerMinLifetime     = 300
	substrateBrokerMaxLifetime     = 3600
	substrateBrokerAudiencePath    = "/substrate-broker"
	substrateBrokerHeaderTimeout   = 10 * time.Second
	substrateBrokerIdleTimeout     = 2 * time.Minute
	// substrateBrokerLifetimeSlack lets the verifier accept the lifetime hive
	// asked for when the issuer's iat and exp are rounded.
	substrateBrokerLifetimeSlack = time.Minute
)

// substrateBrokerSettings is the validated global broker block.
type substrateBrokerSettings struct {
	host, listen, issuer, issuerCAFile, audience, atespace string
	certFile, keyFile, gatewayCAFile, gatewayID            string
	port                                                   int
	lifetime                                               time.Duration
	requireGateway                                         bool
	maxBundle                                              int64
}

// substrateBrokerConfig validates the global block and fills defaults. ok is
// false when no broker is configured at all.
func substrateBrokerConfig(cfg *config.Config) (s substrateBrokerSettings, ok bool, err error) {
	sub := cfg.AgentSandbox.Substrate
	if sub == nil || sub.Broker == nil || strings.TrimSpace(sub.Broker.Host) == "" {
		return s, false, nil
	}
	b := sub.Broker
	s = substrateBrokerSettings{
		host: strings.ToLower(strings.TrimSpace(b.Host)), listen: b.Listen, issuer: b.Issuer, issuerCAFile: b.IssuerCAFile,
		audience: b.Audience, atespace: strings.TrimSpace(sub.Atespace), certFile: b.TLSCertFile, keyFile: b.TLSKeyFile,
		gatewayCAFile: b.GatewayClientCAFile, gatewayID: b.GatewaySPIFFEID, port: b.Port,
		lifetime: time.Duration(b.TokenLifetimeS) * time.Second, requireGateway: b.RequireGatewaySVID, maxBundle: b.MaxBundleBytes,
	}
	if err := sandbox.ValidateBrokerHost(s.host); err != nil {
		return s, true, fmt.Errorf("broker.host: %w", err)
	}
	if s.listen == "" {
		s.listen = substrateBrokerDefaultListen
	}
	if s.port == 0 {
		s.port = substrateBrokerDefaultPort
	}
	if s.port < 0 || s.port > 65535 {
		return s, true, fmt.Errorf("broker.port %d is out of range", s.port)
	}
	if s.issuer == "" {
		s.issuer = substrateBrokerDefaultIssuer
	}
	if s.issuerCAFile == "" {
		s.issuerCAFile = sub.CAFile
	}
	if s.issuerCAFile == "" {
		s.issuerCAFile = sandbox.SubstrateDefaultCAFile
	}
	if s.atespace == "" {
		s.atespace = sandbox.SubstrateDefaultAtespace
	}
	if s.audience == "" {
		// The default must be unique to this hive: without a hive_id two
		// hives sharing a broker host would accept each other's tokens.
		id := strings.TrimSpace(cfg.HiveID)
		if id == "" {
			return s, true, errors.New("set broker.audience, or hive_id, so the broker's audience is unique to this hive")
		}
		s.audience = "https://" + s.host + substrateBrokerAudiencePath + "/" + id
	}
	if s.lifetime == 0 {
		s.lifetime = substrateBrokerDefaultLifetime * time.Second
	}
	if s.lifetime < substrateBrokerMinLifetime*time.Second || s.lifetime > substrateBrokerMaxLifetime*time.Second {
		return s, true, fmt.Errorf("broker.token_lifetime_s must be %d to %d (Substrate's range)", substrateBrokerMinLifetime, substrateBrokerMaxLifetime)
	}
	if s.certFile == "" || s.keyFile == "" {
		return s, true, errors.New("broker.tls_cert_file and broker.tls_key_file are required: the broker serves TLS only")
	}
	if s.gatewayID == "" {
		s.gatewayID = substratebroker.DefaultGatewaySPIFFEID
	}
	if s.requireGateway && s.gatewayCAFile == "" {
		return s, true, errors.New("broker.require_gateway_svid needs broker.gateway_client_ca_file")
	}
	return s, true, nil
}

func readCertPool(path string) (*x509.CertPool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("%s holds no PEM certificate", path)
	}
	return pool, nil
}

// wireSubstrateBroker starts the phase-3 broker listener and publishes it to
// the agent runtime (substratebroker.SetInstall).
func (b *boot) wireSubstrateBroker() {
	s, ok, err := substrateBrokerConfig(b.cfg)
	if !ok {
		return
	}
	fail := func(err error) {
		b.logger.Error("substrate broker not started; opted-in agents run phase 2", "error", err.Error())
	}
	if err != nil {
		fail(err)
		return
	}
	// The issuer's trust bundle is the servicedns ClusterTrustBundle
	// projection. A cluster that does not serve the ClusterTrustBundle API
	// has none, and the broker does not start (fail closed).
	issuerCAs, err := readCertPool(s.issuerCAFile)
	if err != nil {
		fail(fmt.Errorf("issuer trust bundle: %w", err))
		return
	}
	verifier, err := substratebroker.NewVerifier(substratebroker.VerifierOptions{
		Issuer:      s.issuer,
		Audience:    s.audience,
		Atespaces:   []string{s.atespace},
		RootCAs:     issuerCAs,
		MaxLifetime: min(s.lifetime+substrateBrokerLifetimeSlack, substratebroker.MaxLifetimeCeiling),
	})
	if err != nil {
		fail(err)
		return
	}
	certs := &brokerCertReloader{certFile: s.certFile, keyFile: s.keyFile}
	cert, err := certs.load()
	if err != nil {
		fail(fmt.Errorf("serving certificate: %w", err))
		return
	}
	var clientCAs *x509.CertPool
	if s.gatewayCAFile != "" {
		if clientCAs, err = readCertPool(s.gatewayCAFile); err != nil {
			fail(fmt.Errorf("gateway client CA: %w", err))
			return
		}
	}
	registry := &substratebroker.Registry{}
	handler, err := substratebroker.NewHandler(substratebroker.HandlerOptions{
		Verifier:           verifier,
		Registry:           registry,
		RequireGatewaySVID: s.requireGateway,
		GatewaySPIFFEID:    s.gatewayID,
		MaxBundleBytes:     s.maxBundle,
		Logger:             b.logger,
	})
	if err != nil {
		fail(err)
		return
	}
	ln, err := net.Listen("tcp", s.listen)
	if err != nil {
		fail(fmt.Errorf("listen %s: %w", s.listen, err))
		return
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: substrateBrokerHeaderTimeout,
		// A body read is bounded per request by the handler's write
		// timeout; a header that never finishes is cut here.
		IdleTimeout: substrateBrokerIdleTimeout,
	}
	tlsCfg := substratebroker.GatewayTLSConfig(cert, clientCAs)
	// A renewed certificate (cert-manager rewrites the mounted Secret) is
	// picked up on the next handshake, without a restart.
	tlsCfg.Certificates = nil
	tlsCfg.GetCertificate = certs.get
	tlsLn := tls.NewListener(ln, tlsCfg)
	// Published before Serve starts, so a Serve that fails at once always
	// withdraws it afterwards.
	substratebroker.SetInstall(&substratebroker.Install{
		Registry:      registry,
		Host:          s.host,
		Port:          s.port,
		Audience:      s.audience,
		TokenLifetime: s.lifetime,
		Atespaces:     []string{s.atespace},
	})
	go func() {
		// Serve only returns when the listener fails, always with an error.
		b.logger.Error("substrate broker stopped", "error", srv.Serve(tlsLn).Error())
		substratebroker.SetInstall(nil)
	}()
	b.logger.Info("substrate broker enabled (TLS): opted-in Substrate actors may push and open PRs through hive during the run",
		"listen", s.listen, "host", s.host, "issuer", s.issuer, "audience", s.audience, "gateway_svid_required", s.requireGateway)
}

// brokerCertReloader serves the broker's certificate, reloading it when the
// files change. A reload that fails keeps the last good certificate.
type brokerCertReloader struct {
	certFile, keyFile string

	mu      sync.Mutex
	cert    *tls.Certificate
	modTime time.Time
}

func (r *brokerCertReloader) stamp() time.Time {
	var latest time.Time
	for _, p := range []string{r.certFile, r.keyFile} {
		if fi, err := os.Stat(p); err == nil && fi.ModTime().After(latest) {
			latest = fi.ModTime()
		}
	}
	return latest
}

func (r *brokerCertReloader) load() (tls.Certificate, error) {
	cert, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return tls.Certificate{}, err
	}
	r.mu.Lock()
	r.cert, r.modTime = &cert, r.stamp()
	r.mu.Unlock()
	return cert, nil
}

func (r *brokerCertReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	cur, mod := r.cert, r.modTime
	r.mu.Unlock()
	if r.stamp().After(mod) {
		if c, err := r.load(); err == nil {
			return &c, nil
		}
	}
	if cur == nil {
		return nil, errors.New("substrate broker: no serving certificate")
	}
	return cur, nil
}
