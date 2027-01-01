package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	WriteOpFleetAutonomyLevel = "fleet.autonomy_level"
	WriteOpPlanPropose        = "plan.propose"
	WriteOpPlanApprove        = "plan.approve"
	WriteOpPlanReject         = "plan.reject"
	WriteOpFeatureSettings    = "governor.feature_settings"
)

func fleetWriteOps() []WriteOp {
	return []WriteOp{
		fleetAutonomyLevelOp{},
		planProposeOp{},
		planApproveOp{},
		planRejectOp{},
		featureSettingsOp{},
	}
}

type fleetAutonomyLevelOp struct{}
type planProposeOp struct{}
type planApproveOp struct{}
type planRejectOp struct{}
type featureSettingsOp struct{}

func (fleetAutonomyLevelOp) Name() string { return WriteOpFleetAutonomyLevel }
func (fleetAutonomyLevelOp) Description() string {
	return "Set the hive autonomy level through PUT /api/packs/level with a capability preview."
}
func (fleetAutonomyLevelOp) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"level": map[string]any{"type": "integer", "minimum": config.MinACMMLevel, "maximum": config.MaxACMMLevel}}, "required": []string{"level"}, "additionalProperties": false}
}
func (fleetAutonomyLevelOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	level, err := intArg(args, "level")
	if err != nil {
		return WritePreview{}, err
	}
	if level < config.MinACMMLevel || level > config.MaxACMMLevel {
		return WritePreview{}, fmt.Errorf("level must be %d-%d", config.MinACMMLevel, config.MaxACMMLevel)
	}
	pack, err := config.ACMMPackByLevel(level)
	if err != nil {
		return WritePreview{}, err
	}
	agents := make([]map[string]any, 0, len(pack.Agents))
	var widened []string
	for _, a := range pack.Agents {
		if a.Hidden {
			continue
		}
		authority := capabilityForMode(a.Mode)
		agents = append(agents, map[string]any{"name": a.Name, "mode": a.Mode, "authority": authority, "on_demand": a.OnDemand})
		if capabilityWidens(a.Mode) {
			widened = append(widened, fmt.Sprintf("%s: %s", a.Name, authority))
		}
	}
	disclosure := "No widening detected in the target pack's agent authority."
	if len(widened) > 0 {
		disclosure = "Widening: the target level permits broader repository authority for " + strings.Join(widened, "; ") + ". Effects such as opened or merged pull requests do not unwind when the level is lowered."
	}
	effects := []string{
		fmt.Sprintf("Set the hive ACMM/autonomy level to L%d (%s).", level, pack.Name),
		"Apply the level pack, reconciling managed agents, visibility, mode files, and pack-owned governor cadences through Hive's existing handler.",
		"Use the hive's own readiness endpoints before confirming if the operator needs current fitness evidence.",
	}
	return WritePreview{Operation: WriteOpFleetAutonomyLevel, Summary: fmt.Sprintf("Set hive autonomy level to L%d", level), Target: fmt.Sprintf("fleet autonomy level L%d", level), Request: WriteRequest{Method: http.MethodPut, Path: "/api/packs/level", Body: map[string]any{"level": level}}, Effects: effects, WideningDisclosure: disclosure, ConfirmationMessage: fmt.Sprintf("Confirm setting hive autonomy level to L%d (%s).", level, pack.Name), Details: map[string]any{"level": level, "pack": pack.Name, "description": pack.Description, "agents": agents, "governor": pack.Governor}}, nil
}

