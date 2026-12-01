package sandbox

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/sandbox/substrateapi"
	"github.com/hivecommons/hive/crux/sandbox/substratebroker"
)

// BrokerLaunch is what a kick hands the Substrate launcher to register its
// actor with hive's phase-3 broker (ADR-0026, #17933). The launcher
// registers the actor under the UID Substrate gave it when the actor is
// created and releases it when the kick's command returns, before the
// workspace is pulled back: the broker writes for the actor only while the
// kick is live.
type BrokerLaunch struct {
	Registry *substratebroker.Registry
	// Repo ("owner/name") and Branch are the only write target.
	Repo   string
	Branch string
	Writer substratebroker.Writer
	// Host and Port are the broker the actor dials; Audience and
	// TokenLifetime are what the actor's EgressPolicy asks atenet-egress to
	// mint into the Authorization header of requests to it.
	Host          string
	Port          int
	Audience      string
	TokenLifetime time.Duration
}

const (
	// SubstrateBrokerTrustBundleDir is where a broker-enabled actor finds
	// the gateway's interception CA plus the public roots; the broker rule
	// is an https (intercepting) rule, so the actor must trust the gateway.
	SubstrateBrokerTrustBundleDir  = "/run/ate/egress-trust-bundle"
	substrateBrokerTrustBundleFile = "trust-bundle.pem"
	substrateBrokerTrustVolume     = "ate-egress-trust"
	// The Substrate-defined trust bundle names (guides/egress-trust-bundle.md).
	substrateTrustBundleMITM  = "egress-mitm.ate.dev"
	substrateTrustBundleRoots = "system-roots.ate.dev"
	// The header atenet-egress replaces with the actor JWT. The actor sends
	// any placeholder value; a request without the header gets no token.
	substrateBrokerAuthHeader = "Authorization"
	substrateBrokerAuthPrefix = "Bearer "
	// Substrate's actor JWT lifetime range.
	substrateBrokerMinLifetime = 300 * time.Second
	substrateBrokerMaxLifetime = 3600 * time.Second
	// Substrate's limits on an audience and on a DNS name and its labels.
	substrateBrokerMaxAudience = 512
	substrateBrokerMaxHost     = 253
	substrateBrokerMaxLabel    = 63

	// Environment the broker-enabled actor gets. None of it is a
	// credential: the token exists only between atenet-egress and hive.
	EnvSubstrateBrokerURL    = "HIVE_SUBSTRATE_BROKER_URL"
	EnvSubstrateBrokerCA     = "HIVE_SUBSTRATE_BROKER_CA"
	EnvSubstrateBrokerRepo   = "HIVE_SUBSTRATE_BROKER_REPO"
	EnvSubstrateBrokerBranch = "HIVE_SUBSTRATE_BROKER_BRANCH"
)

// validate checks the launch before anything is created.
func (b *BrokerLaunch) validate() error {
	if b == nil {
		return nil
	}
	if err := ValidateBrokerHost(b.Host); err != nil {
		return err
	}
	if b.Port < 1 || b.Port > 65535 {
		return fmt.Errorf("substrate: broker port %d is out of range", b.Port)
	}
	if a := strings.TrimSpace(b.Audience); a == "" || len(a) > substrateBrokerMaxAudience {
		return fmt.Errorf("substrate: broker audience must be 1 to %d characters", substrateBrokerMaxAudience)
	}
	if b.TokenLifetime < substrateBrokerMinLifetime || b.TokenLifetime > substrateBrokerMaxLifetime {
		return fmt.Errorf("substrate: broker token lifetime %s must be %s to %s", b.TokenLifetime, substrateBrokerMinLifetime, substrateBrokerMaxLifetime)
	}
	return nil
}

// ValidateBrokerHost checks a broker host the way Substrate's https rule
// hostnames are checked: a literal, lowercase-able DNS name of at least two
// labels, each 1 to 63 characters of letters, digits and inner hyphens. IP
// literals, wildcards, ports and GitHub's hosts are refused, the last so the
// actor JWT can never be pointed at GitHub. Boot uses it too, so a bad host
// stops the broker from starting instead of failing every kick.
func ValidateBrokerHost(raw string) error {
	host := strings.ToLower(strings.TrimSpace(raw))
	bad := func() error { return fmt.Errorf("substrate: broker host %q must be a literal DNS name", raw) }
	if host == "" || len(host) > substrateBrokerMaxHost || net.ParseIP(host) != nil {
		return bad()
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return bad()
	}
	for _, l := range labels {
		if l == "" || len(l) > substrateBrokerMaxLabel || l[0] == '-' || l[len(l)-1] == '-' {
			return bad()
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return bad()
			}
		}
	}
	for _, h := range SubstrateAlwaysAllowedHosts {
		if host == h {
			return fmt.Errorf("substrate: broker host %q is a GitHub host; the actor JWT must only ever go to hive", raw)
		}
	}
	return nil
}

