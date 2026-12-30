package substratebroker

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
)

// DefaultGatewaySPIFFEID is the pod SVID atenet-egress gets from the
// podidentity signer in a default install (namespace ate-system,
// ServiceAccount atenet-egress).
const DefaultGatewaySPIFFEID = "spiffe://cluster.local/ns/ate-system/sa/atenet-egress"

// ErrGatewayIdentity means the gateway-to-broker hop did not present the
// expected atenet-egress SVID.
var ErrGatewayIdentity = errors.New("substrate broker: the gateway hop did not present the atenet-egress SVID")

// GatewayTLSConfig returns a server TLS config that asks for a client
// certificate and verifies any one presented against clientCAs (the
// podidentity ClusterTrustBundle). It does not require one: CheckGatewaySVID
// decides per request, so the broker can still answer a clear 403 instead of
// a failed handshake.
func GatewayTLSConfig(cert tls.Certificate, clientCAs *x509.CertPool) *tls.Config {
	cfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	if clientCAs != nil {
		cfg.ClientCAs = clientCAs
		cfg.ClientAuth = tls.VerifyClientCertIfGiven
	}
	return cfg
}

// CheckGatewaySVID requires that the connection's client certificate was
// verified by the TLS stack (VerifiedChains is only filled when it chains to
// the configured client CAs) and that its leaf carries exactly one URI SAN,
// equal to want. A plain-HTTP request, a connection without a client
// certificate, or any other identity is refused.
//
// Neither Substrate v1.0 nor v1.1 originates the upstream leg with the
// gateway's own SVID, so turning this on refuses every request until a
// release does; that is the point of keeping it behind a flag. v1.1 can
// present a client certificate on https rules (substrate#4324), but that
// certificate is the actor's, minted per actor UID and bound to the actor
// JWT on the same rule — a different identity than the atenet-egress SVID
// this check requires; see #26155 for whether the broker should grow a
// separate check for it.
func CheckGatewaySVID(state *tls.ConnectionState, want string) error {
	if want == "" {
		return fmt.Errorf("%w: no expected SPIFFE ID configured", ErrGatewayIdentity)
	}
	if state == nil {
		return fmt.Errorf("%w: the request did not arrive over TLS", ErrGatewayIdentity)
	}
	if len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) == 0 {
		return fmt.Errorf("%w: no verified client certificate", ErrGatewayIdentity)
	}
	leaf := state.VerifiedChains[0][0]
	if len(leaf.URIs) != 1 {
		return fmt.Errorf("%w: the client certificate has %d URI SANs, want exactly one", ErrGatewayIdentity, len(leaf.URIs))
	}
	if got := leaf.URIs[0].String(); got != want {
		return fmt.Errorf("%w: client SPIFFE ID %q", ErrGatewayIdentity, got)
	}
	return nil
}
