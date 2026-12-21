package proxy

import (
	"errors"
	"net"
	"testing"
)

// alertErr mimics crypto/tls's unexported alert type, which crypto/tls wraps
// in a *net.OpError whose Op is "local error" or "remote error".
type alertErr string

func (a alertErr) Error() string { return "tls: " + string(a) }

func TestClassifyClientTLSError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, clientTLSProtocol},
		{"bad record MAC from the field (#25620)", &net.OpError{Op: "local error", Err: alertErr("bad record MAC")}, clientTLSRecordIntegrity},
		{"client distrusts the forged cert", &net.OpError{Op: "remote error", Err: alertErr("unknown certificate authority")}, clientTLSRejectedCert},
		{"client reports bad certificate", &net.OpError{Op: "remote error", Err: alertErr("bad certificate")}, clientTLSRejectedCert},
		{"client sends another alert", &net.OpError{Op: "remote error", Err: alertErr("protocol version not supported")}, clientTLSRemoteAlert},
		{"client MAC alert is remote, not ours", &net.OpError{Op: "remote error", Err: alertErr("bad record MAC")}, clientTLSRemoteAlert},
		{"plain bytes", errors.New("tls: first record does not look like a TLS handshake"), clientTLSNotTLS},
		{"no shared cipher", errors.New("tls: no cipher suite supported by both client and server"), clientTLSProtocol},
	} {
		if got := classifyClientTLSError(tc.err); got != tc.want {
			t.Errorf("%s: classifyClientTLSError(%v) = %q, want %q", tc.name, tc.err, got, tc.want)
		}
	}
}
