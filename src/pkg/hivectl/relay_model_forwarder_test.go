package hivectl

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
)

// relayModelForwarderTestDeps builds injectable plan dependencies: a fixed
// platform, a fixed gateway ("" makes gatewayOf fail), interface addresses
// and a probe that answers from a set of "host:port" keys — the Go mirror of
// planDeps in bin/lib/local-model-forwarder.test.js.
func relayModelForwarderTestDeps(platform, gateway string, reachable map[string]bool, addrs ...string) relayModelForwarderDeps {
	ipAddrs := make([]net.Addr, 0, len(addrs))
	for _, a := range addrs {
		if ip := net.ParseIP(a); ip != nil {
			ipAddrs = append(ipAddrs, &net.IPNet{IP: ip, Mask: ip.DefaultMask()})
		}
	}
	return relayModelForwarderDeps{
		platform: platform,
		gatewayOf: func(ctx context.Context) (string, error) {
			if gateway == "" {
				return "", errors.New("no gateway")
			}
			return gateway, nil
		},
		addrs: func() ([]net.Addr, error) { return ipAddrs, nil },
		probe: func(host string, port int) bool {
			_, ok := reachable[strings.Trim(host, "[]")+":"+strconv.Itoa(port)]
			return ok
		},
	}
}

func TestRelayModelForwarderPlan(t *testing.T) {
	linux := "172.17.0.1"
	// A loopback-only server on a plain Linux host needs the forwarder.
	got, err := relayModelForwarderPlan(context.Background(), "http://127.0.0.1:11434/v1", "docker",
		relayModelForwarderTestDeps("linux", linux, map[string]bool{"127.0.0.1:11434": true}, "127.0.0.1", "::1", linux))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Forward || got.Bind != linux || got.TargetHost != "127.0.0.1" || got.TargetPort != 11434 {
		t.Fatalf("plan = %+v, want a forwarder bound to the gateway targeting loopback", got)
	}

	// The loopback target follows the address that answers, not a hardcoded
	// one: a `localhost` URL on a host whose server is only on IPv6 loopback
	// forwards to ::1; on IPv4-only loopback it forwards to 127.0.0.1.
	v4, err := relayModelForwarderPlan(context.Background(), "http://localhost:8080", "docker",
		relayModelForwarderTestDeps("linux", linux, map[string]bool{"127.0.0.1:8080": true}, "127.0.0.1", "::1", linux))
	if err != nil {
		t.Fatal(err)
	}
	if !v4.Forward || v4.TargetHost != "127.0.0.1" {
		t.Fatalf("v4 plan = %+v, want target 127.0.0.1", v4)
	}
	v6, err := relayModelForwarderPlan(context.Background(), "http://localhost:8080", "docker",
		relayModelForwarderTestDeps("linux", linux, map[string]bool{"::1:8080": true}, "127.0.0.1", "::1", linux))
	if err != nil {
		t.Fatal(err)
	}
	if !v6.Forward || v6.TargetHost != "::1" {
		t.Fatalf("v6 plan = %+v, want target ::1", v6)
	}

	// An https loopback server that needs the forwarder is refused: the
	// forwarder authenticates connections by their request headers, which
	// TLS hides, and never forwards one it could not authenticate.
	if _, err := relayModelForwarderPlan(context.Background(), "https://localhost/", "docker",
		relayModelForwarderTestDeps("linux", linux, map[string]bool{"127.0.0.1:443": true}, "127.0.0.1", "::1", linux)); err == nil ||
		!strings.Contains(err.Error(), "authenticating gateway forwarder") {
		t.Fatalf("https plan err = %v, want the authenticating-forwarder refusal", err)
	}

	for _, tt := range []struct {
		name   string
		url    string
		deps   relayModelForwarderDeps
		reason string
	}{
		{
			name:   "not loopback",
			url:    "http://192.168.1.20:8000/v1",
			deps:   relayModelForwarderTestDeps("linux", linux, nil, linux),
			reason: "not loopback",
		},
		{
			name:   "not linux",
			url:    "http://127.0.0.1:11434",
			deps:   relayModelForwarderTestDeps("darwin", linux, nil, linux),
			reason: "reaches loopback on darwin",
		},
		{
			name:   "no gateway",
			url:    "http://127.0.0.1:11434",
			deps:   relayModelForwarderTestDeps("linux", "", nil, linux),
			reason: "gateway could be read",
		},
		{
			name:   "gateway not on this host",
			url:    "http://127.0.0.1:11434",
			deps:   relayModelForwarderTestDeps("linux", linux, nil, "127.0.0.1", "::1"),
			reason: "not on this host",
		},
		{
			name:   "gateway already reaches the server",
			url:    "http://127.0.0.1:11434",
			deps:   relayModelForwarderTestDeps("linux", linux, map[string]bool{linux + ":11434": true, "127.0.0.1:11434": true}, "127.0.0.1", "::1", linux),
			reason: "already reaches",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := relayModelForwarderPlan(context.Background(), tt.url, "docker", tt.deps)
			if err != nil {
				t.Fatalf("plan: %v", err)
			}
			if got.Forward {
				t.Fatalf("plan = %+v, want no forwarder", got)
			}
			if !strings.Contains(got.Reason, tt.reason) {
				t.Fatalf("reason = %q, want it to contain %q", got.Reason, tt.reason)
			}
		})
	}

	// A model server that answers nowhere on loopback fails the plan, so the
	// launch fails before the container starts.
	if _, err := relayModelForwarderPlan(context.Background(), "http://127.0.0.1:11434", "docker",
		relayModelForwarderTestDeps("linux", linux, map[string]bool{}, "127.0.0.1", "::1", linux)); err == nil ||
		!strings.Contains(err.Error(), "not reachable on loopback port 11434") {
		t.Fatalf("err = %v, want the loopback refusal", err)
	}
}

