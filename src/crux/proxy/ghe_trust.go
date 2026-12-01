package proxy

import (
	"crypto/x509"
	"encoding/json"
	"net"
	"os"
	"strings"
)

const (
	gheHostsEnv     = "HIVE_PROXY_GHE_HOSTS"
	gheCABundlesEnv = "HIVE_PROXY_GHE_CA_BUNDLES"
)

// checkGHEHosts registers explicitly configured hosts and enables the guard
// only where the configured CA verifies a live TLS connection. Bundle keys do
// not register hosts. It runs after upstream selection and before listening.
func (p *GitHubProxy) checkGHEHosts() {
	if raw := os.Getenv(gheHostsEnv); raw != "" {
		var hosts []string
		if err := json.Unmarshal([]byte(raw), &hosts); err != nil {
			p.logger.Warn("proxy: invalid GHE host list", "error", err)
		} else {
			for _, host := range hosts {
				host = canonicalHost(host)
				if validGHEHost(host) {
					RegisterGitHubHost(host)
				} else {
					p.logger.Warn("proxy: invalid GHE host", "host", host)
				}
			}
		}
	}
	var bundles map[string]string
	if raw := os.Getenv(gheCABundlesEnv); raw != "" {
		if err := json.Unmarshal([]byte(raw), &bundles); err != nil {
			p.logger.Warn("proxy: invalid GHE CA bundle map", "error", err)
			bundles = nil
		}
	}
	githubHostsMu.RLock()
	var registered []string
	for host := range githubHosts {
		if validGHEHost(host) {
			registered = append(registered, host)
		}
	}
	githubHostsMu.RUnlock()
	for _, host := range registered {
		if _, ok := bundles[host]; !ok {
			p.logger.Warn("proxy: no GHE CA bundle; retaining tunnel", "host", host)
		}
	}
	next := make(map[string]*x509.CertPool)
	for host, path := range bundles {
		// Only canonical keys are accepted: each CA belongs to one exact host.
		if host != canonicalHost(host) || !validGHEHost(host) || !IsGitHubHost(host) {
			p.logger.Warn("proxy: ignoring CA bundle for unregistered or invalid GHE host", "host", host)
			continue
		}
		pem, err := os.ReadFile(path)
		if err != nil {
			p.logger.Warn("proxy: cannot read GHE CA bundle; retaining tunnel", "host", host, "error", err)
			continue
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			p.logger.Warn("proxy: invalid GHE CA bundle; retaining tunnel", "host", host)
			continue
		}
		conn, err := p.dialUpstreamTLSWithRoots(net.JoinHostPort(host, tlsPort), host, upstreamDialTimeout, roots)
		if err != nil {
			p.logger.Warn("proxy: GHE TLS validation failed; retaining tunnel", "host", host, "error", err)
			continue
		}
		_ = conn.Close()
		next[host] = roots
		p.logger.Info("proxy: GHE TLS validation succeeded", "host", host, "guard_enabled", !p.laneGitHubTunnel)
	}
	p.gheMu.Lock()
	p.gheRoots = next
	p.gheMu.Unlock()
}

func validGHEHost(host string) bool {
	if host == "" || len(host) > 253 || host == "github.com" || host == "api.github.com" || net.ParseIP(host) != nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func (p *GitHubProxy) gheRootForHost(host string) *x509.CertPool {
	p.gheMu.RLock()
	defer p.gheMu.RUnlock()
	return p.gheRoots[canonicalHost(host)]
}