func (planProposeOp) Name() string { return WriteOpPlanPropose }
func (planProposeOp) Description() string {
	return "Propose a draft plan through POST /api/plan/from-issue. Give a title, or name an issue the hive already tracks by url or by repo and number."
}
func (planProposeOp) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"repo": stringSchema(), "number": map[string]any{"type": "integer", "minimum": 1}, "url": stringSchema(), "title": stringSchema(), "body": stringSchema()}, "required": []string{}, "additionalProperties": false}
}
func (planProposeOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	body := map[string]any{}
	for _, key := range []string{"repo", "url", "title", "body"} {
		if v := stringArg(args, key); v != "" {
			body[key] = v
		}
	}
	number, hasNumber, err := optionalIntArg(args, "number")
	if err != nil {
		return WritePreview{}, err
	}
	if hasNumber {
		if number <= 0 {
			return WritePreview{}, fmt.Errorf("number must be a positive integer")
		}
		body["number"] = number
	}
	title, _ := body["title"].(string)
	repo, _ := body["repo"].(string)
	issueURL, _ := body["url"].(string)
	// An untitled proposal is resolved by the endpoint from the issues the
	// hive already tracks, by url or by repo and number.
	if title == "" && issueURL == "" && (repo == "" || !hasNumber) {
		return WritePreview{}, fmt.Errorf("plan proposal requires a title, an issue url, or a repo and number")
	}
	target := title
	switch {
	case target != "":
	case repo != "" && hasNumber:
		target = fmt.Sprintf("%s#%d", repo, number)
	default:
		target = issueURL
	}
	return WritePreview{Operation: WriteOpPlanPropose, Summary: "Propose draft plan for " + target, Target: target, Request: WriteRequest{Method: http.MethodPost, Path: "/api/plan/from-issue", Body: body}, Effects: []string{"Mint or reuse a draft epic for the issue.", "May queue or kick the architect to decompose the draft.", "Does not release child work until a plan is approved."}, WideningDisclosure: "No direct authority widening: proposal creates draft planning state only. Hive may refuse below ACMM L5 or on critical ioscan findings.", ConfirmationMessage: "Confirm proposing a draft plan for " + target + ".", Details: body}, nil
}

func (planApproveOp) Name() string { return WriteOpPlanApprove }
func (planApproveOp) Description() string {
	return "Approve a draft plan through POST /api/plan/{epicID}/approve."
}
func (planApproveOp) InputSchema() map[string]any { return epicSchema() }
func (planApproveOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	epicID, err := epicIDArg(args)
	if err != nil {
		return WritePreview{}, err
	}
	return WritePreview{Operation: WriteOpPlanApprove, Summary: "Approve plan " + epicID, Target: epicID, Request: WriteRequest{Method: http.MethodPost, Path: "/api/plan/" + url.PathEscape(epicID) + "/approve"}, Effects: []string{"Release the plan's children through Hive's Ready() gate.", "May advance a held plan lease; Hive returns a conflict if lease release fails.", "May mirror the approved checklist to the source issue when configured."}, WideningDisclosure: "Widening: approving a plan can release child work to agents.", ConfirmationMessage: "Confirm approving plan " + epicID + ".", Details: map[string]any{"epic_id": epicID}}, nil
}

func (planRejectOp) Name() string { return WriteOpPlanReject }
func (planRejectOp) Description() string {
	return "Reject a plan through POST /api/plan/{epicID}/reject."
}
func (planRejectOp) InputSchema() map[string]any { return epicSchema() }
func (planRejectOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	epicID, err := epicIDArg(args)
	if err != nil {
		return WritePreview{}, err
	}
	return WritePreview{Operation: WriteOpPlanReject, Summary: "Reject plan " + epicID, Target: epicID, Request: WriteRequest{Method: http.MethodPost, Path: "/api/plan/" + url.PathEscape(epicID) + "/reject"}, Effects: []string{"Return the plan to draft state and re-gate its children.", "Reset any implement-stage run lease back to plan review."}, WideningDisclosure: "No widening: rejection narrows execution by re-gating plan children.", ConfirmationMessage: "Confirm rejecting plan " + epicID + ".", Details: map[string]any{"epic_id": epicID}}, nil
}