// TestRelayModelForwarderPlanIllegalBind pins the plan/serve agreement on
// which bind addresses are legal: a loopback-only server behind a bridge
// gateway outside RFC1918/ULA fails the plan with a message naming the
// gateway, instead of starting a forwarder --serve would refuse — and a
// server that ANSWERS on such a gateway (bound to 0.0.0.0) still launches
// with the alias endpoint, forwarder or not.
func TestRelayModelForwarderPlanIllegalBind(t *testing.T) {
	cgnat := "100.64.0.1"
	deps := relayModelForwarderTestDeps("linux", cgnat, map[string]bool{"127.0.0.1:11434": true}, "127.0.0.1", "::1", cgnat)
	if _, err := relayModelForwarderPlan(context.Background(), "http://127.0.0.1:11434", "docker", deps); err == nil ||
		!strings.Contains(err.Error(), "not an address the forwarder may bind") {
		t.Fatalf("err = %v, want the illegal-bind refusal naming the gateway", err)
	}
	deps = relayModelForwarderTestDeps("linux", cgnat, map[string]bool{cgnat + ":11434": true, "127.0.0.1:11434": true}, "127.0.0.1", "::1", cgnat)
	got, err := relayModelForwarderPlan(context.Background(), "http://127.0.0.1:11434", "docker", deps)
	if err != nil {
		t.Fatal(err)
	}
	if got.Forward || !strings.Contains(got.Reason, "already reaches") {
		t.Fatalf("plan = %+v, want no forwarder: the server answers on the gateway", got)
	}
}

func TestRelayModelForwarderBindLegal(t *testing.T) {
	for _, tt := range []struct {
		addr string
		want bool
	}{
		{"172.17.0.1", true},
		{"10.0.0.1", true},
		{"192.168.1.1", true},
		{"fd00::1", true},
		{"127.0.0.1", true},
		{"0.0.0.0", false},
		{"::", false},
		{"100.64.0.1", false},
		{"fe80::1", false},
		{"8.8.8.8", false},
		{"[172.17.0.1]", true},
		{"not-an-ip", false},
	} {
		if got := relayModelForwarderBindLegal(tt.addr); got != tt.want {
			t.Errorf("relayModelForwarderBindLegal(%q) = %v, want %v", tt.addr, got, tt.want)
		}
	}
}

func TestRelayModelForwarderName(t *testing.T) {
	if got := relayModelForwarderName("acme-relay"); got != "hive-model-forwarder-acme-relay" {
		t.Fatalf("forwarder name = %q", got)
	}
}

// containsSuffix reports whether any argument ends with suffix: the image's
// helper scripts are passed by their full in-image path
// (/usr/local/bin/lib/...), which contains' exact match would never see.
func containsSuffix(parts []string, suffix string) bool {
	for _, p := range parts {
		if strings.HasSuffix(p, suffix) {
			return true
		}
	}
	return false
}

