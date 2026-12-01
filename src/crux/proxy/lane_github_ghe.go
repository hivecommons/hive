package proxy

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// Person's-PR guard on registered GHE hosts (#20859).
//
// relayLanePushGuarded terminates the lane's TLS, so the proxy itself must
// verify the upstream certificate. A GHE host often presents one from a
// private authority the proxy does not trust, so routing it through the
// relay unconditionally would break GHE for every lane. Instead the operator
// names a CA bundle per host in HIVE_PROXY_GHE_CA_BUNDLES, and at start the
// proxy completes a TLS handshake to each registered GHE host with its
// bundle. Only a host that passes is routed through the relay, exactly like
// github.com: only git-receive-pack is checked, and every other request
// (fetch, API, LFS, downloads) passes through untouched. Its bundle is then
// the trust anchor for the proxy's own upstream TLS to that host (and for the
// guard's PR lookup there), and for nothing else: the system trust store is
// not changed and no credential is injected.
//
// A registered host with no bundle, an unreadable bundle, or a failed
// handshake keeps the unread tunnel and the proxy warns at start. The
// operator rollback HIVE_PROXY_LANE_GITHUB_TUNNEL=true skips the check, so
// GHE hosts keep the tunnel along with github.com.

// gheCABundlesEnv names a PEM CA bundle per registered GHE host, as a
// comma-separated list of host=path pairs.
const gheCABundlesEnv = "HIVE_PROXY_GHE_CA_BUNDLES"

// gheGuardHost is a GHE host that passed the boot check.
type gheGuardHost struct {
	roots  *x509.CertPool
	lookup *http.Client
}

// parseGHECABundles parses HIVE_PROXY_GHE_CA_BUNDLES into host -> path. It
// returns the entries it could not parse, which are ignored.
func parseGHECABundles(raw string) (map[string]string, []string) {
	bundles := make(map[string]string)
	var bad []string
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		host, path, ok := strings.Cut(entry, "=")
		host, path = canonicalHost(host), strings.TrimSpace(path)
		if !ok || host == "" || path == "" {
			bad = append(bad, entry)
			continue
		}
		bundles[host] = path
	}
	return bundles, bad
}

// registeredGHEHosts lists the registered GitHub hosts other than github.com
// and api.github.com, sorted.
func registeredGHEHosts() []string {
	githubHostsMu.RLock()
	defer githubHostsMu.RUnlock()
	var hosts []string
	for h := range githubHosts {
		if h != lanePushGuardHost && h != "api.github.com" {
			hosts = append(hosts, h)
		}
	}
	sort.Strings(hosts)
	return hosts
}

// loadCABundle reads a PEM CA bundle into a pool.
func loadCABundle(path string) (*x509.CertPool, error) {
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("no PEM certificate in %s", path)
	}
	return pool, nil
}

// checkGHEPushGuardHostsFromEnv runs checkGHEPushGuardHosts with the bundles
// named in HIVE_PROXY_GHE_CA_BUNDLES. It is called once at proxy start.
func (p *GitHubProxy) checkGHEPushGuardHostsFromEnv() {
	bundles, bad := parseGHECABundles(os.Getenv(gheCABundlesEnv))
	for _, entry := range bad {
		p.logger.Warn("proxy: ignoring malformed GHE CA bundle entry; want host=path", "env", gheCABundlesEnv, "entry", entry)
	}
	p.checkGHEPushGuardHosts(bundles)
}

// checkGHEPushGuardHosts loads each registered GHE host's bundle and
// completes a TLS handshake to the host with it. A host that passes is
// guarded from then on; any other keeps the tunnel, with a warning.
func (p *GitHubProxy) checkGHEPushGuardHosts(bundles map[string]string) {
	if p.laneGitHubTunnel {
		return
	}
	registered := make(map[string]bool)
	for _, host := range registeredGHEHosts() {
		registered[host] = true
		path, ok := bundles[host]
		if !ok {
			p.logger.Warn("proxy: registered GHE host keeps the unread tunnel, so the person's-PR rule cannot see its pushes; name a CA bundle for it to guard it (#20859)",
				"host", host, "env", gheCABundlesEnv)
			continue
		}
		guard, err := p.checkGHEHost(host, path)
		if err != nil {
			p.logger.Warn("proxy: GHE host failed the CA bundle check and keeps the unread tunnel, so the person's-PR rule cannot see its pushes (#20859)",
				"host", host, "bundle", path, "error", err)
			continue
		}
		p.gheGuardMu.Lock()
		if p.gheGuard == nil {
			p.gheGuard = make(map[string]*gheGuardHost)
		}
		p.gheGuard[host] = guard
		p.gheGuardMu.Unlock()
		p.logger.Info("proxy: GHE host passed the CA bundle check; its pushes are held to the person's-PR rule (#20859)",
			"host", host, "bundle", path)
	}
	for host := range bundles {
		if !registered[host] {
			p.logger.Warn("proxy: GHE CA bundle names a host that is not a registered GitHub host; ignored", "host", host, "env", gheCABundlesEnv)
		}
	}
}

// checkGHEHost loads host's bundle and completes a TLS handshake to it.
func (p *GitHubProxy) checkGHEHost(host, path string) (*gheGuardHost, error) {
	roots, err := loadCABundle(path)
	if err != nil {
		return nil, err
	}
	hostport := net.JoinHostPort(host, tlsPort)
	if p.gheCheckHostport != nil {
		hostport = p.gheCheckHostport(host)
	}
	conn, err := p.dialUpstreamTLSWithRoots(hostport, host, upstreamDialTimeout, roots)
	if err != nil {
		return nil, fmt.Errorf("TLS handshake: %w", err)
	}
	_ = conn.Close()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	return &gheGuardHost{
		roots:  roots,
		lookup: &http.Client{Timeout: 10 * time.Second, CheckRedirect: egressCheckRedirect(), Transport: transport},
	}, nil
}

// gheGuarded returns the guard state of a GHE host that passed the boot
// check, or nil.
func (p *GitHubProxy) gheGuarded(host string) *gheGuardHost {
	p.gheGuardMu.RLock()
	defer p.gheGuardMu.RUnlock()
	return p.gheGuard[canonicalHost(host)]
}

// upstreamRoots is the trust anchor for the proxy's upstream TLS to host:
// the bundle of a GHE host that passed the boot check, or nil (the system
// roots).
func (p *GitHubProxy) upstreamRoots(host string) *x509.CertPool {
	if g := p.gheGuarded(host); g != nil {
		return g.roots
	}
	return nil
}

// lanePushGuardCovers reports whether the guard relay covers host:
// github.com, or a registered GHE host that passed the boot check.
func (p *GitHubProxy) lanePushGuardCovers(host string) bool {
	h := canonicalHost(host)
	return h == lanePushGuardHost || (IsGitHubHost(h) && p.gheGuarded(h) != nil)
}

// defaultReferenceLookupFor is defaultReferenceLookup, except that a lookup
// to a guarded GHE host trusts that host's bundle.
func (p *GitHubProxy) defaultReferenceLookupFor(rawURL, token string) ([]byte, error) {
	if u, err := url.Parse(rawURL); err == nil {
		if g := p.gheGuarded(u.Hostname()); g != nil {
			return referenceLookupWith(g.lookup, rawURL, token)
		}
	}
	return defaultReferenceLookup(rawURL, token)
}
