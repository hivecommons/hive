package github

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"syscall"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/crux/logscrub"
)

var (
	reachURLUserinfoRE = regexp.MustCompile(`(?i)(://)[^/@\s"]+@`)
	reachURLQueryRE    = regexp.MustCompile(`\?[^\s"]*`)
	reachCredentialRE  = regexp.MustCompile(`(?i)\b(token|bearer|authorization|password|secret)\b[=: ]+(?:bearer\s+)?\S+`)
	reachSpaceRE       = regexp.MustCompile(`\s+`)
)

// ClassifyReachability names the failure class of err by its error chain, falling back to
// the message for errors that were flattened to strings along the way.
func ClassifyReachability(err error) ReachabilityClass {
	if err == nil {
		return ""
	}
	var dnsErr *net.DNSError
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var certInvalid x509.CertificateInvalidError
	var certVerify *tls.CertificateVerificationError
	var recordHeader tls.RecordHeaderError
	var apiErr *gh.ErrorResponse
	var netErr net.Error
	switch {
	case errors.As(err, &dnsErr):
		return ReachClassDNS
	case errors.Is(err, syscall.ECONNREFUSED):
		return ReachClassConnectionRefused
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return ReachClassNoRoute
	case errors.As(err, &unknownAuthority), errors.As(err, &hostnameErr),
		errors.As(err, &certInvalid), errors.As(err, &certVerify), errors.As(err, &recordHeader):
		return ReachClassTLS
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return ReachClassTimeout
	case errors.As(err, &apiErr) && apiErr.Response != nil &&
		(apiErr.Response.StatusCode == http.StatusUnauthorized || apiErr.Response.StatusCode == http.StatusForbidden):
		return ReachClassAuth
	}
	msg := strings.ToLower(err.Error())
	switch {
	case reachContainsAny(msg, "no such host", "server misbehaving"):
		return ReachClassDNS
	case strings.Contains(msg, "connection refused"):
		return ReachClassConnectionRefused
	case reachContainsAny(msg, "no route to host", "network is unreachable"):
		return ReachClassNoRoute
	case reachContainsAny(msg, "x509:", "tls:", "certificate"):
		return ReachClassTLS
	case reachContainsAny(msg, "i/o timeout", "deadline exceeded", "timed out"):
		return ReachClassTimeout
	case reachContainsAny(msg, "401", "403", "bad credentials", "unauthorized", "forbidden"):
		return ReachClassAuth
	}
	return ReachClassOther
}

// classifyReachabilityFailure reports err's class and whether it is evidence that GitHub
// is unreachable. A network-level class always is. An auth or unclassified
// error is only when it came from the App-token step: a 403 on one repo's
// issues is a permission problem, not an outage.
func classifyReachabilityFailure(err error) (ReachabilityClass, bool) {
	class := ClassifyReachability(err)
	switch class {
	case ReachClassDNS, ReachClassConnectionRefused, ReachClassNoRoute, ReachClassTimeout, ReachClassTLS:
		return class, true
	}
	msg := strings.ToLower(err.Error())
	return class, strings.Contains(msg, reachTokenStepInstallation) || strings.Contains(msg, reachTokenStepApp)
}

func reachContainsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// SanitizeReachabilityError renders err for the status payload: credential-shaped substrings,
// URL userinfo and query strings are removed, whitespace is collapsed and the
// result is length-bounded.
func SanitizeReachabilityError(err error) string {
	if err == nil {
		return ""
	}
	s := logscrub.ScrubString(err.Error())
	s = reachURLUserinfoRE.ReplaceAllString(s, "$1")
	s = reachURLQueryRE.ReplaceAllString(s, "")
	s = reachCredentialRE.ReplaceAllString(s, "$1 "+reachRedactedValue)
	s = strings.TrimSpace(reachSpaceRE.ReplaceAllString(s, " "))
	if r := []rune(s); len(r) > MaxReachabilityErrorLen {
		s = string(r[:MaxReachabilityErrorLen]) + "…"
	}
	return s
}
