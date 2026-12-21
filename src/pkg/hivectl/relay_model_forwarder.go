package hivectl

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Linux loopback gateway forwarder for a relay's local model server
// (hivecommons/hive#25178) — the Go twin of the decision the Justfile makes
// with `bin/lib/local-model-forwarder.js --plan`, for the checkout-free
// launcher (relay_launch.go), which has no host node to run the helper with.
// The decision is native Go (relayModelForwarderPlan, every host-dependent
// input injectable); `--serve` still runs the image's own helper, as a
// detached --network host container, so the copier itself — its bind rule,
// its byte loop, its parent-death watch — stays in exactly one place.

const (
	// relayModelForwarderProbeTimeout bounds one TCP probe of the gateway and
	// of each loopback candidate, as PROBE_TIMEOUT_MS in the helper.
	relayModelForwarderProbeTimeout = time.Second
	// relayModelForwarderStartPolls and relayModelForwarderPollInterval bound
	// the wait for the forwarder's `port=` line: 100 × 100 ms, the same
	// budget the Justfile's port poll allows.
	relayModelForwarderStartPolls   = 100
	relayModelForwarderPollInterval = 100 * time.Millisecond
	relayModelForwarderLogDetailMax = 300
)

// relayModelForwarderKeyEnv is the variable the forwarder helper reads its
// key from; it is the same name the relay container gets its key under, and
// it travels name-only (-e NAME), so the value never lands in argv.
const relayModelForwarderKeyEnv = "HIVE_LOCAL_MODEL_KEY"

// relayModelForwarderNoKeyError is the fail-closed refusal of a forwarder for
// a relay without a model server key. Keep it in step with the matching
// ERROR block of the Justfile's relay launch recipe: the two launchers must
// refuse with the same advice.
const relayModelForwarderNoKeyError = "the local model server listens on loopback only, and reaching it from the container needs the gateway forwarder, " +
	"which would expose it on the container network's gateway (reachable from other containers and LAN peers); " +
	"the forwarder requires the model server key on every connection, so name it with: " +
	"hivectl hives relay edit <name> --model-server-key-env <VAR> (and export VAR), or bind the model server to an address the container can reach"

// relayModelForwarderPortRe matches the port line the serve helper prints
// once it is listening (`port=45312`), at the start of a line like the
// Justfile's `sed -n 's/^port=//p'`.
var relayModelForwarderPortRe = regexp.MustCompile(`(?:^|\n)port=([0-9]+)`)

// relayModelForwarderDeps is every host-dependent input of the plan, injected
// so tests need no network, no runtime binary and no interfaces.
type relayModelForwarderDeps struct {
	platform  string
	gatewayOf func(ctx context.Context) (string, error)
	addrs     func() ([]net.Addr, error)
	probe     func(host string, port int) bool
}

// relayModelForwarderResult is the plan's answer: either a forwarder to run
// (Forward, with the gateway to bind and the loopback target to copy to), or
// a reason the alias endpoint stands as it is.
type relayModelForwarderResult struct {
	Forward    bool
	Reason     string
	Bind       string
	TargetHost string
	TargetPort int
}

// relayModelForwarderPlanner is the launch-path seam over the plan: the real
// one dials TCP and reads the runtime's network; tests substitute a decision.
var relayModelForwarderPlanner = relayModelForwarderPlan