func (featureSettingsOp) Name() string { return WriteOpFeatureSettings }
func (featureSettingsOp) Description() string {
	return "Update governor feature settings through PUT /api/config/governor/features. This includes workflow-run approval (governor.ci: ciAutoApproveWorkflows, ciAutoApproveWorkflowActors), the shared-CI rerun sweep (shared_ci_rerun.enabled: sharedCiRerunEnabled), the planning-engine selector (runs.engine: runsEngine, spektacular by default with openspec and speckit optional, plus their runs.openspec / runs.speckit blocks through openspecEnabled, openspecBinary, openspecPollIntervalS, speckitEnabled, speckitBinary and speckitPollIntervalS), the consolidator's stack-carried recognition (consolidator.stack_prs.enabled: consolidatorStackPRsEnabled) and write-back containment's unsolicited knobs (writeback.unsolicited: writebackMinLevel, writebackRequireLabels, writebackBackfill) and Ask Hive (ask.enabled: askEnabled, ask.mode: askMode); the per-kind overrides have their own operation, writeback.kind_policy."

}
func (featureSettingsOp) InputSchema() map[string]any {
	props := map[string]any{}
	for _, name := range boolFeatureFields() {
		props[name] = map[string]any{"type": "boolean"}
	}
	for _, name := range intFeatureFields() {
		props[name] = map[string]any{"type": "integer"}
	}
	for _, name := range stringFeatureFields() {
		props[name] = stringSchema()
	}
	props["triageSpecLabels"] = map[string]any{"type": "array", "items": stringSchema()}
	props["triageFixLabels"] = map[string]any{"type": "array", "items": stringSchema()}
	// governor.ci (Settings → Features → Auto-merge → Workflow approval).
	props["ciAutoApproveWorkflows"] = map[string]any{"type": "boolean", "description": "governor.ci.auto_approve_workflows: approve the workflow runs GitHub holds behind \"Approve and run\" on trusted PR heads (default true)."}
	props["ciAutoApproveWorkflowActors"] = map[string]any{"type": "string", "description": "governor.ci.auto_approve_workflow_actors as a comma-separated list of GitHub logins trusted besides the hive's App and dashboard-approved heads; blank restores the default (dependabot[bot], renovate[bot]), \"none\" trusts neither."}
	props["runsEngine"] = map[string]any{"type": "string", "description": "runs.engine: the planning engine that observes spec and plan documents (spektacular by default; openspec and speckit are optional selections whose own runs.<engine>.enabled block must also be on). Blank restores the default. Selecting an engine never changes another engine's block."}
	props["openspecEnabled"] = map[string]any{"type": "boolean", "description": "runs.openspec.enabled: install the OpenSpec stage observer when runsEngine is openspec. Default false; enabling it also turns on governor.work_source.run_stages."}
	props["openspecBinary"] = map[string]any{"type": "string", "description": "runs.openspec.binary: the openspec executable. Blank resolves openspec through PATH."}
	props["openspecPollIntervalS"] = map[string]any{"type": "integer", "minimum": 1, "description": "runs.openspec.poll_interval_s: seconds between status calls per active OpenSpec stage. Must be at least 1."}
	props["speckitEnabled"] = map[string]any{"type": "boolean", "description": "runs.speckit.enabled: install the Spec Kit stage observer when runsEngine is speckit. Default false; enabling it also turns on governor.work_source.run_stages."}
	props["speckitBinary"] = map[string]any{"type": "string", "description": "runs.speckit.binary: the specify executable. Blank resolves specify through PATH."}
	props["speckitPollIntervalS"] = map[string]any{"type": "integer", "minimum": 1, "description": "runs.speckit.poll_interval_s: seconds between status calls per active Spec Kit stage. Must be at least 1."}
	props["sharedCiRerunEnabled"] = map[string]any{"type": "boolean", "description": "shared_ci_rerun.enabled: re-run the failed jobs of PRs a [shared-ci] incident held red once it is over, or merge the base into the hive's own PRs when a merged build-file change closed it (default true; re-runs need Actions write on the App, which is optional)."}
	props["consolidatorStackPRsEnabled"] = map[string]any{"type": "boolean", "description": "consolidator.stack_prs.enabled: recognize the open PRs a maintainer's stack PR carries each enumeration, so the governor's skip rules and the runner-shutdown CI re-run can act on the carry (default true)."}
	// Ask Hive (Settings → Features → Ask Hive, #25134).
	props["askEnabled"] = map[string]any{"type": "boolean", "description": "ask.enabled: show the Ask Hive panel. Off by default on a self-hosted hive, on by default in hub mode on a hosted hive. false saves ask.enabled: false, which stays off. On a self-hosted hive with hub.tunnel on, Ask on (hub or direct mode) lets the hub ask as the owner's hub login over the tunnel."}
	props["askMode"] = map[string]any{"type": "string", "enum": []string{"off", "hub", "direct"}, "description": "ask.mode: off, hub (through the hub relay; no key on this hive) or direct (this hive's own Kapa.ai key, set in hive.yaml)."}
	// Issue claims (Settings → Features → Work intake & issue lifecycle).
	props["claimsNoEvidenceRelease"] = map[string]any{"type": "string", "description": "governor.claims.no_evidence_release_s as a duration such as 45m, from 5m to 24h: how long a relay contributor, a hive agent or a person may hold an issue with no pull request, commit or comment on it before the claim is released. Blank restores the default (30m), \"off\" turns the rule off. Applies at once, also to claims already held."}
	props["claimsNoEvidenceReleaseLarge"] = map[string]any{"type": "string", "description": "governor.claims.no_evidence_release_large_s as a duration such as 60m, from 5m to 24h: the no_evidence_release_s window for an item whose assigned task wears a large size label (size/l, size/xl, size/xxl), whose work legitimately runs longer before its first visible output. It reaches only a relay contributor's claim held through an assigned task; hive agent and person claims keep the plain window. Blank follows no_evidence_release_s; there is no \"off\" of its own. Applies at once, also to claims already held."}
	props["claimsIdleDraftRelease"] = map[string]any{"type": "string", "description": "governor.claims.idle_draft_release_s as a duration such as 90m, from 5m to 24h: how long a person's own draft pull request keeps their claim on its issue with no push to it and no comment by them, before the issue is offered to other workers. Blank restores the default (60m), \"off\" lets a draft keep the claim as long as it is open. Applies at once, also to claims already held."}
	props["otelHeaders"] = map[string]any{"type": "object", "additionalProperties": stringSchema()}
	props["rotationProviders"] = map[string]any{"type": "object"}
	props["rotationAgents"] = map[string]any{"type": "object", "additionalProperties": stringSchema()}
	props["otelSampleRatio"] = map[string]any{"type": "number", "minimum": 0, "maximum": 1}
	props["tracingSampleRatio"] = map[string]any{"type": "number", "minimum": 0, "maximum": 1}
	return map[string]any{"type": "object", "properties": props, "additionalProperties": false}
}
func (op featureSettingsOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	allowed := featureFieldSet(op.InputSchema())
	body := map[string]any{}
	var fields []string
	for k, v := range args {
		if !allowed[k] {
			return WritePreview{}, fmt.Errorf("unsupported feature setting %q", k)
		}
		body[k] = v
		fields = append(fields, k)
	}
	sort.Strings(fields)
	if len(fields) == 0 {
		return WritePreview{}, fmt.Errorf("at least one feature setting is required")
	}
	disclosure := featureDisclosure(args)
	return WritePreview{Operation: WriteOpFeatureSettings, Summary: "Update governor feature settings: " + strings.Join(fields, ", "), Target: "governor feature settings", Request: WriteRequest{Method: http.MethodPut, Path: "/api/config/governor/features", Body: body}, Effects: []string{"Persist the provided feature settings; omitted fields remain unchanged.", "Hive validates the same fields as the dashboard feature dialog."}, WideningDisclosure: disclosure, ConfirmationMessage: "Confirm updating governor feature settings: " + strings.Join(fields, ", ") + ".", Details: map[string]any{"fields": fields, "body": body}}, nil
}