// TestLaunchRelayContainerRunsModelForwarder pins the #25178 port into the
// checkout-free launcher: the plan's forward=yes starts the image's --serve
// helper as a detached --network host container, the endpoint helper is told
// its port, and cleanup removes the forwarder with the relay's container.
func TestLaunchRelayContainerRunsModelForwarder(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	t.Setenv("HIVE_LOCAL_MODEL_URL", "http://127.0.0.1:11434/v1")
	t.Setenv("HIVE_LOCAL_MODEL_KEY_ENV", "TEST_LOCAL_MODEL_KEY")
	t.Setenv("TEST_LOCAL_MODEL_KEY", "sk-forwarder-secret")
	prev := relayModelForwarderPlanner
	relayModelForwarderPlanner = func(ctx context.Context, rawURL, runtimeName string, deps relayModelForwarderDeps) (*relayModelForwarderResult, error) {
		return &relayModelForwarderResult{Forward: true, Bind: "172.17.0.1", TargetHost: "127.0.0.1", TargetPort: 11434}, nil
	}
	t.Cleanup(func() { relayModelForwarderPlanner = prev })
	h.fake.startupLogs = "port=45678\n"

	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	var forwarder, endpoint []string
	for _, call := range h.fake.all() {
		if containsSuffix(call, "/local-model-forwarder.js") && contains(call, "--serve") {
			forwarder = call
		}
		if containsSuffix(call, "/local-model-endpoint.js") {
			endpoint = call
		}
	}
	if forwarder == nil {
		t.Fatal("no gateway forwarder container was started")
	}
	for _, want := range []string{
		"-d", "--name=hive-model-forwarder-acme-relay",
		"--network", "host",
		"/usr/local/bin/lib/local-model-forwarder.js", "--serve",
		"--bind", "172.17.0.1", "--target-host", "127.0.0.1", "--target-port", "11434",
	} {
		if !contains(forwarder, want) {
			t.Errorf("forwarder argv lacks %q: %v", want, forwarder)
		}
	}
	// The forwarder authenticates with the relay's key, passed name-only so
	// the value never lands in argv.
	if !contains(forwarder, "-e=HIVE_LOCAL_MODEL_KEY") {
		t.Errorf("forwarder argv lacks the name-only key env: %v", forwarder)
	}
	for _, call := range h.fake.all() {
		for _, a := range call {
			if strings.Contains(a, "sk-forwarder-secret") {
				t.Errorf("the model server key leaked into argv: %v", call)
			}
		}
	}
	if contains(forwarder, "--rm") || contains(forwarder, "--network=none") {
		t.Errorf("the forwarder must be detached on the host network, not a one-shot: %v", forwarder)
	}
	// The forwarder's port reaches the endpoint helper as its third
	// argument, after the URL and the alias.
	if endpoint == nil {
		t.Fatal("the endpoint helper never ran")
	}
	script := -1
	for i, a := range endpoint {
		if strings.HasSuffix(a, "local-model-endpoint.js") {
			script = i
			break
		}
	}
	if script < 0 || len(endpoint) < script+4 ||
		endpoint[script+1] != "http://127.0.0.1:11434/v1" ||
		endpoint[script+2] != "host.containers.internal" ||
		endpoint[script+3] != "45678" {
		t.Fatalf("endpoint helper args = %v, want url, alias then the forwarder port", endpoint)
	}
	// cleanup removed the forwarder with the relay's container: an rm for it
	// AFTER the container's logs were followed (the start-of-launch sweep rm
	// happens before the forwarder even runs, so ordering is the assertion).
	logsFollow, rmForwarder := -1, -1
	for i, call := range h.fake.all() {
		if len(call) > 2 && call[1] == "logs" && call[2] == "-f" {
			logsFollow = i
		}
		if len(call) >= 3 && call[1] == "rm" && call[2] == "-f" && call[len(call)-1] == "hive-model-forwarder-acme-relay" {
			rmForwarder = i
		}
	}
	if rmForwarder == -1 || logsFollow == -1 || rmForwarder < logsFollow {
		t.Errorf("the forwarder container was not removed with the launch (logs -f at %d, rm at %d)", logsFollow, rmForwarder)
	}
	if !strings.Contains(h.stderr.String(), "via the gateway forwarder 172.17.0.1:45678 -> 127.0.0.1:11434") {
		t.Errorf("the forwarder was not reported:\n%s", h.stderr.String())
	}
	if left := h.stageDirs(t); len(left) != 0 {
		t.Errorf("staging dirs left behind: %v", left)
	}
}

