package githubhealth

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
	urlUserinfoRE = regexp.MustCompile(`(?i)(://)[^/@\s"]+@`)
	urlQueryRE    = regexp.MustCompile(`\?[^\s"]*`)
	credentialRE  = regexp.MustCompile(`(?i)\b(token|bearer|authorization|password|secret)\b[=: ]+(?:bearer\s+)?\S+`)
	spaceRE       = regexp.MustCompile(`\s+`)
)

// Classify names the failure class of err by its error chain, falling back to
// the message for errors that were flattened to strings along the way.
func Classify(err error) Classification {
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
		return ClassDNS
	case errors.Is(err, syscall.ECONNREFUSED):
		return ClassConnectionRefused
	case errors.As(err, &unknownAuthority), errors.As(err, &hostnameErr),
		errors.As(err, &certInvalid), errors.As(err, &certVerify), errors.As(err, &recordHeader):
		return ClassTLS
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return ClassTimeout
	case errors.As(err, &apiErr) && apiErr.Response != nil &&
		(apiErr.Response.StatusCode == http.StatusUnauthorized || apiErr.Response.StatusCode == http.StatusForbidden):
		return ClassAuth
	}
	msg := strings.ToLower(err.Error())
	switch {
	case containsAny(msg, "no such host", "server misbehaving"):
		return ClassDNS
	case strings.Contains(msg, "connection refused"):
		return ClassConnectionRefused
	case containsAny(msg, "x509:", "tls:", "certificate"):
		return ClassTLS
	case containsAny(msg, "i/o timeout", "deadline exceeded", "timed out"):
		return ClassTimeout
	case containsAny(msg, "401", "403", "bad credentials", "unauthorized", "forbidden"):
		return ClassAuth
	}
	return ClassOther
}

// classifyFailure reports err's class and whether it is evidence that GitHub
// is unreachable. A network-level class always is. An auth or unclassified
// error is only when it came from the App-token step: a 403 on one repo's
// issues is a permission problem, not an outage.
func classifyFailure(err error) (Classification, bool) {
	class := Classify(err)
	switch class {
	case ClassDNS, ClassConnectionRefused, ClassTimeout, ClassTLS:
		return class, true
	}
	msg := strings.ToLower(err.Error())
	return class, strings.Contains(msg, tokenStepInstallation) || strings.Contains(msg, tokenStepApp)
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// Sanitize renders err for the status payload: credential-shaped substrings,
// URL userinfo and query strings are removed, whitespace is collapsed and the
// result is length-bounded.
func Sanitize(err error) string {
	if err == nil {
		return ""
	}
	s := logscrub.ScrubString(err.Error())
	s = urlUserinfoRE.ReplaceAllString(s, "$1")
	s = urlQueryRE.ReplaceAllString(s, "")
	s = credentialRE.ReplaceAllString(s, "$1 "+redactedValue)
	s = strings.TrimSpace(spaceRE.ReplaceAllString(s, " "))
	if r := []rune(s); len(r) > MaxErrorLen {
		s = string(r[:MaxErrorLen]) + "…"
	}
	return s
}
