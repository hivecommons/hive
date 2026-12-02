package sandbox

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/sandbox/substrateapi"
	"github.com/hivecommons/hive/crux/sandbox/substratebridge"
	"github.com/hivecommons/hive/crux/sandbox/substratebroker"
)

type nopBrokerWriter struct{}

func (nopBrokerWriter) Push(context.Context, io.Reader) (substratebroker.PushResult, error) {
	return substratebroker.PushResult{}, nil
}

func (nopBrokerWriter) OpenPR(context.Context, substratebroker.PRRequest) (substratebroker.PRResult, error) {
	return substratebroker.PRResult{}, nil
}

const (
	brokerTestUID      = "4f9c3a1e-8d2b-4c77-9e0a-6b5f1d2c3e4a"
	brokerTestHost     = "hive.example.test"
	brokerTestAudience = "https://hive.example.test/substrate-broker/hive-a"
	brokerTestLifetime = 600 * time.Second
)

func brokerSpec(reg *substratebroker.Registry) LaunchSpec {
	spec := substrateTestSpec()
	spec.Broker = &BrokerLaunch{
		Registry: reg, Repo: "hivecommons/widgets", Branch: "hive/deps/1", Writer: nopBrokerWriter{},
		Host: brokerTestHost, Port: substrateHTTPSPort, Audience: brokerTestAudience, TokenLifetime: brokerTestLifetime,
	}
	return spec
}

// The actor is live for the broker exactly while the kick's command runs:
// registered under the UID Substrate gave it, and released before the
// workspace is pulled back.
func TestSubstrateRunRegistersTheActorWhileTheKickRuns(t *testing.T) {
	var reg substratebroker.Registry
	fake := &fakeSubstrate{actorUID: brokerTestUID, runResp: substratebridge.RunResponse{ExitCode: 0}}
	liveDuringRun, liveDuringPull := -1, -1
	fake.onRun = func() { liveDuringRun = reg.Live() }
	fake.onPull = func() { liveDuringPull = reg.Live() }
	if _, err := newTestSubstrate(fake).Run(context.Background(), brokerSpec(&reg)); err != nil {
		t.Fatal(err)
	}
	if liveDuringRun != 1 {
		t.Errorf("live kicks during the run = %d, want 1", liveDuringRun)
	}
	if liveDuringPull != 0 {
		t.Errorf("live kicks while pulling the workspace back = %d, want 0", liveDuringPull)
	}
	if reg.Live() != 0 {
		t.Errorf("live kicks after the run = %d", reg.Live())
	}
}

// Without a UID the broker cannot bind to the incarnation: the kick fails
// before the actor runs, and the actor is cleaned up.
func TestSubstrateRunRefusesBrokerWithoutActorUID(t *testing.T) {
	var reg substratebroker.Registry
	fake := &fakeSubstrate{}
	_, err := newTestSubstrate(fake).Run(context.Background(), brokerSpec(&reg))
	if !errors.Is(err, ErrBrokerActorUID) {
		t.Fatalf("err = %v, want ErrBrokerActorUID", err)
	}
	if fake.saw("ResumeActor") || fake.saw("Run") {
		t.Error("the actor ran without a broker binding")
	}
	if !fake.saw("DeleteActor") {
		t.Error("the actor was not cleaned up")
	}
}

// A failure after registration releases the actor too.
func TestSubstrateRunReleasesBrokerOnFailure(t *testing.T) {
	var reg substratebroker.Registry
	fake := &fakeSubstrate{actorUID: brokerTestUID, resumeErr: errors.New("boom")}
	if _, err := newTestSubstrate(fake).Run(context.Background(), brokerSpec(&reg)); err == nil {
		t.Fatal("resume failure did not fail the kick")
	}
	if reg.Live() != 0 {
		t.Errorf("live kicks after a failed kick = %d", reg.Live())
	}
}

// No broker launch is phase 2: nothing registered, and a kick without a UID
// still runs.
func TestSubstrateRunWithoutBrokerIsPhase2(t *testing.T) {
	fake := &fakeSubstrate{runResp: substratebridge.RunResponse{ExitCode: 0}}
	if _, err := newTestSubstrate(fake).Run(context.Background(), substrateTestSpec()); err != nil {
		t.Fatal(err)
	}
}

func TestRegisterBrokerValidates(t *testing.T) {
	if _, err := registerBroker(&BrokerLaunch{}, "hive", "a", brokerTestUID); err == nil {
		t.Error("a launch without a registry registered")
	}
	var reg substratebroker.Registry
	if _, err := registerBroker(&BrokerLaunch{Registry: &reg, Repo: "o/r", Branch: "b"}, "hive", "a", brokerTestUID); err == nil {
		t.Error("a launch without a writer registered")
	}
	release, err := registerBroker(nil, "hive", "a", "")
	if err != nil || release == nil {
		t.Errorf("nil launch: %v", err)
	}
	release()
}

