package scheduler

import (
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/ioscan"
	"github.com/hivecommons/hive/pkg/issuewriting"
	"github.com/hivecommons/hive/pkg/knowledge"
	"github.com/hivecommons/hive/pkg/promptsrc"
	"github.com/hivecommons/hive/pkg/resolve"
	"github.com/hivecommons/hive/pkg/timeline"
)

type Scheduler struct {
	surgeDuration func() (time.Duration, bool)
	// nativeStacks reports whether GitHub native stacks are available
	// (SetNativeStacksAvailable); nil means unavailable, so dependent work
	// is held as before (hivecommons/hive#22846).
	nativeStacks func() bool
	// relayOpened reports whether the relay's ownership record says the
	// relay opened repo#number (SetRelayOpenedPRLookup); nil means no
	// record, so only App-authored PRs are stack prerequisites
	// (hivecommons/hive#22907).
	relayOpened func(repo string, number int) bool
	// issueChurn reads the claim ledger's churn history (SetIssueChurnLookup);
	// nil means no history, so no issue is withheld for churn (#25707).
	issueChurn func(repo string, number int) (github.IssueChurn, bool)
	// issueVerdict is the one verdict's answer for implementing kicks
	// (SetIssueVerdictGate); nil withholds nothing (#28659).
	issueVerdict func() IssueVerdictGate
	// issueWriting serves the contributor model list the filing kicks ask
	// agents to write for when issues.write_for_floor_tier is on
	// (SetIssueWritingResolver).
	issueWriting atomic.Pointer[issuewriting.Resolver]
	// issueWriters memoises IssueWritingAgents (issue_writing.go).
	issueWriters    issueWritersMemo
	cfg             *config.Config
	primer          *knowledge.Primer
	lastActionable  *github.ActionableResult
	logger          *slog.Logger
	primerCapLogged sync.Map // agent|cap_bytes -> omitted fact count last logged at INFO
	primedSlugs     sync.Map // agent -> []string slugs the last kick's knowledge block rendered (#17052)
	kickSummaries   sync.Map // agent -> KickSummary of the last primed kick (#17155)
	// heldFixSkipLogged is "kind repo#number" -> head last logged by
	// logHeldFixSkip, so a held PR's skipped fix is logged once per head.
	heldFixSkipLogged sync.Map
	// bundleAudited is the event_key of the work bundling decisions this
	// process has audited, so a decision the next kick repeats is not
	// audited again (workbundle_audit.go, #25157). Bounded by
	// bundleAuditedCap; guarded by bundleAuditedMu.
	bundleAuditedMu sync.Mutex
	bundleAudited   map[string]struct{}
	kickSeq         atomic.Uint64
	promptResolver  *promptsrc.Resolver
	agentsMdFetcher AgentsMdFetcher
	// remoteAgents caches the materialised AGENTS.md root per "owner/repo"
	// for the GitHub fallback in remoteAgentsRepoRoot (#17090).
	remoteAgents   map[string]remoteAgentsMd
	remoteAgentsMu sync.Mutex
	// remoteAgentsHeld is cache key -> the hash of the last fetched AGENTS.md
	// that was held back because it differed from the accepted copy, so the
	// change is logged and audited once per distinct hash, not per TTL
	// (#24005). Guarded by remoteAgentsMu.
	remoteAgentsHeld map[string]string
	// remoteSkills is "owner/repo/<skill>" -> when skills/<skill>.md was last
	// fetched for the same fallback (#20009); guarded by remoteAgentsMu.
	remoteSkills map[string]time.Time
	// checkoutMissingWarned is local root -> struct{}{} once a configured
	// checkout root with no AGENTS.md or skills/ has been reported, so the
	// fallback to the forge is logged once, not per kick.
	checkoutMissingWarned sync.Map
	// agentsMdWarned is root -> "<sha256 of AGENTS.md>|<cap>" last warned
	// about, so a truncated file is logged once per change, not per kick.
	agentsMdWarned            sync.Map
	auditFunc                 AuditFunc
	advisoryFunc              AdvisoryFunc
	classifierAdvisoryFunc    ClassifierAdvisoryFunc
	classifierVerdicts        classifierVerdictCache
	classifierUnavailableFunc func(error)
	// classifierBlockedKickFunc is told the agent whose kick fail-closed
	// withheld while the classifier was failing, so the dashboard alert can
	// name it (#20523).
	classifierBlockedKickFunc func(agent string)
	classifier                ioscan.Classifier
	classifierThresholds      ioscan.Thresholds
	classifierBudget          int
	// classifierBudgetPerEval is what resetClassifierBudget refills to each
	// pass: DefaultClassifierBudgetPerEval, or the lower CLI budget.
	classifierBudgetPerEval int
	// classifierPassErr is the timeout or no_endpoint error that stopped
	// classifier calls for the rest of this pass; resetClassifierBudget
	// clears it. Later strings reuse it instead of waiting on a hung
	// endpoint once per string.
	classifierPassErr error
	// classifierPassTimeouts counts timeouts in a row this pass; at
	// classifierPassStopTimeouts it sets classifierPassErr.
	classifierPassTimeouts int
	// classifierBudgetWarned is set once this pass logged the WARN for a spent
	// per-pass call limit; resetClassifierBudget clears it (#23722).
	classifierBudgetWarned bool
	// classifierQuotaWarnedDay is the UTC day the daily-quota WARN was last
	// logged, so it is logged once per day.
	classifierQuotaWarnedDay string
	inflight                 InflightLookup
	prLease                  PRLeaseLookup
	prWorkerHold             PRWorkerHoldLookup
	maintainerNotes          MaintainerNotesLookup
	mergePolicyHistory       MergePolicyHistoryLookup
	customerContext          CustomerContextLookup
	topicClaims              TopicClaimLookup
	// reviewDispatch is the review planner's pending rows from the latest
	// eval cycle, for the ${PR_LIST} dispatched mark (pr_annotations.go);
	// atomic for the same reason as newReleases.
	reviewDispatch atomic.Pointer[reviewDispatchHolder]
	prAuthors      PRAuthorLookup
	// timeoutLookup feeds the recent-timed-out-runs postmortem
	// (kick_timeouts.go). Nil disables the section.
	timeoutLookup TimeoutLookup
	// newReleases feeds ${NEW_RELEASES} (new_releases.go); atomic because
	// template substitution may run with s.mu held.
	newReleases atomic.Pointer[newReleasesHolder]
	// upstreamPresence feeds the upstream-port kick's presence line
	// (upstream_port_presence.go); atomic for the same reason.
	upstreamPresence   atomic.Pointer[upstreamPresenceHolder]
	runAdmitter        RunAdmitter
	triageCommenter    TriageCommenter
	clarity            clarityGateState
	priorArt           priorArtGateState
	priorArtSearcher   PriorArtSearcher
	questionAutocloser QuestionAutocloser
	lifecycle          timeline.Recorder
	taskMCPURL         string
	agentBackend       AgentBackendLookup
	laneDepths         map[string]int
	scanned            bool
	deferredKicks      map[string]func(string)
	firstScanDeferred  map[string]bool
	ioscanWarned       sync.Map
	lastClassifierErr  atomic.Value // classifierErrState: latest fail-closed classifier error

	// supervisorLastKicks is keyed by cadence target and guarded by mu.
	supervisorLastKicks map[string]supervisorKick

	// sourceMemory flags untrusted authors and threads whose text tripped a
	// High/Critical injection block (#19440); built lazily from cfg.
	sourceMemory     *ioscan.SourceMemory
	sourceMemoryOnce sync.Once
	mu               sync.RWMutex

	// bundleLedger holds the living work bundles renewed at each kick
	// (workbundle_lease.go, #22411); it guards itself, never with mu.
	bundleLedger bundleLedger
	// familyStacks remembers the family sibling offered as the next stack
	// layer until its PR is open (stack_family.go, #22848); it guards
	// itself, never with mu.
	familyStacks familyStackLedger
}

