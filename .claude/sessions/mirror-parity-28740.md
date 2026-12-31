# mirror-parity-28740 (#28740)
Finished the wire-mirror parity gate from #28740 (after #28762 and #29033):
registered the contribute-registration pair (hivectl registrationRequest vs
dashboard contributeRegisterRequest, both named out of anonymous structs),
the two relay-status.json decoder families against the declared schema owner
RelayStatus, the six json-tagged crux/api sidecar mirrors, and the two new
heartbeat protocol pairs; added the spoke-side HeartbeatProtocol /
HeartbeatProtocolAck types and the always-nil Protocol fields on the spoke
payload and response, which clears the last two baseline entries.
Deliberately NOT folded into the registry: the four crux mirrors whose
originals carry no json tags (PauseCausation, ResumeHandle,
StartFailureSnapshot, PauseTransition) — they stay gated by Go field-name
parity in crux/api/mirror_parity_test.go, which is the right check for
in-memory originals.
The allowlist baseline was computed with a Python re-implementation of the
gate's go/ast extraction (outer json tag per top-level field); the Go test
itself was not run locally (AGENTS.md: CI is the verdict).
