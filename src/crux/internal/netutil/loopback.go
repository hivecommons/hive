// Package netutil holds small network predicates shared by trust-path code.
package netutil

import (
	"net"
	"net/netip"
	"strings"
)

// IsLoopbackHost reports whether a host or host:port refers to the loopback
// interface: localhost or any *.localhost name (RFC 6761, case-insensitive),
// or a loopback IP including IPv4-mapped IPv6 forms. Brackets and a port are
// accepted.
func IsLoopbackHost(hostOrHostport string) bool {
	host := strings.TrimSpace(hostOrHostport)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}