func capabilityForMode(mode string) string {
	switch strings.ToUpper(strings.TrimSpace(mode)) {
	case "ISSUES_PRS_MERGE":
		return "may create issues, open pull requests, push branches, and merge on green CI"
	case "ISSUES_AND_PRS":
		return "may create issues, open pull requests, and push branches"
	case "ISSUES_ONLY":
		return "may create issues"
	default:
		return "advisory only; does not create issues, pull requests, pushes, or merges"
	}
}

func capabilityWidens(mode string) bool {
	switch strings.ToUpper(strings.TrimSpace(mode)) {
	case "ISSUES_ONLY", "ISSUES_AND_PRS", "ISSUES_PRS_MERGE":
		return true
	default:
		return false
	}
}

func featureDisclosure(args map[string]any) string {
	var warnings []string
	// Approving held workflow runs lets a PR head's workflow files run on
	// the repository's runners without a person's click.
	if v, ok := args["ciAutoApproveWorkflows"].(bool); ok && v {
		warnings = append(warnings, "ciAutoApproveWorkflows lets the hive approve held workflow runs on trusted PR heads, so their workflow files run on the repository's runners without a maintainer's click")
	}
	if v, ok := args["ciAutoApproveWorkflowActors"].(string); ok && !strings.EqualFold(strings.TrimSpace(v), "none") {
		warnings = append(warnings, "ciAutoApproveWorkflowActors sets whose PRs get held workflow runs approved; a trusted author covers every run on the head, whoever pushed it")
	}
	// The shared-CI rerun sweep re-runs failed jobs, or merges the base into
	// a hive-authored PR after a build-file fix, and comments on the PRs it
	// acted on (or, without Actions write, asks a maintainer to).
	if v, ok := args["sharedCiRerunEnabled"].(bool); ok && v {
		warnings = append(warnings, "sharedCiRerunEnabled lets the hive re-run failed jobs on PRs a shared-CI incident held red, or merge the base branch into its own PRs when a merged build-file change closed the incident, and leave a note on each")
	}
	for _, key := range []string{"ioscanEnabled", "checkpointSpecEnabled", "checkpointPlanEnabled", "checkpointImplementEnabled", "claimsEnabled"} {
		if v, ok := args[key].(bool); ok && !v {
			warnings = append(warnings, key+" disables a protection or coordination gate")
		}
	}
	for _, key := range []string{"autonomyAutoPromote", "spektacularEnabled", "spektacularHubExecutor", "runStages", "triageEnabled", "publicationEnabled", "extFlueEnabled", "extOmpEnabled", "mintEnabled", "formalEnabled"} {
		if v, ok := args[key].(bool); ok && v {
			warnings = append(warnings, key+" enables additional fleet behavior")
		}
	}
	// Write-back containment (writeback.unsolicited, Settings → Features →
	// Write-back containment): each of these lets the hive write to more
	// PRs and issues it was not asked to touch.
	if v, ok := args["writebackBackfill"].(bool); ok && v {
		warnings = append(warnings, "writebackBackfill lets the hive write unsolicited to PRs and issues created before it first saw the repository")
	}
	if v, ok := args["writebackRequireLabels"].(bool); ok && !v {
		warnings = append(warnings, "writebackRequireLabels off drops the review opt-in label requirement for unsolicited write-backs on other people's PRs")
	}
	if _, ok := args["writebackMinLevel"]; ok {
		warnings = append(warnings, "writebackMinLevel changes the ACMM floor for unsolicited write-backs (it raises per-kind floors, never lowers them; 0 restores the default)")
	}
	// Ask Hive (#25134): turning it on sends typed questions to Kapa.ai and,
	// on a self-hosted hive with hub.tunnel on, lets the hub ask as the
	// owner's hub login over the tunnel in hub or direct mode. Hub mode sends
	// questions through the hub relay.
	if v, ok := args["askEnabled"].(bool); ok && v {
		warnings = append(warnings, "askEnabled turns on Ask Hive: the questions people type, and their dashboard section label, are sent to Kapa.ai, an AI service; on a self-hosted hive with hub.tunnel on, the hub can then ask, and grant or withdraw Ask consent, as the owner's hub login over the tunnel, in hub or direct mode, and with no dashboard access list that login gets the owner role for Ask only")
	}
	// ask.mode is saved on its own: with ask.enabled already true, moving the
	// mode from off to hub or direct is what turns Ask on, so a mode-only
	// update gets the same tunnel disclosure as askEnabled: true.
	if v, ok := args["askMode"].(string); ok {
		mode := strings.ToLower(strings.TrimSpace(v))
		askOn, askSet := args["askEnabled"].(bool)
		// An explicit askEnabled: false in the same call turns Ask off, so
		// neither mode line applies: the call removes the authority.
		askOff := askSet && !askOn
		if mode == "hub" && !askOff {
			warnings = append(warnings, "askMode hub: questions go through the hub's Ask relay, authenticated with this hive's hub credential")
		}
		if (mode == "hub" || mode == "direct") && !askSet {
			warnings = append(warnings, "askMode "+mode+" turns on Ask Hive when ask.enabled is already saved true: the questions people type, and their dashboard section label, are sent to Kapa.ai, an AI service; on a self-hosted hive with hub.tunnel on, the hub can then ask, and grant or withdraw Ask consent, as the owner's hub login over the tunnel, in hub or direct mode, and with no dashboard access list that login gets the owner role for Ask only")
		}
	}
	if len(warnings) == 0 {
		return "No obvious authority widening detected from the provided feature fields."
	}
	sort.Strings(warnings)
	return "Widening/disclosure: " + strings.Join(warnings, "; ") + "."
}