// The actor's policy reaches the broker through exactly one https rule for
// the broker's host and port, whose effect is an actor JWT for this hive's
// audience in the Authorization header. Nothing else carries a token, and
// the GitHub hosts stay passthrough.
func TestSubstrateBrokerEgressRule(t *testing.T) {
	var reg substratebroker.Registry
	fake := &fakeSubstrate{actorUID: brokerTestUID, runResp: substratebridge.RunResponse{ExitCode: 0}}
	l := newTestSubstrate(fake)
	l.Options.AllowHosts = append(l.Options.AllowHosts, brokerTestHost, "*.example.test")
	if _, err := l.Run(context.Background(), brokerSpec(&reg)); err != nil {
		t.Fatal(err)
	}
	if len(fake.policies) != 1 {
		t.Fatalf("policies = %d", len(fake.policies))
	}
	var https []*substrateapi.HttpsRule
	githubPassthrough := false
	for _, r := range fake.policies[0].GetRules() {
		if h := r.GetHttps(); h != nil {
			https = append(https, h)
		}
		if tp := r.GetTlsPassthrough(); tp != nil {
			for _, h := range tp.GetHostnames() {
				if h == brokerTestHost && slicesContains(tp.GetPorts().GetNumbers(), substrateHTTPSPort) {
					t.Errorf("the broker host is also a passthrough rule: %v", tp.GetHostnames())
				}
			}
			if slicesContainsStr(tp.GetHostnames(), "github.com") && slicesContainsStr(tp.GetHostnames(), "api.github.com") {
				githubPassthrough = true
			}
		}
	}
	if !githubPassthrough {
		t.Error("the GitHub hosts are no longer TLS passthrough")
	}
	if len(https) != 1 {
		t.Fatalf("https rules = %d, want exactly the broker's", len(https))
	}
	h := https[0]
	if len(h.GetHostnames()) != 1 || h.GetHostnames()[0] != brokerTestHost || len(h.GetPorts().GetNumbers()) != 1 || h.GetPorts().GetNumbers()[0] != substrateHTTPSPort {
		t.Errorf("broker rule targets %v %v", h.GetHostnames(), h.GetPorts().GetNumbers())
	}
	hdrs := h.GetEffects().GetReplaceHeaders()
	if len(hdrs) != 1 {
		t.Fatalf("replace headers = %d", len(hdrs))
	}
	jwt := hdrs[0].GetActorJwt()
	if hdrs[0].GetHeader() != "Authorization" || hdrs[0].GetPrefix() != "Bearer " || jwt == nil ||
		len(jwt.GetAudiences()) != 1 || jwt.GetAudiences()[0] != brokerTestAudience || jwt.GetExpirationSeconds() != int64(brokerTestLifetime/time.Second) {
		t.Errorf("broker header effect = %v", hdrs[0])
	}

	tpl := fake.templates[0]
	var trust *substrateapi.TrustBundleDataSource
	for _, v := range tpl.GetVolumes() {
		for _, ds := range v.GetSystemInfo().GetDataSources() {
			trust = ds.GetTrustBundle()
		}
	}
	if trust == nil || !slicesContainsStr(trust.GetNames(), "egress-mitm.ate.dev") || !slicesContainsStr(trust.GetNames(), "system-roots.ate.dev") {
		t.Errorf("trust bundle volume = %v", trust)
	}
	mounted := false
	for _, m := range tpl.GetContainers()[0].GetVolumeMounts() {
		if m.GetMountPath() == SubstrateBrokerTrustBundleDir {
			mounted = true
		}
	}
	if !mounted {
		t.Error("the trust bundle volume is not mounted in the container")
	}
	env := map[string]string{}
	for _, e := range tpl.GetContainers()[0].GetEnv() {
		env[e.GetName()] = e.GetValue()
	}
	if env[EnvSubstrateBrokerURL] != "https://"+brokerTestHost || env[EnvSubstrateBrokerRepo] != "hivecommons/widgets" ||
		env[EnvSubstrateBrokerBranch] != "hive/deps/1" || env[EnvSubstrateBrokerCA] != SubstrateBrokerTrustBundleDir+"/trust-bundle.pem" {
		t.Errorf("broker env = %v", env)
	}
	for k, v := range env {
		if strings.Contains(strings.ToUpper(k), "TOKEN") || strings.Contains(v, brokerTestAudience) {
			t.Errorf("the actor env carries %s=%q; no token or audience belongs there", k, v)
		}
	}
}

func TestSubstrateBrokerURL(t *testing.T) {
	b := &BrokerLaunch{Host: "Hive.Example.Test", Port: 8443}
	if got := b.URL(); got != "https://hive.example.test:8443" {
		t.Errorf("URL = %q", got)
	}
}