// TestLaunchRelayContainerMapsHostAliasForDocker pins the --add-host mapping
// the Justfile adds for docker on Linux: without it host.docker.internal
// does not resolve at all under a plain docker engine.
func TestLaunchRelayContainerMapsHostAliasForDocker(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	t.Setenv("HIVE_CONTAINER_RUNTIME", "docker")
	t.Setenv("HIVE_LOCAL_MODEL_URL", "http://127.0.0.1:11434/v1")
	// No planner override: the fake runtime answers no gateway, so the plan
	// says no forwarder and the alias endpoint stands — the mapping is added
	// whenever a model server is configured, forwarder or not.

	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	run := h.containerRunCall(t)
	if !contains(run, "--add-host=host.docker.internal:host-gateway") {
		t.Errorf("container argv lacks the host alias mapping:\n%v", run)
	}
	for _, call := range h.fake.all() {
		if containsSuffix(call, "/local-model-forwarder.js") {
			t.Errorf("no forwarder was planned, but one ran: %v", call)
		}
	}
}

// TestLaunchRelayContainerModelServerUnreachable fails the launch before the
// container starts when the plan cannot find the server on loopback.
func TestLaunchRelayContainerModelServerUnreachable(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	t.Setenv("HIVE_LOCAL_MODEL_URL", "http://127.0.0.1:11434/v1")
	prev := relayModelForwarderPlanner
	relayModelForwarderPlanner = func(ctx context.Context, rawURL, runtimeName string, deps relayModelForwarderDeps) (*relayModelForwarderResult, error) {
		return nil, errors.New("the model server is not reachable on loopback port 11434 (tried 127.0.0.1, ::1); start it, or bind it to an address the container can reach")
	}
	t.Cleanup(func() { relayModelForwarderPlanner = prev })

	err := h.launch(t)
	if err == nil || !strings.Contains(err.Error(), "not reachable on loopback") {
		t.Fatalf("err = %v, want the loopback refusal to fail the launch", err)
	}
	for _, call := range h.fake.all() {
		if len(call) > 2 && call[1] == "run" && call[2] == "-d" {
			t.Errorf("no container may start: %v", call)
		}
	}
	if left := h.stageDirs(t); len(left) != 0 {
		t.Errorf("staging dirs left behind: %v", left)
	}
}

// TestLaunchRelayContainerModelForwarderNeedsKey pins the fail-closed rule of
// the #25634 review: a loopback-only model server that needs the gateway
// forwarder is never exposed on the gateway without the relay's model server
// key, so the launch fails before any forwarder or relay container starts.
func TestLaunchRelayContainerModelForwarderNeedsKey(t *testing.T) {
	for _, tt := range []struct {
		name   string
		keyEnv string
		key    string
	}{
		{name: "no key variable named"},
		{name: "key variable empty", keyEnv: "TEST_LOCAL_MODEL_KEY"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newRelayLaunchHarness(t, "codex")
			t.Setenv("HIVE_LOCAL_MODEL_URL", "http://127.0.0.1:11434/v1")
			t.Setenv("HIVE_LOCAL_MODEL_KEY_ENV", tt.keyEnv)
			t.Setenv("TEST_LOCAL_MODEL_KEY", tt.key)
			prev := relayModelForwarderPlanner
			relayModelForwarderPlanner = func(ctx context.Context, rawURL, runtimeName string, deps relayModelForwarderDeps) (*relayModelForwarderResult, error) {
				return &relayModelForwarderResult{Forward: true, Bind: "172.17.0.1", TargetHost: "127.0.0.1", TargetPort: 11434}, nil
			}
			t.Cleanup(func() { relayModelForwarderPlanner = prev })
			h.fake.startupLogs = "port=45678\n"

			err := h.launch(t)
			if err == nil || !strings.Contains(err.Error(), "requires the model server key") {
				t.Fatalf("err = %v, want the fail-closed key refusal", err)
			}
			for _, call := range h.fake.all() {
				if containsSuffix(call, "/local-model-forwarder.js") {
					t.Errorf("no forwarder may start without a key: %v", call)
				}
				if len(call) > 2 && call[1] == "run" && call[2] == "-d" {
					t.Errorf("no container may start: %v", call)
				}
			}
			if left := h.stageDirs(t); len(left) != 0 {
				t.Errorf("staging dirs left behind: %v", left)
			}
		})
	}
}