func intArg(args map[string]any, key string) (int, error) {
	n, ok, err := optionalIntArg(args, key)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("%s is required", key)
	}
	return n, nil
}

func optionalIntArg(args map[string]any, key string) (int, bool, error) {
	switch v := args[key].(type) {
	case nil:
		return 0, false, nil
	case int:
		return v, true, nil
	case float64:
		if v != float64(int(v)) {
			return 0, true, fmt.Errorf("%s must be an integer", key)
		}
		return int(v), true, nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, true, fmt.Errorf("%s must be an integer", key)
		}
		return n, true, nil
	default:
		return 0, true, fmt.Errorf("%s must be an integer", key)
	}
}

func epicIDArg(args map[string]any) (string, error) {
	epicID := stringArg(args, "epic_id")
	if epicID == "" {
		epicID = stringArg(args, "epicID")
	}
	if epicID == "" {
		return "", fmt.Errorf("epic_id is required")
	}
	return epicID, nil
}

func epicSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"epic_id": stringSchema()}, "required": []string{"epic_id"}, "additionalProperties": false}
}

func featureFieldSet(schema map[string]any) map[string]bool {
	props, _ := schema["properties"].(map[string]any)
	out := map[string]bool{}
	for k := range props {
		out[k] = true
	}
	return out
}