func (b *BrokerLaunch) host() string { return strings.ToLower(strings.TrimSpace(b.Host)) }

// URL is the broker URL the actor calls.
func (b *BrokerLaunch) URL() string {
	if b.Port == substrateHTTPSPort {
		return "https://" + b.host()
	}
	return "https://" + b.host() + ":" + strconv.Itoa(b.Port)
}

// addBrokerRule adds the one rule that reaches hive's broker: an https
// (intercepting) rule for exactly the broker's host and port whose effect is
// to put an actor JWT for the configured audience into the Authorization
// header. A passthrough entry for the same host and port is dropped, since
// two rules on one name and port are rejected and passthrough would carry no
// token. A nil launch changes nothing.
func addBrokerRule(policy *substrateapi.EgressPolicy, b *BrokerLaunch) {
	if b == nil {
		return
	}
	// validate (run by Run before this) bounds Port to 1..65535.
	host, port := b.host(), int32(b.Port) // #nosec G115 -- validated to 1..65535 before use
	rules := policy.Rules[:0]
	for _, r := range policy.Rules {
		if tp := r.GetTlsPassthrough(); tp != nil && slices.Contains(tp.GetPorts().GetNumbers(), port) {
			kept := slices.DeleteFunc(slices.Clone(tp.Hostnames), func(h string) bool { return h == host })
			if len(kept) == 0 {
				continue
			}
			tp.Hostnames = kept
		}
		rules = append(rules, r)
	}
	policy.Rules = append(rules, &substrateapi.EgressRule{Https: &substrateapi.HttpsRule{
		Hostnames: []string{host},
		Ports:     &substrateapi.Ports{Numbers: []int32{port}},
		Effects: &substrateapi.HttpRuleEffects{ReplaceHeaders: []*substrateapi.CredentialHeader{{
			Header: substrateBrokerAuthHeader,
			Prefix: substrateBrokerAuthPrefix,
			ActorJwt: &substrateapi.ActorJwtSource{
				Audiences:         []string{b.Audience},
				ExpirationSeconds: int64(b.TokenLifetime / time.Second),
			},
		}}},
	}})
}

// brokerTemplate adds the gateway trust bundle volume and the broker
// environment to a broker-enabled actor's template. A nil launch changes
// nothing.
func brokerTemplate(tpl *substrateapi.ActorTemplate, b *BrokerLaunch) {
	if b == nil || len(tpl.Containers) == 0 {
		return
	}
	tpl.Volumes = append(tpl.Volumes, &substrateapi.Volume{
		Name: substrateBrokerTrustVolume,
		SystemInfo: &substrateapi.SystemInfoVolumeSource{DataSources: []*substrateapi.SystemInfoDataSource{{
			TrustBundle: &substrateapi.TrustBundleDataSource{
				Names: []string{substrateTrustBundleMITM, substrateTrustBundleRoots},
				Path:  substrateBrokerTrustBundleFile,
			},
		}}},
	})
	c := tpl.Containers[0]
	c.VolumeMounts = append(c.VolumeMounts, &substrateapi.VolumeMount{Name: substrateBrokerTrustVolume, MountPath: SubstrateBrokerTrustBundleDir})
	c.Env = append(c.Env,
		&substrateapi.EnvVar{Name: EnvSubstrateBrokerURL, Value: b.URL()},
		&substrateapi.EnvVar{Name: EnvSubstrateBrokerCA, Value: SubstrateBrokerTrustBundleDir + "/" + substrateBrokerTrustBundleFile},
		&substrateapi.EnvVar{Name: EnvSubstrateBrokerRepo, Value: b.Repo},
		&substrateapi.EnvVar{Name: EnvSubstrateBrokerBranch, Value: b.Branch},
	)
}

// ErrBrokerActorUID is returned when the Control API created an actor without
// a UID: the broker binds to the incarnation, so it cannot register one.
var ErrBrokerActorUID = errors.New("substrate: the created actor has no UID, so the broker cannot bind to it")

// registerBroker registers the created actor and returns its release, which
// is safe to call more than once. A nil launch registers nothing.
func registerBroker(b *BrokerLaunch, atespace, name, uid string) (func(), error) {
	if b == nil {
		return func() {}, nil
	}
	if b.Registry == nil {
		return nil, errors.New("substrate: broker launch without a registry")
	}
	if strings.TrimSpace(uid) == "" {
		return nil, ErrBrokerActorUID
	}
	release, err := b.Registry.Register(substratebroker.Kick{
		Atespace: atespace, Name: name, UID: uid,
		Repo: b.Repo, Branch: b.Branch, Writer: b.Writer,
	})
	if err != nil {
		return nil, fmt.Errorf("substrate: registering actor %s with the broker: %w", name, err)
	}
	return release, nil
}