// SetRunTriageDeps attaches the narrow surfaces the scheduler needs for the
// optional runs triage pass. Nil dependencies make the pass classify only and
// leave issues on the existing direct-fix path.
func (s *Scheduler) SetRunTriageDeps(admitter RunAdmitter, commenter TriageCommenter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runAdmitter = admitter
	s.triageCommenter = commenter
}

// SetLifecycleRecorder attaches the lifecycle timeline sink. Once set, every
// classifier pass records a KindClassified stage (lane/tier/model) for each
// classified issue — this is the point where lane routing decides an issue's
// lane, so it is the honest producer for the "classified" stage (#5656).
// A nil recorder (or never calling this) keeps classification silent.
func (s *Scheduler) SetLifecycleRecorder(r timeline.Recorder) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lifecycle = r
}

// lifecycleRecorder returns the attached recorder, or nil if none is set.
func (s *Scheduler) lifecycleRecorder() timeline.Recorder {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lifecycle
}

// recordClassified records one KindClassified journey stage per classified
// issue. The timeline store dedupes by (ref, kind), so per-cycle reruns of the
// classifier refresh the stage rather than appending. No I/O beyond the
// store's own throttled persistence; a nil recorder is a no-op.
func (s *Scheduler) recordClassified(issues []github.Issue) {
	rec := s.lifecycleRecorder()
	if rec == nil {
		return
	}
	for _, issue := range issues {
		ref := issueKey(issue)
		if ref == "" {
			continue
		}
		rec.Record(timeline.Event{
			IssueRef: ref,
			Kind:     timeline.KindClassified,
			Attrs: map[string]string{
				"lane":  issue.Lane,
				"tier":  issue.ComplexityTier,
				"model": issue.ModelRec,
			},
		})
	}
}

