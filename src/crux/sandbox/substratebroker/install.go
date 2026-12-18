package substratebroker

import (
	"sync/atomic"
	"time"
)

// Install is hive's running broker, published at boot when the global
// agent_sandbox.substrate.broker block configures one. Kicks of opted-in
// agents read it to register their actor and build its EgressPolicy rule.
type Install struct {
	Registry *Registry
	// Host and Port are what the actor dials; Audience is the one the
	// broker requires; TokenLifetime is what hive asks atenet-egress for.
	Host          string
	Port          int
	Audience      string
	TokenLifetime time.Duration
	// Atespaces are the atespaces the broker accepts tokens from.
	Atespaces []string
}

var current atomic.Pointer[Install]

// SetInstall publishes (nil withdraws) hive's broker. It is process-local:
// kicks in a sidecar runtime process see none and run phase 2.
func SetInstall(in *Install) { current.Store(in) }

// CurrentInstall returns the running broker, or nil.
func CurrentInstall() *Install { return current.Load() }
