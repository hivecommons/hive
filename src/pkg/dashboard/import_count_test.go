package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestDashboardInternalImportCountRatchet(t *testing.T) {
	// 43 = the v5 baseline of 34 plus pkg/fleetreport and pkg/hiveadvisor,
	// which the v4 fleet self-report and hive-owner-advice features import,
	// plus pkg/scheduler for the kick_template provenance type the
	// SchedulerControl seam now carries (hivecommons/hive#7390), plus
	// pkg/review for the perspective-set config API that lets the hive
	// choose its review perspectives (hivecommons/hive#7717), plus
	// pkg/ioscan for the design-gate plan handlers (RFC #7993), plus
	// pkg/standby for the S4 qualified-standby tile count, plus crux/taskmcp for
	// the contributor task-scoped MCP adapter, plus pkg/mention for the shared
	// GitHub Actions OIDC dispatch guard/dedupe path (hivecommons/hive#8221), plus
	// pkg/celtrigger for run-stage handoff events (hivecommons/hive#8298), plus
	// pkg/outputschema for validated GitHub Actions run receipts (hivecommons/hive#8310), plus
	// pkg/retro for autonomy signal facts and automatic ACMM decisions (#8364),
	// plus pkg/claims for the ranked worker-claim ledger the relay honours and
	// the /api/claims routes expose (hivecommons/hive#8380), plus pkg/adminmcp for
	// the phase 1 admin MCP endpoint (hivecommons/hive#8699), plus pkg/logscrub
	// for Spektacular run output scrubbing, plus pkg/advisor for the advisor
	// lane record listing the /api/advisor routes serve (hivecommons/hive#9722),
	// plus pkg/upstreamwatch for the divergence view and /api/upstream-watch route
	// (hivecommons/hive#10361), plus pkg/mergelane for the serialized lane state view
	// (hivecommons/hive#10892), plus pkg/releasenotes for the release-notes endpoint,
	// plus pkg/compliance for the control registry and /api/compliance routes,
	// plus pkg/escalation for the read-only escalation ledger the your-turn
	// ownership rules consult (hivecommons/hive#11565), plus crux/logread for
	// the /api/logs read path that shares the admin MCP log-read engine
	// (hivecommons/hive#11942), plus pkg/evidence for the schema-v1 bundle types
	// behind the read-only GET /api/evidence/summary aggregate
	// (hivecommons/hive#12063), plus pkg/hivestate for the state-snapshot time
	// series behind the nous self-report and fleet report (hivecommons/hive#12339),
	// plus pkg/fixqueue for the red-PR fix budget (per relay connection,
	// hivecommons/hive#25905) the contribute hub schedules stage-072 fix-pr
	// interrupts through (hivecommons/hive#12436),
	// plus pkg/stagelabels so the Operations fleet payload can derive
	// new-vs-rework from the persisted stage-label store (hivecommons/hive#12502),
	// plus pkg/nous for the per-campaign experiment store that scopes the
	// Experiment Lab baseline to the active research question (hivecommons/hive#12501),
	// plus pkg/stageengine so the contribute hub submits stage facts to the
	// central engine instead of writing stage/* labels directly (ADR-0025,
	// hivecommons/hive#13009), plus pkg/decisionpolicy so the contribute hub
	// shares the one needs-decision classifier with the issue watcher when a
	// contributor parks on the target repo's own confirmation gate
	// (hivecommons/hive#13059), plus pkg/feedbackbundle, the single
	// implementation of diagnostic-bundle storage and prefilled-issue URL
	// building shared by the spoke and the hub so dashboard login can stay
	// scope-free (hivecommons/hive#1927), plus pkg/forgestate so the GitHub
	// webhook handler can stamp the receipt time and record the
	// webhook.event_to_patch_ms latency sample once the cache patch lands
	// (hivecommons/hive#13380) and so the Overview totals and the
	// merged/closed cost counters read the ForgeState cache instead of
	// issuing /search/issues on every cycle (hivecommons/hive#13376), plus
	// pkg/agentaudit so the contribute hub writes the relay_* lifecycle rows
	// into the one /data/audit.jsonl stream instead of a second audit store
	// (hivecommons/hive#13453), plus pkg/crux, the exported agent-runtime
	// surface the dashboard holds instead of *agent.Manager; pkg/agent stays
	// for the audit, trailer, provider-status and agent-mode helpers the
	// Runtime does not cover, and leaves when those move behind the boundary
	// (hivecommons/hive#13536), plus pkg/hubactivity, the leaf wire contract
	// (ceilings, urgency order, sanitiser) the spoke's heartbeat activity
	// digest is built against from the dashboard's own stage tracker
	// (hivecommons/hive#15963), plus pkg/webassets, the browser-asset
	// packages (tracker view, kiosk call-to-action badge) shared verbatim by
	// the spoke dashboard and the hub's public Fleet page so the two kiosk
	// surfaces render one markup (hivecommons/hive#16236), plus
	// pkg/maintainernotes, the append-only store behind the Activity
	// Monitor's private per-item maintainer notes and the /api/notes routes,
	// shared with the scheduler's kick injection (hivecommons/hive#17244),
	// plus pkg/workflowmodel/store, the spoke-local library of workflow
	// models behind the /api/workflows routes and the tracker's per-repo
	// column block (RFC hivecommons/hive#17620, phase 2), plus pkg/inbox,
	// the source-agnostic voice-recording triage service (items keyed by
	// source + item id, spek_rfc/dibs destinations) behind the /api/inbox
	// routes and the Inbox dashboard section, plus pkg/keystore, the
	// secrets-at-rest seam every dashboard-written secret file (LiteLLM, Bob,
	// gateway and backup keys, the Copilot login, the NPS relay identity) is
	// sealed and opened through (hivecommons/hive#18214), plus pkg/mailallow,
	// the calendar email allowlist, and pkg/mailin (its stdlib-only wire
	// subpackage, the hive-mx delivery contract) behind the email-in routes
	// (hivecommons/hive#18395), plus pkg/repoagents, the .hive/agents/
	// discoverer behind the /api/agents/discovered approval routes
	// (hivecommons/hive#18491), plus pkg/buildcontains, the dependency-free
	// ancestry resolver shared with the hub behind GET /api/version/contains
	// (hivecommons/hive#18915), plus pkg/netguard, the stdlib-only address
	// classifier behind isPrivateURL that the hub shares so the two copies
	// cannot drift (hivecommons/hive#18991), plus pkg/gfi, the umbrella and
	// owner-only classifier the contributor queue gates and the tracker-row
	// pill share so the two cannot disagree (hivecommons/hive#19078), plus
	// pkg/askai, the Ask AI help service and hub-relay client shared with the
	// hub so consent, limits and filtering cannot drift (hivecommons/hive#19183),
	// plus pkg/auditchain, the dependency-free hash-chain leaf the /data/audit.jsonl
	// writer seals rows with and `hive audit-verify` checks them with, so the
	// two hash identically (hivecommons/hive#19439), plus pkg/atomicfile, the
	// stdlib-only leaf the merged ledger persists through so its temp-file +
	// fsync + rename write cannot drift from every other store's
	// (hivecommons/hive#20136), plus pkg/reviewrules, the leaf whose VaultDir
	// names the review-rules channel the ACMM cross-session-knowledge credit
	// counts approved reviewer rules from, so it reads the same vault the
	// review-feedback sweep writes (hivecommons/hive#20128), plus pkg/holdguard
	// so dashboard releases record the reviewed head in the same ledger used
	// by the governor (hivecommons/hive#20164), plus pkg/taskworkflow, whose
	// engine, store and token store the /api/task-workflows handlers answer
	// from once SetTaskWorkflows hands them over (hivecommons/hive#20645),
	// plus pkg/apphealth, whose permission requirement table and App settings
	// URL the App permission preflight banners share with the 412 remedy, so
	// the two cannot drift (hivecommons/hive#22441), plus pkg/autobalance,
	// whose queue-effect classes, Drain mode state and deterministic
	// suggestion pass the /api/producers/hold and /api/flow-balance handlers
	// answer from, so the producer policy cannot drift from the balancer
	// (hivecommons/hive#22459), plus pkg/consolediag, the contributor console
	// diagnostics store whose one read serves the dashboard view, the
	// dashboard download and the admin MCP log_read, so the three cannot
	// drift (hivecommons/hive#22612), plus pkg/cipressure, whose published
	// closeness facts rank the contribute hub's fix queue while a repo's CI
	// is saturated (hivecommons/hive#22651), plus pkg/dashboard/skin, whose
	// built-in skins (the theme presets wrapped as hive/<id>) the /api/skins
	// and /api/skin.css handlers list and compile; theme types and CSS still
	// reach the dashboard through pkg/config (hivecommons/hive#22993), plus
	// pkg/skinlib for the verified-install store behind the marketplace
	// install, rollback and auto-update routes, plus pkg/spoke for the
	// Ed25519 skin-signature contract those installs verify (RFC #22969),
	// plus pkg/dashboard/theme, whose ModeTokens export gives /api/widget/skin
	// the same per-mode token values theme.CSS writes so the Übersicht widget
	// renders the look identically outside the dashboard document, plus
	// pkg/dashboard/ubersichtwidget for the canonical widget source the
	// /api/widget/export route bakes a minted token into (RFC #22969 S-51),
	// plus pkg/spekmarker, whose Parse/Format let Publish spec keep the
	// spek:publish provenance marker in the canonical form the claim and
	// stage paths read (hivecommons/hive#23558), plus
	// pkg/dashboard/linuxwidget for the KDE Plasma and GNOME widget packages
	// /api/widget/export builds for a Linux desktop target, each with its own
	// named widget key
	// (hivecommons/hive#23679), plus pkg/actortrail, the leaf that turns the
	// claim ledger's trail and role-credit markers into the ordered
	// decomposer/consolidator/worker stage list the tracker row and the
	// pipeline stage view render (hivecommons/hive#23935), plus pkg/prnotice,
	// the durable operator-notice store the PR notification preference and
	// follow routes write through Dependencies.PRNoticeStore
	// (hivecommons/hive#25216), plus pkg/stallfallback, whose reason table
	// and cycle counter the tracker row's stall_cycles fields and the
	// stall-budget sweep read so a reason that keeps returning an item
	// terminates in adopt, reroute or needs-human instead of ping-ponging
	// (hivecommons/crux#210), plus pkg/checkdrift, the leaf snapshot of the
	// last required-check drift sweep whose Findings() the /api/health/deep
	// and health summary rows render so the board reads the same
	// required/published pair the sweep recorded (hivecommons/pluk), plus
	// pkg/filelock, the stdlib-only leaf every state lock file is taken
	// through: the lane claim ledger uses its bounded wait in place of the
	// loop it carried, and the health surfaces list the lock files it reports
	// busy or replaced (hivecommons/hive#26101), plus
	// pkg/deliveryhealth, the process-wide chat and notification delivery
	// outcome registry whose Snapshot the notification_delivery health check
	// and the hive_notification_* /metrics series read so a channel that
	// silently stopped delivering is red on /api/health and /metrics
	// (hivecommons/hive#26056), plus pkg/tracing, the shared span helper the
	// request-log middleware uses to run each request under one
	// dashboard.request span and stamp its trace_id/span_id on the record
	// (hivecommons/hive#26076), plus pkg/cistatus, the commit-CI reason
	// predicates leaf whose ReasonAwaitsCheck the contribute hub's fix-task
	// keep (Resolve on a PR that left 072 only because a check is not yet
	// finished on the head a live fix dispatch works on) judges the stage
	// record's hop and reason with, so it stays the same judgement the
	// report side (automerge's leftReviewPendingAfterPendingCheck) uses and
	// a removal that report asks for is never re-kept
	// (hivecommons/hive#27141); already a transitive dependency via
	// pkg/stageengine, plus pkg/contributorqueue, pkg/contributortrust and
	// pkg/contributorusage, the claim queue, trust policy and usage states
	// that POST /api/contribute/mcp/tools joins to the enrollments the
	// dashboard owns (hivecommons/hive#27370), plus pkg/askpolicy, the one
	// rule for asking a person: a leaf package (it imports nothing from the
	// hive) that the tracker's last pass, the stall fallback and the review
	// loop's cap state their facts to (hivecommons/hive#27691), plus
	// pkg/appkey and pkg/intent, whose DefaultDataKeyPath and CountersPath
	// the GitHub config save handler and the Evidence panel read instead of
	// private copies of the paths, so moving either file cannot leave the
	// dashboard writing or reading where the writer no longer does
	// (hivecommons/hive#28450), plus pkg/hivenews, which builds, dates and
	// stores the daily Hive News edition the /api/news routes serve
	// (hivecommons/hive#28901), plus pkg/adjudication, pkg/forge and
	// pkg/prosefilter behind the adjudicator recommendation route
	// (hivecommons/hive#28793, #28737): the fail-closed record check that
	// decides whether an adjudicator's approve may stand, the
	// ChangeFactsReader seam the route reads a change request's checks,
	// commits and changed paths through (so the dashboard never reads a
	// forge itself), and the shared AI-attribution rule that names a commit
	// crediting an AI tool, plus pkg/dashboard/viewlevel, the per-account
	// view-level store and handlers behind GET/PUT /api/experience/tier that
	// keeps the left menu the same in every browser (hivecommons/hive#28959),
	// and pkg/repoweight, the leaf (it imports no other hive package) whose
	// one rule weighs how much new work each repository gets, served by
	// GET /api/producers/repo-weights and the producer-allowed turn answer
	// so the panel and the focus order cannot drift (hivecommons/hive#28991),
	// plus pkg/redmain, whose FixesMainLabel the Flow panel's base-red
	// fallback matches board pull requests by instead of a private copy of
	// the fixes-main string, so renaming the label cannot leave the panel
	// matching what the sweep stopped writing (hivecommons/hive#28743). The
	// workflow lineage warnings (hivecommons/hive#28760) share the same
	// pkg/forge import, consulting the adapters' fact table
	// (forge.ReportsFact) so a model's assumptions are judged by the adapter
	// that owns them. Then pkg/sentinel and pkg/standingrules for the
	// standing-rules feed and store behind the owner's
	// /api/adjudicator/standing-rules routes: the feed reads the sentinel's
	// own DefaultSensitivePaths so a rule can never cover a watched path,
	// and the pure store (a leaf importing nothing from the hive) holds the
	// bounds, proposals and accepted rules (hivecommons/hive#28824). Plus
	// pkg/lanehealth, the pure per-lane provider-health latch whose verdicts
	// the StatusPayload.laneHealth rows and the standby dispatch lane set
	// fold in, reading the same provider-guard inputs the autoscale
	// controller reads so the board and an autoscale decision can never
	// disagree about a cycle (hivecommons/hive#29294).
	// 118 = the 116 each side counted at its own tip plus the union the
	// merge admits: this branch's pkg/sentinel and pkg/standingrules
	// (hivecommons/hive#28824) beside v6's pkg/lanehealth
	// (hivecommons/hive#29294).
	// 119 = 118 plus pkg/configdrift (hivecommons/hive#29523): /api/status's
	// config block, the health-summary rows and the public /api/health/deep
	// aggregate read the leaf snapshot the config_drift sweep records
	// (configdrift.Findings/Counts), so the board names the exact field,
	// both values and the persisted layer the sweep found instead of
	// re-reading the persisted files; the package imports only pkg/config
	// (already a dashboard dependency), the same shape as pkg/checkdrift
	// above.
	const maxDashboardInternalImports = 119

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read dashboard package: %v", err)
	}
	importRe := regexp.MustCompile(`"github\.com/hivecommons/hive/pkg/([^"]+)"`)
	imports := map[string]struct{}{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, match := range importRe.FindAllStringSubmatch(string(data), -1) {
			pkg := match[1]
			if strings.HasPrefix(pkg, "dashboard/") {
				imports[pkg] = struct{}{}
				continue
			}
			if i := strings.IndexByte(pkg, '/'); i >= 0 {
				pkg = pkg[:i]
			}
			imports[pkg] = struct{}{}
		}
	}
	if len(imports) > maxDashboardInternalImports {
		t.Fatalf("pkg/dashboard imports %d internal packages, want <= %d", len(imports), maxDashboardInternalImports)
	}
}