// registryFor builds the variable-resolution registry for agentName's kick:
// the current config's hive-level `variables:` block with that agent's own
// `variables:` merged over it (agent wins). It is rebuilt per call (cheap:
// env/static factories only), so a live config reload that changes variable
// definitions is picked up on the next kick without extra wiring.
func (s *Scheduler) registryFor(agentName string) *resolve.Registry {
	return s.cfg.ResolveRegistryForAgent(agentName, s.logger)
}

func New(cfg *config.Config, logger *slog.Logger) *Scheduler {
	return &Scheduler{
		cfg:    cfg,
		logger: logger,
	}
}

// SetTaskMCPURL records the task MCP endpoint hub-launched agents can really
// use. The host leaves it empty when it cannot mint the per-launch token the
// endpoint requires, and kicks then carry no task MCP pointer for any agent.
func (s *Scheduler) SetTaskMCPURL(raw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taskMCPURL = strings.TrimSpace(raw)
}

func (s *Scheduler) hasTaskMCPURL() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.taskMCPURL) != ""
}

// AgentBackendLookup reports the backend an agent launches on once runtime
// overrides are applied. ok is false when the runtime does not know the agent.
type AgentBackendLookup func(agentName string) (backend string, ok bool)

// SetAgentBackendLookup attaches the agent runtime's view of each agent's
// backend, where a backend override (provider rotation, a restored switch)
// wins over the configured one. Without it the scheduler reads the configured
// backend only.
func (s *Scheduler) SetAgentBackendLookup(fn AgentBackendLookup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentBackend = fn
}

// SetGitHubPromptResolver attaches a resolver used to fetch an agent's kick
// prompt from a GitHub repo (agent.prompt_source). When nil, agents with a
// prompt_source silently fall back to their inline kick template.
func (s *Scheduler) SetGitHubPromptResolver(r *promptsrc.Resolver) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.promptResolver = r
}

// gitHubPromptResolver returns the attached resolver, or nil if none is set.
func (s *Scheduler) gitHubPromptResolver() *promptsrc.Resolver {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.promptResolver
}

// SetPrimer attaches a knowledge primer to the scheduler. When set, kick
// messages include relevant facts from the wiki layers.
func (s *Scheduler) SetPrimer(p *knowledge.Primer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.primer = p
}

