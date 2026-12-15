// Package conformance turns the Crux platform contract's requirements into a
// suite that any crux.Runtime backend can run (hivecommons/hive#24097, part of
// the rossoctl backends RFC hivecommons/hive#24095).
//
// The contract (hivecommons/crux docs/platform-primitives.md) lists R1 to R52.
// For each one the suite reports pass, gap or n/a with the evidence behind
// the verdict. Evidence comes from two places:
//
//   - Probes: checks the suite runs against the backend's crux.Runtime surface
//     itself, using fixture agents the backend defines (see Fixtures). A probe
//     needs no live CLI, so it runs hermetically in a unit test.
//   - Declarations: what the backend's author claims for a requirement, with
//     references (source files and symbols, documents) that Target.VerifyRef
//     checks. "Planned" is not evidence: a pass declared without a verifiable
//     reference is reported as a gap.
//
// A requirement with neither a passing probe nor a verified declaration is a
// gap. A failing probe is a gap whatever the declaration says.
package conformance

// ContractVersion is the version of the Crux platform contract this catalog
// was written against. Bump it, and the catalog, with the contract.
const ContractVersion = "1.0"

// Requirement is one MUST clause of the contract.
type Requirement struct {
	// ID is the contract's identifier, "R1" to "R52".
	ID string
	// Section is the contract section the clause sits in, e.g. "4.1".
	Section string
	// Title is a one-line summary of the clause.
	Title string
	// Priority marks the requirements the RFC scores first: R1 to R4, R10 to
	// R14, R16 to R18 and R43 to R52, where a rossoctl backend differs most.
	Priority bool
}

// Requirements is the contract's requirement list in ID order.
func Requirements() []Requirement {
	return append([]Requirement(nil), requirements...)
}

// Lookup returns the requirement with the given ID.
func Lookup(id string) (Requirement, bool) {
	for _, r := range requirements {
		if r.ID == id {
			return r, true
		}
	}
	return Requirement{}, false
}

var requirements = []Requirement{
	{"R1", "4.1", "Every run starts with no conversation history from an earlier run", true},
	{"R2", "4.1", "CLI persistent memory is drained to draft knowledge, then wiped, before the clear", true},
	{"R3", "4.1", "A resume run can skip the clear", true},
	{"R4", "4.1", "Context lives with the project; an agent is recoverable by a clean restart", true},
	{"R5", "4.2", "Named prompt template per agent, rendered per run; HIVE_REPO(S) exported", false},
	{"R6", "4.2", "Repository scope in a prompt authorizes only; it never clones or provisions", false},
	{"R7", "4.2", "AGENTS.md (nearest wins) and named skills are prepended to the prompt", false},
	{"R8", "4.2", "Backend-specific prompt additions are applied at delivery", false},
	{"R9", "4.2", "Large prompts do not block other agents or the runtime", false},
	{"R10", "4.3", "Real coding-agent CLIs are driven, not only inference endpoints", true},
	{"R11", "4.3", "Delivery to one agent is exclusive; a restart mid-delivery abandons it", true},
	{"R12", "4.3", "Each run's output is archived as its own log", true},
	{"R13", "4.3", "Agents are defined declaratively", true},
	{"R14", "4.3", "The permission mode is enforced by the platform", true},
	{"R15", "4.4", "Agents are supervised: start, observe, nudge, stop, recover", false},
	{"R16", "4.5", "Runs can execute from a pinned checkout in a sandbox with a real exit code", true},
	{"R17", "4.5", "Agents hold no credentials; policy is enforced at the tool boundary", true},
	{"R18", "4.5", "A sandbox fails closed", true},
	{"R19", "4.6", "Agent step output is validated against a driver-supplied schema", false},
	{"R20", "4.6", "Human gates: a recorded human decision before work continues", false},
	{"R21", "4.6", "Command log, turn signals, saved run record, audited restart, replay after disconnect", false},
	{"R22", "4.7", "Supervision is a reconciler that observes the truth and classifies panes", false},
	{"R23", "4.7", "A second-model trajectory review is possible", false},
	{"R24", "4.7", "Each agent's memory and CPU are bounded", false},
	{"R25", "4.8", "Inference is routed and authenticated per agent", false},
	{"R26", "4.9", "Every action is written to an append-only, tamper-evident record", false},
	{"R27", "4.9", "External writes are recorded before and after they happen", false},
	{"R28", "4.9", "Egress is controllable", false},
	{"R29", "4.9", "The platform checks the containment it assumes", false},
	{"R30", "4.9", "Runtime-collected secrets are encrypted at rest", false},
	{"R31", "4.9", "Git identity is scoped per lane", false},
	{"R32", "4.9", "Session taint is observed", false},
	{"R33", "4.9", "Agent-authored issue and comment content is validated", false},
	{"R34", "4.10", "Skills are named, versioned and shareable", false},
	{"R35", "4.10", "A read-only, task-scoped tool surface is exposed to agents", false},
	{"R36", "4.10", "Agent text output is parseable into typed items", false},
	{"R37", "4.11", "The runtime is reachable three ways with the same semantics", false},
	{"R38", "4.11", "Durable, forge-neutral events and work lanes survive restarts", false},
	{"R39", "4.11", "Operators without a shell can read the runtime's state", false},
	{"R40", "4.11", "The runtime emits OpenTelemetry spans and kick metrics", false},
	{"R41", "4.12", "A candidate supplies an inventory of every Crux surface Hive uses", false},
	{"R42", "4.12", "Anything Hive relies on that is missing from the list still binds", false},
	{"R43", "4.6A", "Agent traffic is TLS-intercepted and policy applies per request", true},
	{"R44", "4.6A", "Request policy is deny by default", true},
	{"R45", "4.6A", "GraphQL is inspected by mutation; unknown mutations are refused", true},
	{"R46", "4.6A", "The proxy knows each connection's agent and applies its scope", true},
	{"R47", "4.6A", "Write surfaces are enforced, with write counters and a lane write guard", true},
	{"R48", "4.6A", "Outbound content is checked before it leaves", true},
	{"R49", "4.6A", "The proxy carries inference traffic without exposing the key", true},
	{"R50", "4.6A", "Every refusal says why; violations and tunnelled egress are audited", true},
	{"R51", "4.6A", "Egress is redirected to the proxy; plain forwarding is guarded", true},
	{"R52", "4.6A", "The policy extends to other forges without weakening deny by default", true},
}