// Without a broker launch the policy has no https rule and the template no
// trust volume: phase 2 is unchanged.
func TestSubstrateNoBrokerNoRule(t *testing.T) {
	fake := &fakeSubstrate{runResp: substratebridge.RunResponse{ExitCode: 0}}
	if _, err := newTestSubstrate(fake).Run(context.Background(), substrateTestSpec()); err != nil {
		t.Fatal(err)
	}
	for _, r := range fake.policies[0].GetRules() {
		if r.GetHttps() != nil {
			t.Error("a phase-2 actor got an https rule")
		}
	}
	for _, v := range fake.templates[0].GetVolumes() {
		if v.GetSystemInfo() != nil {
			t.Error("a phase-2 actor got a trust bundle volume")
		}
	}
}

// A bad broker launch fails the kick before anything is created, and the
// JWT can never be pointed at a GitHub host.
func TestSubstrateBrokerLaunchValidates(t *testing.T) {
	for name, mut := range map[string]func(*BrokerLaunch){
		"GitHub host":    func(b *BrokerLaunch) { b.Host = "api.github.com" },
		"wildcard host":  func(b *BrokerLaunch) { b.Host = "*.example.test" },
		"empty host":     func(b *BrokerLaunch) { b.Host = "" },
		"host with path": func(b *BrokerLaunch) { b.Host = "hive.example.test/x" },
		"no audience":    func(b *BrokerLaunch) { b.Audience = " " },
		"long audience":  func(b *BrokerLaunch) { b.Audience = strings.Repeat("a", 513) },
		"IP host":        func(b *BrokerLaunch) { b.Host = "10.0.0.5" },
		"short lifetime": func(b *BrokerLaunch) { b.TokenLifetime = time.Minute },
		"long lifetime":  func(b *BrokerLaunch) { b.TokenLifetime = 2 * time.Hour },
		"port zero":      func(b *BrokerLaunch) { b.Port = 0 },
		"port too large": func(b *BrokerLaunch) { b.Port = 70000 },
	} {
		var reg substratebroker.Registry
		fake := &fakeSubstrate{actorUID: brokerTestUID}
		spec := brokerSpec(&reg)
		mut(spec.Broker)
		if _, err := newTestSubstrate(fake).Run(context.Background(), spec); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if fake.saw("CreateActorTemplate") {
			t.Errorf("%s: created a template", name)
		}
	}
}

// network_mode none (as the executor passes it, a string) keeps every rule
// out, the broker's included, and the actor is neither registered nor told
// about a broker.
func TestSubstrateBrokerNetworkNone(t *testing.T) {
	for name, set := range map[string]func(*LaunchSpec){
		"network_mode none": func(s *LaunchSpec) { s.NetworkMode = " None " },
		"NetworkNone":       func(s *LaunchSpec) { s.NetworkNone = true },
	} {
		var reg substratebroker.Registry
		fake := &fakeSubstrate{actorUID: brokerTestUID, runResp: substratebridge.RunResponse{ExitCode: 0}}
		liveDuringRun := -1
		fake.onRun = func() { liveDuringRun = reg.Live() }
		spec := brokerSpec(&reg)
		set(&spec)
		if _, err := newTestSubstrate(fake).Run(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		if n := len(fake.policies[0].GetRules()); n != 0 {
			t.Errorf("%s: rules = %d", name, n)
		}
		if liveDuringRun != 0 {
			t.Errorf("%s: the actor was registered with the broker", name)
		}
		for _, e := range fake.templates[0].GetContainers()[0].GetEnv() {
			if strings.HasPrefix(e.GetName(), "HIVE_SUBSTRATE_BROKER_") {
				t.Errorf("%s: the actor was told about the broker (%s)", name, e.GetName())
			}
		}
	}
}

// The rule uses the lowercased host and the configured port.
func TestSubstrateBrokerRuleHostAndPort(t *testing.T) {
	policy, err := SubstrateEgressPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	addBrokerRule(policy, &BrokerLaunch{Host: "Hive.Example.Test", Port: 8443, Audience: brokerTestAudience, TokenLifetime: brokerTestLifetime})
	h := policy.GetRules()[len(policy.GetRules())-1].GetHttps()
	if h == nil || h.GetHostnames()[0] != "hive.example.test" || h.GetPorts().GetNumbers()[0] != 8443 {
		t.Errorf("rule = %v", h)
	}
}

func TestValidateBrokerHost(t *testing.T) {
	for _, ok := range []string{"hive.example.test", "Hive-Broker.Example.Test", "a.b"} {
		if err := ValidateBrokerHost(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "localhost", "10.0.0.5", "::1", "a..b", "-a.b", "a-.b", "hive.example.", "*.example.test",
		"hive.example.test:443", "hive_x.example.test", "github.com", "API.GitHub.com", strings.Repeat("a", 64) + ".test"} {
		if err := ValidateBrokerHost(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func slicesContains(nums []int32, want int) bool {
	for _, n := range nums {
		if int(n) == want {
			return true
		}
	}
	return false
}

func slicesContainsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
