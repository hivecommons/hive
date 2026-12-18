// Package teamslink recognizes and canonicalizes Microsoft Teams join links.
//
// Quorum and Vexa address a Teams meeting by its join link. Teams emits that
// link in several shapes: the long /l/meetup-join/ form (a percent-encoded
// thread id plus the ?context= JSON that names the organizer's tenant), the
// short /meet/<id>?p=<passcode> form, the /v2/?meetingjoin=true#/meet/<id>
// deep link, and the /dl/launcher/launcher.html page that some Outlook
// calendar invites put in DESCRIPTION. The launcher page is not a meeting:
// the real join link rides in its url query parameter, and Quorum and Vexa
// refuse the page itself ("Unsupported Teams enterprise URL format" /
// "Teams link must look like /meet/<id>?p=<passcode> or /l/meetup-join/...").
// Canonical rewrites a launcher to its embedded join link so the calendar
// stores a link the join path can use.
//
// Recurrence is a property of the calendar event, not of the link: every
// occurrence of a series carries the same join link, so this package treats
// a one-off and a recurring meeting identically.
package teamslink

import (
	"net/url"
	"regexp"
	"strings"
)

// DefaultHost is the world-wide Teams web host, used when a canonical link
// has to be rebuilt without a host from the input.
const DefaultHost = "teams.microsoft.com"

// maxLinkLen bounds a link this package parses.
const maxLinkLen = 4096

// launcherPath is the Outlook "Join Microsoft Teams Meeting" launcher page.
// The genuine join link is its url query parameter.
const launcherPath = "/dl/launcher/"

// meetPathRE matches the short Teams join link path (/meet/<9-20 digits>).
var meetPathRE = regexp.MustCompile(`^/meet/[0-9]{9,20}/?$`)

// IsTeamsHost reports whether host is a Teams web host whose join links
// Quorum joins: the world-wide service (and its tenant subdomains), the
// government clouds, and the personal (life) host. The comparison is exact
// or at a dot boundary, never a substring test.
func IsTeamsHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return hostIs(h, "teams.microsoft.com") ||
		hostIs(h, "teams.microsoft.us") ||
		hostIs(h, "teams.live.com")
}

// hostIs reports whether host is domain or a dot-separated subdomain of it.
func hostIs(host, domain string) bool {
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// Canonical returns the link to hand to the join path. For an https Teams
// link it returns the link unchanged when Quorum joins that shape, the
// embedded join link for a launcher page, and ok=false when the link is a
// launcher page that carries no join link (hive then has nothing to join and
// can say so instead of passing an unusable link downstream). A link that is
// not an https Teams link, or that carries credentials or a non-default
// port, is not a Teams join link and returns ok=false.
func Canonical(link string) (string, bool) {
	raw := strings.TrimSpace(link)
	if raw == "" || len(raw) > maxLinkLen {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" {
		return "", false
	}
	if p := u.Port(); p != "" && p != "443" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if !IsTeamsHost(host) {
		return "", false
	}
	path := u.Path
	switch {
	case strings.Contains(path, "/l/meetup-join/"):
		return raw, true
	case meetPathRE.MatchString(path):
		return raw, true
	case strings.TrimRight(path, "/") == "/v2" && strings.HasPrefix(u.Fragment, "/meet/"):
		return raw, true
	case strings.HasPrefix(path, launcherPath) || path == strings.TrimRight(launcherPath, "/"):
		target := launcherTarget(u.RawQuery)
		if target == "" {
			return "", false
		}
		return "https://" + u.Host + target, true
	}
	// Any other https link on a Teams host is handed on unchanged: Quorum
	// answers it with an invalid_argument naming the shapes it joins, which
	// is more precise than anything hive could guess here.
	return raw, true
}

// launcherTarget reads the url query parameter of a launcher page, without
// the "url is a form field" + to space rule (Teams ids never use +, and the
// value is a path, not a form value).
func launcherTarget(rawQuery string) string {
	for _, part := range strings.Split(rawQuery, "&") {
		key, value, ok := strings.Cut(part, "=")
		if !ok || key != "url" {
			continue
		}
		target, err := url.QueryUnescape(value)
		if err != nil {
			return ""
		}
		return joinPath(target)
	}
	return ""
}

// joinPath turns the launcher's url value into an absolute-path link. The
// value is commonly "/_#/l/meetup-join/..." (the Outlook web launcher), so
// the leading "/_#" and any lone "#" are stripped first.
func joinPath(target string) string {
	for _, prefix := range []string{"/_#", "/#", "#"} {
		target = strings.TrimPrefix(target, prefix)
	}
	if !strings.HasPrefix(target, "/") {
		target = "/" + target
	}
	if strings.Contains(target, "/l/meetup-join/") || strings.HasPrefix(target, "/meet/") {
		return target
	}
	return ""
}