// relayModelForwarderPlan decides whether a launch needs the forwarder for
// rawURL, mirroring the helper's plan(): a non-loopback host, a non-Linux
// host, an unreadable gateway, a gateway that is not an address of this host,
// or a server that already answers on the gateway all leave the alias
// endpoint alone; a server that answers nowhere on loopback, or one that
// needs a forwarder on a bridge the forwarder may not bind, is an ERROR, so
// the launch fails before the container starts instead of mysteriously
// inside it.
func relayModelForwarderPlan(ctx context.Context, rawURL, runtimeName string, deps relayModelForwarderDeps) (*relayModelForwarderResult, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("model server url %q is not a usable http(s) URL", rawURL)
	}
	host := u.Hostname()
	if !relayModelForwarderHostIsLoopback(host) {
		return &relayModelForwarderResult{Reason: "the model server host is not loopback"}, nil
	}
	if deps.platform != "linux" {
		// Docker Desktop, rootless runtimes and podman machine translate the
		// alias to the host's loopback themselves; only a plain Linux host
		// needs the forwarder.
		return &relayModelForwarderResult{Reason: fmt.Sprintf("the host alias reaches loopback on %s", deps.platform)}, nil
	}
	port := 80
	if p := u.Port(); p != "" {
		if port, err = strconv.Atoi(p); err != nil || port <= 0 || port > 65535 {
			return nil, fmt.Errorf("model server url %q has an unusable port", rawURL)
		}
	} else if u.Scheme == "https" {
		port = 443
	}
	gateway, err := deps.gatewayOf(ctx)
	if err != nil || gateway == "" {
		return &relayModelForwarderResult{Reason: fmt.Sprintf("no %s default-network gateway could be read", runtimeName)}, nil
	}
	onHost, err := relayModelForwarderAddressOnHost(gateway, deps.addrs)
	if err != nil || !onHost {
		// The runtime translates the alias itself (Docker Desktop, rootless
		// runtimes, podman machine) or lives elsewhere (a remote docker
		// host): there is nothing on this host to bind a forwarder to.
		return &relayModelForwarderResult{Reason: "the gateway address is not on this host"}, nil
	}
	if deps.probe(gateway, port) {
		// The server already listens on the gateway address (bound to
		// 0.0.0.0 or to the bridge itself), so the container reaches it
		// through the alias directly.
		return &relayModelForwarderResult{Reason: "the gateway already reaches the model server"}, nil
	}
	if u.Scheme == "https" {
		// The forwarder authenticates each connection by its first request's
		// headers, which TLS hides; it never forwards a connection it could
		// not authenticate, so an https server that needs it is refused
		// (the same refusal as plan() in the helper).
		return nil, errors.New("an https model server on loopback cannot be reached through the authenticating gateway forwarder; serve it over http on loopback, or bind it to an address the container can reach")
	}
	if !relayModelForwarderBindLegal(gateway) {
		// The server needs a forwarder (it answered nowhere on the gateway)
		// and this bridge is outside the ranges the forwarder may bind — the
		// same rule --serve enforces (legalForwarderBind in the helper),
		// checked here so the launch fails with this message instead of a
		// forwarder serve would refuse to start.
		return nil, fmt.Errorf(
			"the container network's gateway %s is not an address the forwarder may bind; reconfigure the runtime's bridge to a private range, or bind the model server to an address the container can reach",
			gateway)
	}
	// The server is loopback-only (or down). Find the loopback address that
	// actually answers, in the URL's own order first, so the forwarder
	// targets the interface the server really bound: a `localhost` URL on a
	// host that resolves it to ::1 must forward to ::1, not 127.0.0.1.
	targets := relayModelForwarderDedup([]string{host, "127.0.0.1", "::1"})
	for _, target := range targets {
		if deps.probe(target, port) {
			return &relayModelForwarderResult{Forward: true, Bind: gateway, TargetHost: target, TargetPort: port}, nil
		}
	}
	return nil, fmt.Errorf(
		"the model server is not reachable on loopback port %d (tried %s); start it, or bind it to an address the container can reach",
		port, strings.Join(targets, ", "))
}

