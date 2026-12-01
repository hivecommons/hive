package sandbox

import (
	"errors"
	"fmt"
	"strings"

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