// GetPrimer returns the attached primer, or nil if none is set.
func (s *Scheduler) GetPrimer() *knowledge.Primer {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.primer
}

// SetLastActionable caches the latest actionable result so manual kicks
// (via the dashboard API) can prime knowledge from the same issue set.
func (s *Scheduler) SetLastActionable(a *github.ActionableResult) {
	s.mu.Lock()
	s.lastActionable = a
	s.laneDepths = s.computeLaneDepthsLocked(a)
	firstScan := !s.scanned
	s.scanned = true
	deferred := s.deferredKicks
	if firstScan && len(deferred) > 0 {
		s.firstScanDeferred = make(map[string]bool, len(deferred))
		for agentName := range deferred {
			s.firstScanDeferred[agentName] = true
		}
	}
	s.deferredKicks = nil
	s.mu.Unlock()

	if firstScan {
		for agentName, deliver := range deferred {
			if deliver == nil {
				continue
			}
			agentName, deliver := agentName, deliver
			if s.logger != nil {
				s.logger.Info("deferred manual kick delivered", "agent", agentName)
			}
			go func() {
				deliver(s.BuildAgentMessageFromLastActionable(agentName))
			}()
		}
	}
}

// FilterFirstScanDeferredAgents removes agents that already have a deferred
// manual kick draining for this first scan. That deferred kick carries the same
// freshly populated work list, so sending the governor's normal kick as well
// would double-deliver the first-scan prompt.
func (s *Scheduler) FilterFirstScanDeferredAgents(agents []string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.firstScanDeferred) == 0 {
		return agents
	}
	defer func() { s.firstScanDeferred = nil }()
	if len(agents) == 0 {
		return agents
	}
	filtered := agents[:0]
	for _, targetKey := range agents {
		agentName, _ := config.SplitCadenceTargetKey(targetKey)
		if s.firstScanDeferred[agentName] {
			if s.logger != nil {
				s.logger.Info("governor kick suppressed by deferred manual kick", "agent", agentName, "target", targetKey)
			}
			continue
		}
		filtered = append(filtered, targetKey)
	}
	return filtered
}

// GetLastActionable returns the most recently cached actionable result.
func (s *Scheduler) GetLastActionable() *github.ActionableResult {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastActionable
}

// GetLaneDepths returns the last per-lane actionable issue depth computed from
// the same queue snapshot used by BuildAgentMessageFromLastActionable.
func (s *Scheduler) GetLaneDepths() map[string]int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]int, len(s.laneDepths))
	for lane, depth := range s.laneDepths {
		out[lane] = depth
	}
	return out
}

func (s *Scheduler) computeLaneDepthsLocked(a *github.ActionableResult) map[string]int {
	if a == nil {
		return nil
	}
	agents := map[string]config.AgentConfig{}
	if s.cfg != nil {
		agents = s.cfg.Agents
	}
	depths := make(map[string]int, len(agents))
	for lane := range agents {
		if lane == "scanner" {
			depths[lane] = len(a.Issues.Items)
			continue
		}
		depths[lane] = len(filterByLane(a.Issues.Items, lane))
	}
	return depths
}

// FirstScanDone reports whether the governor has published its first
// actionable snapshot. The snapshot may legitimately be empty; this separates
// "no work" from "the first scan has not populated the kick cache yet".
func (s *Scheduler) FirstScanDone() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.scanned
}

// DeferKickUntilFirstScan stores one pending manual kick per agent until the
// first governor scan has populated the scheduler's actionable snapshot.
func (s *Scheduler) DeferKickUntilFirstScan(agentName string, deliver func(msg string)) {
	if deliver == nil {
		return
	}
	s.mu.Lock()
	if s.scanned {
		s.mu.Unlock()
		go deliver(s.BuildAgentMessageFromLastActionable(agentName))
		return
	}
	if s.deferredKicks == nil {
		s.deferredKicks = make(map[string]func(string))
	}
	s.deferredKicks[agentName] = deliver
	s.mu.Unlock()
	if s.logger != nil {
		s.logger.Info("manual kick deferred until first governor scan", "agent", agentName)
	}
}