// relayModelForwarderHostIsLoopback mirrors isLoopbackHost in
// bin/lib/local-model-endpoint.js: `localhost`, any 127.x.x.x and ::1.
func relayModelForwarderHostIsLoopback(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// relayModelForwarderBindLegal is the Go mirror of legalForwarderBind in
// bin/lib/local-model-forwarder.js: neither wildcard, and nothing outside the
// private ranges (loopback included, as the endpoint rewriter counts it).
func relayModelForwarderBindLegal(addr string) bool {
	a := strings.Trim(strings.ToLower(strings.TrimSpace(addr)), "[]")
	if a == "0.0.0.0" || a == "::" {
		return false
	}
	if ip := net.ParseIP(a); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	return false
}

// relayModelForwarderAddressOnHost reports whether addr is one of this host's
// interface addresses, as addressOnHost in the helper does.
func relayModelForwarderAddressOnHost(addr string, addrs func() ([]net.Addr, error)) (bool, error) {
	ip := net.ParseIP(strings.Trim(strings.TrimSpace(addr), "[]"))
	if ip == nil {
		return false, fmt.Errorf("gateway address %q is not an IP", addr)
	}
	list, err := addrs()
	if err != nil {
		return false, err
	}
	for _, a := range list {
		if netIP, ok := a.(*net.IPNet); ok && netIP.IP.Equal(ip) {
			return true, nil
		}
	}
	return false, nil
}

// relayModelForwarderDedup keeps the first occurrence of each entry, in order.
func relayModelForwarderDedup(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// relayModelForwarderName is the detached forwarder container's name: one per
// relay instance, so the launch that starts it — and the next one, cleaning
// up after a launcher killed without cleanup — can remove it by name.
func relayModelForwarderName(instance string) string {
	return "hive-model-forwarder-" + InstanceName(instance)
}

// relayModelForwarderRun is a forwarder this launch started: port is where it
// listens for the container (the endpoint helper's third argument).
type relayModelForwarderRun struct {
	port       int
	bind       string
	targetHost string
	targetPort int
}

// startModelForwarder runs the #25178 plan for rawURL and, when it says so,
// starts the gateway forwarder: the image's own
// /usr/local/bin/lib/local-model-forwarder.js --serve, detached, on the host
// network — the same network position the Justfile's host-run forwarder has
// (it must bind the container bridge's gateway address and reach the host's
// loopback; never the relay container itself, which stays on the bridge). It
// returns nil when no forwarder is needed.
//
// The forwarder authenticates every connection with key, the relay's model
// server key (the helper answers 401 to a first request without it, and never
// dials the model server for it): the gateway is reachable from every
// container on the bridge and, under the weak host model, from LAN peers, so
// a loopback-only server must not appear there unauthenticated. With no key
// the launch fails closed instead of starting a forwarder. The key reaches
// the forwarder container as a name-only -e (HIVE_LOCAL_MODEL_KEY), never in
// argv. The container is recorded on st so
// cleanup removes it with the relay's own; the helper's parent-death watch is
// inert inside a container (its parent is the container's init), so a
// launcher killed without cleanup is swept by the next launch of the instance.
func (p *relayLaunchPlan) startModelForwarder(ctx context.Context, rawURL, key string, st *relayLaunchStaging) (*relayModelForwarderRun, error) {
	decision, err := relayModelForwarderPlanner(ctx, rawURL, p.runtime, relayModelForwarderDeps{
		platform:  runtime.GOOS,
		gatewayOf: p.modelForwarderGateway,
		addrs:     net.InterfaceAddrs,
		probe:     relayModelForwarderProbe,
	})
	if err != nil {
		return nil, err
	}
	if decision == nil || !decision.Forward {
		return nil, nil
	}
	if key == "" {
		return nil, errors.New(relayModelForwarderNoKeyError)
	}
	p.env.set(relayModelForwarderKeyEnv, key)
	name := relayModelForwarderName(p.cfg.Name)
	// Remove a leftover forwarder of this instance from a launch that was
	// killed without cleanup: it owns the name this launch wants.
	_, _ = relayRuntimeOutput(context.Background(), p.env.environ(), p.runtime, "rm", "-f", name)
	argv := relayHelperArgv(relayHelperSpec{
		runtime: p.runtime, rootless: p.rootless, image: p.image,
		uid: os.Getuid(), gid: os.Getgid(),
		entrypoint:  "node",
		name:        name,
		hostNetwork: true,
		detached:    true,
		envArgs:     []string{relayModelForwarderKeyEnv},
		args: []string{
			"/usr/local/bin/lib/local-model-forwarder.js", "--serve",
			"--bind", decision.Bind,
			"--target-host", decision.TargetHost,
			"--target-port", strconv.Itoa(decision.TargetPort),
		},
	})
	if _, err := relayRuntimeOutput(ctx, p.env.environ(), argv...); err != nil {
		return nil, fmt.Errorf("start the local model gateway forwarder: %w", err)
	}
	// Wait (bounded) for the forwarder's port line, the handshake the
	// Justfile polls the forwarder's output file for; one that cannot bind
	// exits on its own, so its logs name the failure.
	port := 0
	for i := 0; i < relayModelForwarderStartPolls && ctx.Err() == nil; i++ {
		logs, _ := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "logs", name)
		if m := relayModelForwarderPortRe.FindStringSubmatch(strings.TrimSpace(logs)); m != nil {
			port, _ = strconv.Atoi(m[1])
			break
		}
		state, _ := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "inspect", "-f", "{{.State.Running}}", name)
		if strings.TrimSpace(state) != "true" {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(relayModelForwarderPollInterval):
		}
	}
	if port <= 0 || port > 65535 {
		logs, _ := relayRuntimeOutput(context.Background(), p.env.environ(), p.runtime, "logs", name)
		_, _ = relayRuntimeOutput(context.Background(), p.env.environ(), p.runtime, "rm", "-f", name)
		detail := strings.Join(strings.Fields(strings.TrimSpace(logs)), " ")
		if len(detail) > relayModelForwarderLogDetailMax {
			detail = detail[:relayModelForwarderLogDetailMax]
		}
		if detail == "" {
			detail = "no port line and no error output"
		}
		return nil, fmt.Errorf("the local model gateway forwarder did not start: %s", detail)
	}
	st.forwarderContainer = name
	return &relayModelForwarderRun{
		port:       port,
		bind:       decision.Bind,
		targetHost: decision.TargetHost,
		targetPort: decision.TargetPort,
	}, nil
}

// modelForwarderGateway resolves the runtime's default-network gateway
// address, mirroring defaultGatewayOf in the helper: docker's `bridge`
// network, podman's `podman` (older releases called it `bridge`).
func (p *relayLaunchPlan) modelForwarderGateway(ctx context.Context) (string, error) {
	networks := []string{"bridge"}
	if p.runtime == "podman" {
		networks = []string{"podman", "bridge"}
	}
	for _, network := range networks {
		out, err := relayRuntimeOutput(ctx, p.env.environ(), p.runtime, "network", "inspect", network, "--format", "{{(index .IPAM.Config 0).Gateway}}")
		gateway := strings.Trim(strings.TrimSpace(out), "[]")
		if err == nil && gateway != "" && net.ParseIP(gateway) != nil {
			return gateway, nil
		}
	}
	return "", errors.New("no default-network gateway")
}

// relayModelForwarderProbe answers whether host:port accepts a TCP connection
// within the probe timeout, as tcpReachable in the helper does.
func relayModelForwarderProbe(host string, port int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), relayModelForwarderProbeTimeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
