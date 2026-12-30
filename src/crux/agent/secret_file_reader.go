package agent

import (
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/keystore"
)

// crux/config is the stdlib-only leaf (docs/MODULE.md), so it cannot import
// crux/keystore for the one read every ResolveAPIKey in it makes (crux#550).
// This package — the one every in-process binary and every host runtime
// links, in-process or sidecar — installs the keystore reader at process
// start instead, beside the other cross-package hooks its init wiring plugs
// into config (manager_sandbox.go). keystore.ReadFile on a plaintext file
// with no active provider passes it through, so behaviour is unchanged for
// plaintext key files; the sealed-at-rest path keeps working; and a process
// that never links this package gets config's fail-closed refusal rather
// than a raw read.
func init() {
	config.SetSecretFileReader(keystore.ReadFile)
}
