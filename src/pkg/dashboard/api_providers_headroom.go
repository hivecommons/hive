package dashboard

import (
	"net/http"
	"reflect"
	"sort"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/rotation"
)

// handleProvidersHeadroom serves GET /api/providers/headroom: the last known
// per-provider headroom snapshot from the rotation manager (RFC #3958).
// Write-tier only (viewerHasWriteAccess, #20969): headroom exposes
// subscription usage and the signed-in accounts. Read-only, anonymous and
// unverified owner claims are refused. When rotation is disabled (nil manager) it reports enabled=false
// with an empty provider list rather than erroring.
func (s *Server) handleProvidersHeadroom(w http.ResponseWriter, r *http.Request) {
	if !viewerHasWriteAccess(r) {
		jsonError(w, "write access required", http.StatusForbidden)
		return
	}
	if s.deps == nil {
		jsonResponse(w, rotation.HeadroomResponse{Providers: []rotation.Headroom{}, Enabled: false, Readings: false})
		return
	}
	// One runtime snapshot per request feeds both groupings (#20890).
	routes := s.refreshAgentRoutes()
	backends := make(map[string]string, len(routes))
	for name, r := range routes {
		backends[name] = r.Backend
	}
	usedBy := s.usageProvidersUsedBy(backends)
	spend := s.gatewaySpend(backends)
	// The route is write-tier only; the check is repeated so the identity
	// can never ride along if this gate changes.
	// Only identities already resolved are attached: serving readings never
	// reads credentials or calls GitHub (GET /api/agents/identity does).
	var accounts map[string]accountIdentity
	if viewerHasWriteAccess(r) {
		if snap := s.cachedAccountIdentities(r.Context(), false); snap != nil {
			accounts = copyAccountIdentities(snap.providers)
		}
	}
	if !headroomReporterDisabled(s.deps.RotationMgr) {
		resp := s.deps.RotationMgr.HeadroomResponse()
		resp.Enabled = true
		resp.Readings = true
		jsonResponse(w, headroomWithUsers{resp, usedBy, spend, accounts})
		return
	}
	if !headroomReporterDisabled(s.deps.HeadroomPublisher) {
		resp := s.deps.HeadroomPublisher.HeadroomResponse()
		resp.Enabled = false
		resp.Readings = len(resp.Providers) > 0
		jsonResponse(w, headroomWithUsers{resp, usedBy, spend, accounts})
		return
	}
	jsonResponse(w, headroomWithUsers{rotation.HeadroomResponse{Providers: []rotation.Headroom{}, Enabled: false, Readings: false}, usedBy, spend, accounts})
}

// headroomWithUsers adds used_by to the headroom response: for each provider,
// the enabled agents whose backend spends its plan. The owner's usage gauge
// shows one row per provider in it.
type headroomWithUsers struct {
	rotation.HeadroomResponse
	UsedBy map[string][]string `json:"used_by"`
	// GatewaySpend is, per configured gateway with enabled agents, their
	// estimated spend at the gateway's prices, with the models whose price is
	// unknown listed instead of counted. Gateways have no plan to measure, so
	// the gauge shows dollars for them, not a dial.
	GatewaySpend []gatewaySpendRow `json:"gateway_spend,omitempty"`
	// Accounts is, per provider, the account the hive is signed in with
	// (login and stable id, never a credential; #20897). Present only for
	// write-access viewers.
	Accounts map[string]accountIdentity `json:"accounts,omitempty"`
}

// usageProvidersUsedBy groups the enabled agents, given as name to effective
// backend (enabledAgentEffectiveBackends), by the provider whose plan that
// backend spends (rotation.UsageProviderForBackend), names sorted. Agents on
// a backend no provider is known for are left out.
func (s *Server) usageProvidersUsedBy(backends map[string]string) map[string][]string {
	usedBy := map[string][]string{}
	if s.deps == nil || s.deps.Config == nil {
		return usedBy
	}
	configured := s.deps.Config.Governor.Rotation.Providers
	for name, backend := range backends {
		if provider := rotation.UsageProviderForBackend(backend, configured); provider != "" {
			usedBy[provider] = append(usedBy[provider], name)
		}
	}
	for provider := range usedBy {
		sort.Strings(usedBy[provider])
	}
	return usedBy
}

// agentRoute is where one enabled agent actually launches: the backend and
// model after the runtime's per-agent overrides.
type agentRoute struct {
	Backend string
	Model   string
}

// enabledAgentRoutes maps each enabled agent to the backend and model it
// launches with: the runtime's per-agent override, else the runtime's copy of
// its configured value (the launcher's effectiveBackend rule, and the value
// the "agent started" audit logs), falling back to the saved config for an
// agent the runtime does not know. The saved config alone is wrong after a
// restart: a dashboard backend switch is restored at boot as a runtime
// override while the config keeps the old backend (#20890, #20934). It reads
// one locked AllStatuses snapshot, so a concurrent switch never races the
// read and a sidecar runtime costs one round-trip.
func (s *Server) enabledAgentRoutes() map[string]agentRoute {
	routes := map[string]agentRoute{}
	if s.deps == nil || s.deps.Config == nil {
		return routes
	}
	var procs map[string]*crux.Process
	if s.deps.AgentMgr != nil {
		procs = s.deps.AgentMgr.AllStatuses()
	}
	for name, agent := range s.deps.Config.EnabledAgents() {
		routes[name] = agentRoute{
			Backend: effectiveBackendFromSnapshot(procs[name], agent.Backend),
			Model:   effectiveModelFromSnapshot(procs[name], agent.Model),
		}
	}
	return routes
}

// enabledAgentEffectiveBackends maps each enabled agent to its effective
// backend (see enabledAgentRoutes).
func (s *Server) enabledAgentEffectiveBackends() map[string]string {
	backends := map[string]string{}
	for name, r := range s.enabledAgentRoutes() {
		backends[name] = r.Backend
	}
	return backends
}

// effectiveModelFromSnapshot is effectiveBackendFromSnapshot for the model:
// override, then the runtime's configured model, then the saved config.
func effectiveModelFromSnapshot(proc *crux.Process, configured string) string {
	if proc == nil {
		return configured
	}
	if proc.ModelOverride != "" {
		return proc.ModelOverride
	}
	if proc.Config.Model != "" {
		return proc.Config.Model
	}
	return configured
}

// effectiveBackendFromSnapshot applies the launcher's rule to a runtime
// snapshot: the override wins, then the runtime's configured backend, then
// configured (the saved config) when there is no snapshot or it names none.
func effectiveBackendFromSnapshot(proc *crux.Process, configured string) string {
	if proc == nil {
		return configured
	}
	if proc.BackendOverride != "" {
		return proc.BackendOverride
	}
	if proc.Config.Backend != "" {
		return proc.Config.Backend
	}
	return configured
}

func headroomReporterDisabled(reporter interface{}) bool {
	if reporter == nil {
		return true
	}
	v := reflect.ValueOf(reporter)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}