func boolFeatureFields() []string {
	return []string{"ioscanEnabled", "tracingEnabled", "otelEnabled", "retroEnabled", "mintEnabled", "planFromLabel", "formalEnabled", "personaLearningEnabled", "checkpointSpecEnabled", "checkpointPlanEnabled", "checkpointImplementEnabled", "planMatchEnabled", "spektacularEnabled", "spektacularHubExecutor", "openspecEnabled", "speckitEnabled", "runStages", "triageEnabled", "triageClarifyComment", "publicationEnabled", "extFlueEnabled", "extOmpEnabled", "wavefrontEnabled", "claimsEnabled", "autonomyAutoPromote", "autonomyAutoDemote", "rotationEnabled", "otelInsecure", "writebackRequireLabels", "writebackBackfill"}
}

func intFeatureFields() []string {
	return []string{"runWaitTimeoutSeconds", "spektacularPollS", "openspecPollIntervalS", "speckitPollIntervalS", "spektacularHubExecutorTimeoutS", "spektacularHubExecutorMaxConcurrent", "maxStageRetries", "triageMinBodyChars", "claimsTtlS", "autonomyPromoteAfter", "autonomyMaxLevel", "autonomyCooldownDays", "rotationThresholdPct", "rotationHighVolumeCadenceS", "writebackMinLevel"}
}

func stringFeatureFields() []string {
	return []string{"runsEngine", "openspecBinary", "speckitBinary", "tracingEndpoint", "otelEndpoint", "otelServiceName", "retroAnalysisModel", "mintIssuer", "runWaitSeverity", "spektacularBinary", "spektacularHubExecutorBackend", "spektacularHubExecutorModel", "spektacularInterview", "publicationPrivateChannel", "publicationOwner", "extFlueMode", "extFlueEndpoint", "extFlueWorkflowVersion", "extOmpMode", "wavefrontPath", "wavefrontUrl", "wavefrontRepo", "wavefrontReceiptsDir", "autonomyDemoteOn"}
}
