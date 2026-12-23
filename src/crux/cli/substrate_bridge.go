package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/sandbox/substratebridge"
)

// SubstrateBridgeCommand is the subcommand a Substrate actor's container
// runs as its entrypoint — the default `bridge_command` of the Agent
// Substrate runtime (ADR-0026 phase 2, hivecommons/hive#26155):
//
//	crux substrate-bridge [-listen [HOST]:PORT] [-workspace DIR]
//
// It serves the substratebridge Handler — /healthz, PUT and GET /workspace,
// POST /run — until the context ends, and hive drives the kick through it
// over the atenet-router mTLS CONNECT tunnel. The actor template exports
// HIVE_SUBSTRATE_BRIDGE_PORT (sandbox.substrate.bridge_port), which names
// the port -listen defaults to. Unlike job-bridge there is no bearer token:
// the router is the only way in and it admits only allowlisted SPIFFE
// identities, so a request the router did not tunnel never reaches the
// bridge. It needs no runtime, work dir or definitions, so Env.Run routes
// it before any of those are resolved.
const SubstrateBridgeCommand = "substrate-bridge"

// substrateBridgePortEnv is the variable the actor template sets the
// configured bridge port in (crux/sandbox/substrate_spec.go).
const substrateBridgePortEnv = "HIVE_SUBSTRATE_BRIDGE_PORT"

func (e *Env) cmdSubstrateBridge(ctx context.Context, args []string) int {
	port := substratebridge.DefaultPort
	if v := strings.TrimSpace(os.Getenv(substrateBridgePortEnv)); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p <= 0 || p > 65535 {
			fmt.Fprintf(e.Stderr, "crux: substrate-bridge: $%s %q is not a port\n", substrateBridgePortEnv, v)
			return ExitUsage
		}
		port = p
	}
	fs := e.subFlags(SubstrateBridgeCommand)
	listen := fs.String("listen", fmt.Sprintf(":%d", port), "address to serve the bridge on ($"+substrateBridgePortEnv+" names the default port)")
	workspace := fs.String("workspace", substratebridge.DefaultWorkspace, "directory the workspace is pushed into and pulled out of")
	if code, ok := parseSub(fs, args); !ok {
		return code
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(e.Stderr, "crux: substrate-bridge:", err)
		return ExitError
	}
	defer ln.Close()
	fmt.Fprintf(e.Stdout, "substrate bridge serving on %s\n", ln.Addr())
	// Hive bounds the kick itself (the kick timeout ends the /run request),
	// so the handler takes no run timeout of its own.
	if err := substratebridge.Serve(ctx, ln, &substratebridge.Handler{Workspace: *workspace}); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(e.Stderr, "crux: substrate-bridge:", err)
		return ExitError
	}
	return ExitOK
}
