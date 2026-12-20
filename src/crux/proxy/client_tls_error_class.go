package proxy

import (
	"errors"
	"net"
	"strings"
)

// Buckets for a failed TLS handshake with an inbound client, so a
// proxy_tls_handshake_failed self-report says which side broke and whether
// the remedy is the proxy CA trust (#25620). Diagnostic only.
const (
	// clientTLSRejectedCert: the client sent a certificate alert, i.e. it
	// does not trust the forged certificate (missing or stale proxy CA).
	clientTLSRejectedCert = "client_rejected_certificate"
	// clientTLSRemoteAlert: the client aborted with another alert.
	clientTLSRemoteAlert = "client_alert"
	// clientTLSRecordIntegrity: the proxy could not authenticate a record the
	// client sent ("bad record MAC"): the two sides derived different keys or
	// the bytes changed in transit. Not a CA trust problem.
	clientTLSRecordIntegrity = "record_integrity"
	// clientTLSNotTLS: the client's first bytes were not a TLS record.
	clientTLSNotTLS = "not_tls"
	// clientTLSProtocol: any other local handshake failure (no shared
	// version or cipher suite, malformed message).
	clientTLSProtocol = "protocol"
)

// classifyClientTLSError buckets err from a tls.Server handshake with an
// inbound client. Client hangups are filtered out earlier (isClientHangup).
func classifyClientTLSError(err error) string {
	if err == nil {
		return clientTLSProtocol
	}
	msg := err.Error()
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "remote error" {
		if strings.Contains(msg, "certificate") || strings.Contains(msg, "unknown authority") {
			return clientTLSRejectedCert
		}
		return clientTLSRemoteAlert
	}
	switch {
	case strings.Contains(msg, "bad record MAC"), strings.Contains(msg, "decryption failed"):
		return clientTLSRecordIntegrity
	case strings.Contains(msg, "does not look like a TLS handshake"), strings.Contains(msg, "oversized record"):
		return clientTLSNotTLS
	}
	return clientTLSProtocol
}
