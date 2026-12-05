package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/agentsmd"
	"github.com/hivecommons/hive/crux/skillreg"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/evidence/complexity"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/knowledge"
)

const maxIssuesToPrime = 5

// agentsRepoRoot returns the local filesystem root of repo's checkout, or ""
// when the hive has none — in which case primeAgentsMd is a no-op, exactly as
// before this was wired.
//
// Three sources, in order:
//
//  1. project.checkouts_dir — the explicit one. An operator who mounts checkouts
//     of the monitored repos points at the parent directory and each repo is
//     found at "<dir>/<name>". Hive agents work over the API and keep no clones
//     of their own, so this is how a root gets to exist at all.
//  2. policies.local_dir — the git source LocalDir the original TODO(agentsmd)
//     named. It is a real checkout root (buildPolicyPaths already reads files
//     out of it), but it is a checkout of policies.repo, so it is used ONLY when
//     that repo IS the repo being asked about. Otherwise it would inject the
//     config repo's AGENTS.md into work on an unrelated repo.
//  3. the forge — when neither local root is configured (or the configured one
//     is empty, see below) and a GitHub client is wired (SetAgentsMdFetcher),
//     AGENTS.md is fetched from the repo's default branch and materialised
//     under remoteAgentsMdDir (#17090). Hosted spokes keep no clones at all, so
//     without this they never injected anything.
//
// A local root is used as configured when no fetcher is wired, since there is
// nothing to fall back to. With a fetcher wired, a local root that is missing
// or empty (a failed or unpopulated mount) is reported once at warn and the
// forge is used instead, so a bad mount no longer turns injection off silently
// (#20009). A populated checkout is always kept, even one with no AGENTS.md or
// skills/, because other readers of the root (house style's HIVE_STYLE.md)
// have no forge fallback. That costs one directory read per kick.
func (s *Scheduler) agentsRepoRoot(repo string) string {
	if s.cfg == nil {
		return ""
	}
	if root := s.localAgentsRepoRoot(repo); root != "" {
		if s.agentsMdFetcherOrNil() == nil || !localRootMissingOrEmpty(root) {
			return root
		}
		if _, warned := s.checkoutMissingWarned.LoadOrStore(root, struct{}{}); !warned {
			s.logger.Warn("agentsmd: configured checkout root is missing or empty, falling back to GitHub",
				"repo", repo, "root", root)
		}
	}
	return s.remoteAgentsRepoRoot(repo)
}

// localAgentsRepoRoot returns the configured local root for repo (checkouts_dir,
// then policies.local_dir for its own repo), or "" when none is configured.
func (s *Scheduler) localAgentsRepoRoot(repo string) string {
	if root := s.cfg.Project.CheckoutRootFor(repo); root != "" {
		return root
	}
	if local := strings.TrimSpace(s.cfg.Policies.LocalDir); local != "" &&
		sameRepo(s.cfg.Policies.Repo, s.cfg.Project.Org, repo) {
		return local
	}
	return ""
}

// localRootMissingOrEmpty reports whether root does not exist or has no
// entries. Any other read error is treated as "present": the root is kept and
// the readers report their own failures, as before.
func localRootMissingOrEmpty(root string) bool {
	f, err := os.Open(root)
	if err != nil {
		return os.IsNotExist(err)
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	return len(names) == 0 && err == io.EOF
}

// sameRepo reports whether a git source's repo field names org/repo. The source
// field is written as a clone URL in practice ("https://host/org/name(.git)"),
// but a bare "org/name" and a bare "name" are accepted too, since config is
// hand-written and all three forms appear in the wild.
func sameRepo(sourceRepo, org, repo string) bool {
	src := strings.TrimSpace(sourceRepo)
	name := strings.TrimSpace(repo)
	if src == "" || name == "" {
		return false
	}
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	src = strings.TrimSuffix(strings.TrimSuffix(strings.TrimRight(src, "/"), ".git"), "/")
	parts := strings.Split(src, "/")
	srcName := parts[len(parts)-1]
	srcOwner := ""
	if len(parts) >= 2 {
		srcOwner = parts[len(parts)-2]
	}
	if !strings.EqualFold(srcName, name) {
		return false
	}
	// An owner on both sides must agree; a bare "name" source asserts no owner
	// and matches on name alone.
	if srcOwner != "" && strings.TrimSpace(org) != "" {
		return strings.EqualFold(srcOwner, strings.TrimSpace(org))
	}
	return true
}

// primeAgentsMd reads the repository's AGENTS.md (the cross-tool convention for
// per-repo agent instructions) plus its requested skills and returns text to
// prepend to the kick. It is tolerant: a missing or malformed file yields "".
// repo names the repository the root belongs to; it selects the per-repo cap
// (repos.<repo>.agents_md_max_bytes) and keys the recorded injection status
// the dashboard reads (#18495). It may be "" (no per-repo cap, no status).
func (s *Scheduler) primeAgentsMd(repo, repoRoot string) string {
	if repoRoot == "" {
		return ""
	}
	cfg, err := agentsmd.Parse(repoRoot, s.logger)
	if err != nil {
		// Parse is tolerant and should not error; log defensively and skip.
		s.logger.Warn("agentsmd: parse failed, skipping injection", "root", repoRoot, "error", err)
		return ""
	}
	capBytes := s.agentsMdMaxBytes(repo)
	section, omitted := cfg.Render(nil, capBytes)
	if section == "" {
		// The silent half of kubestellar/hive#5227: a wired root holding no
		// AGENTS.md produced exactly the same nothing as an unwired scheduler,
		// so neither state was observable. Say which one this is.
		s.logger.Debug("agentsmd: no repo instructions to inject", "root", repoRoot)
		return ""
	}
	s.logger.Info("agentsmd: injecting repo instructions into kick",
		"root", repoRoot,
		"requested_skills", len(cfg.RequestedSkills),
		"chars", len(section),
	)
	// capBytes 0 is the config "use default" sentinel; log and report the cap
	// that applied so the operator can act on it (#17318).
	effectiveCap := agentsmd.EffectiveMaxBytes(capBytes)
	source, _ := os.ReadFile(filepath.Join(repoRoot, agentsmd.AgentsFileName))
	if qualified := s.agentsMdStatusRepo(repo); qualified != "" {
		agentsmd.RecordStatus(qualified, agentsmd.InjectionStatus{
			SourceBytes:     len(source),
			RenderedBytes:   len(section),
			CapBytes:        effectiveCap,
			Truncated:       omitted.Any(),
			WholeFile:       omitted.WholeFile,
			OmittedSections: omitted.Sections,
			OmittedBytes:    omitted.Bytes,
		})
	}
	if omitted.Any() && s.agentsMdWarnOnce(repoRoot, effectiveCap, source) {
		// The kick carries its own warning line; this is the operator-side
		// half, so the repo owner learns the file outgrew the cap from the log
		// rather than from an agent that missed a rule (#12129). It is said
		// once per file content and cap, not on every kick (#18495).
		s.logger.Warn("agentsmd: AGENTS.md exceeded the injection cap; sections dropped whole",
			"root", repoRoot, "cap_bytes", effectiveCap, "whole_file", omitted.WholeFile,
			"omitted_sections", omitted.Sections, "omitted_bytes", omitted.Bytes)
	}
	return section
}

// agentsMdWarnOnce reports whether the truncation warning for root should be
// logged: true the first time a given file content and cap is seen, false on
// every later kick until either changes.
func (s *Scheduler) agentsMdWarnOnce(root string, capBytes int, source []byte) bool {
	sum := sha256.Sum256(source)
	fingerprint := hex.EncodeToString(sum[:]) + "|" + strconv.Itoa(capBytes)
	prev, loaded := s.agentsMdWarned.Swap(root, fingerprint)
	return !loaded || prev != fingerprint
}

// agentsMdStatusRepo is the "owner/repo" key an injection status is recorded
// under, or "" when repo is blank.
func (s *Scheduler) agentsMdStatusRepo(repo string) string {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return ""
	}
	org := ""
	if s.cfg != nil {
		org = s.cfg.Project.Org
	}
	return config.QualifyRepo(org, repo)
}

// agentsMdMaxBytes is the configured AGENTS.md cap for repo
// (repos.<repo>.agents_md_max_bytes, else project.agents_md_max_bytes), or
// zero for the agentsmd default when neither is set or no config is loaded.
func (s *Scheduler) agentsMdMaxBytes(repo string) int {
	if s.cfg == nil {
		return 0
	}
	return s.cfg.AgentsMdMaxBytesFor(repo)
}

// skillsRegistryDir is the host-local directory the skill registry is loaded
// from at kick time. It matches the directory the dashboard reports on, so the
// count shown in the UI and the skills actually injected come from one place.
// It is a var, not a const, only so tests can point it at a temp dir.
var skillsRegistryDir = "/data/skills"

// maxSkillsInjectionBytes caps how much registry skill text may be prepended to
// a single kick. Skill bodies are operator-authored files of unbounded size, and
// the kick prompt shares a context budget with the knowledge primer and the
// issue/PR lists; without a cap one long skill file could crowd out the actual
// work queue. Skills are dropped whole (never truncated mid-body) so an agent
// never receives half an instruction.
const maxSkillsInjectionBytes = 8192

// primeSkills resolves the hive-wide default skills (skills.default) plus the
// skills agentName declares in config against the host-local skill registry,
// falling back to repo-local AGENTS.md skills, and renders them for injection
// into the kick. A registry skill wins when both sources define the same name.
//
// It is tolerant at every step: no declared skills, missing registry or repo
// files, and names with no matching skill all yield "" rather than an error, so
// a misconfigured skill degrades the kick instead of blocking the agent.
// Loading happens per kick (not once at startup) so an operator editing either
// source sees it take effect on the next kick without a restart.
func (s *Scheduler) primeSkills(agentName, repoRoot string) string {
	return s.primeSkillsForRepo(agentName, "", repoRoot)
}

// primeSkillsForRepo is primeSkills for the kick's primary repo. When repo has
// no local checkout (repoRoot is empty or the GitHub-fetched cache root), each
// declared skill the registry lacks is fetched from the repo's skills/
// directory first, so a hosted or API-only spoke gets repo skills too
// (#20009). An empty repo disables that fetch.
func (s *Scheduler) primeSkillsForRepo(agentName, repo, repoRoot string) string {
	if s.cfg == nil {
		return ""
	}
	ac, ok := s.cfg.Agents[agentName]
	if !ok {
		return ""
	}
	requested := ac.Skills
	if ac.AgentSpec != "" {
		requested = nil
		spec, err := skillreg.LoadAgentSpec(ac.AgentSpec)
		if err != nil {
			s.logger.Warn("skillreg: cannot load agent spec skills",
				"agent", agentName, "spec", ac.AgentSpec, "error", err)
		} else {
			requested = spec.Skills
		}
	}
	requested = s.cfg.Skills.EffectiveSkills(requested)
	if len(requested) == 0 {
		return ""
	}

	reg := skillreg.NewRegistry()
	loaded, err := reg.Load(skillsRegistryDir, s.logger)
	if err != nil {
		// An unexpected registry failure must not suppress a valid repo-local
		// fallback.
		s.logger.Warn("skillreg: cannot load skills registry, continuing with repo skills",
			"dir", skillsRegistryDir, "error", err)
	}

	if repo != "" && s.isRemoteRepoRoot(repo, repoRoot) {
		// The registry wins on a name collision, so only names it lacks are
		// worth a fetch.
		var missing []string
		for _, name := range requested {
			if name = strings.TrimSpace(name); name == "" {
				continue
			}
			if _, ok := reg.Get(name); !ok {
				missing = append(missing, name)
			}
		}
		if root := s.syncRemoteRepoSkills(repo, missing); root != "" {
			repoRoot = root
		}
	}

	var repoCfg *agentsmd.AgentsConfig
	if repoRoot != "" {
		repoCfg, err = agentsmd.Parse(repoRoot, s.logger)
		if err != nil {
			// Parse is tolerant and should not error; log defensively and keep
			// resolving against the registry.
			s.logger.Warn("skillreg: cannot parse repo skills, continuing with registry",
				"agent", agentName, "root", repoRoot, "error", err)
			repoCfg = nil
		}
	}

	resolved := reg.ResolveRequested(repoCfg, requested)
	if len(resolved) == 0 {
		if loaded == 0 && (repoCfg == nil || len(repoCfg.Skills) == 0) {
			s.logger.Debug("skillreg: no skills available, skipping injection",
				"dir", skillsRegistryDir, "repo_root", repoRoot,
				"requested", len(requested))
			return ""
		}
		s.logger.Warn("skillreg: none of the declared skills resolved",
			"agent", agentName, "requested", requested, "registry_size", loaded,
			"repo_root", repoRoot)
		return ""
	}

	kept, dropped := capSkills(resolved, maxSkillsInjectionBytes)
	if len(kept) == 0 {
		s.logger.Warn("skillreg: all resolved skills exceed the injection cap, skipping",
			"agent", agentName, "cap_bytes", maxSkillsInjectionBytes)
		return ""
	}
	section := skillreg.InjectionText(kept)
	s.logger.Info("skillreg: injecting skills into kick",
		"agent", agentName,
		"dir", skillsRegistryDir,
		"repo_root", repoRoot,
		"injected", len(kept),
		"dropped", len(dropped),
		"chars", len(section),
	)
	if len(dropped) > 0 {
		s.logger.Warn("skillreg: dropped skills over the injection cap",
			"agent", agentName, "dropped", dropped, "cap_bytes", maxSkillsInjectionBytes)
	}
	return section
}

// capSkills keeps skills in request order until adding the next one would push
// the rendered body past capBytes. It returns the kept skills and the names of
// those dropped. A single skill larger than capBytes is dropped rather than
// truncated, so an agent never receives a partial instruction. Later, smaller
// skills are still considered after a large one is dropped, so one oversized
// file does not silently suppress everything declared after it.
func capSkills(skills []skillreg.Skill, capBytes int) (kept []skillreg.Skill, dropped []string) {
	used := 0
	for _, sk := range skills {
		size := len(sk.Body)
		if used+size > capBytes {
			dropped = append(dropped, sk.Name)
			continue
		}
		used += size
		kept = append(kept, sk)
	}
	return kept, dropped
}

// knowledgeInjection is what one kick received from the knowledge primer
// (#17049): the rendered "# Relevant Knowledge" section and the numbers
// behind it. Primed is false when the primer did not run at all (knowledge
// disabled, no issues, no keywords), so a zero-byte result from a real query
// is distinguishable from no query.
type knowledgeInjection struct {
	Section       string
	Bytes         int
	Entries       int
	SkippedForCap int
	CapBytes      int
	Primed        bool
}

// primeKnowledge queries the wiki layers for facts relevant to the given issues
// and returns a formatted section for injection into the kick message. The
// facts are restricted to agentName's knowledge.agent_scopes entry, if any.
// It logs the per-kick knowledge line itself; callers that also prepend an
// AGENTS.md or skills block use primeKnowledgeStats and log once with those
// sizes included.
func (s *Scheduler) primeKnowledge(agentName string, issues []github.Issue) string {
	inj := s.primeKnowledgeStats(agentName, issues)
	s.logKnowledgeInjection(agentName, inj, 0, 0)
	return inj.Section
}

// primeKnowledgeStats is primeKnowledge without the summary log line.
func (s *Scheduler) primeKnowledgeStats(agentName string, issues []github.Issue) knowledgeInjection {
	return s.primeKnowledgeStatsForWorkflow(agentName, issues, "")
}

// PrimeWorkflowDispatch adds the same scoped, lifecycle-filtered and byte-capped
// knowledge as a generic kick, plus the bound model as an additional lane. The
// model name is a search term so reviewer rules do not depend on an intake
// issue's title mentioning the assessment rubric.
func (s *Scheduler) PrimeWorkflowDispatch(msg KickMessage, d github.WorkflowDispatch) KickMessage {
	model, _, _ := strings.Cut(d.Model, "@")
	issues := []github.Issue{{Repo: d.Repo, Number: d.Number, Title: d.Title + " " + model, Labels: d.Labels}}
	inj := s.primeKnowledgeStatsForWorkflow(msg.Agent, issues, model)
	s.logKnowledgeInjection(msg.Agent, inj, 0, 0)
	if inj.Section != "" {
		msg.Message = inj.Section + "\n\n" + msg.Message
	}
	return msg
}

// PrimeComplexityDelta prepends the advisory complexity and static-warning
// delta for the PR's head (hivecommons/hive#21516) to a reviewer or author
// kick, so both sides see what the change did to the touched Go files. It
// is information only: no gate reads it. A nil or empty delta leaves the
// message unchanged.
func PrimeComplexityDelta(message string, d *complexity.Delta) string {
	section := d.Section()
	if section == "" {
		return message
	}
	return section + "\n" + message
}

func (s *Scheduler) primeKnowledgeStatsForWorkflow(agentName string, issues []github.Issue, workflow string) knowledgeInjection {
	s.mu.RLock()
	primer := s.primer
	cfg := s.cfg
	s.mu.RUnlock()
	if primer == nil {
		return knowledgeInjection{}
	}
	limit := maxIssuesToPrime
	if len(issues) < limit {
		limit = len(issues)
	}
	s.recordKickSummary(agentName, issues[:limit])
	// Without issues or keywords there is nothing to rank, but pinned entries
	// (reviewer-stated rules, #19094) load on scope alone, so the primer still
	// runs when it has any; PrimeForKick then returns only those.
	var keywords []string
	if len(issues) > 0 {
		keywords = extractKeywords(issues[:limit])
	}
	if len(keywords) == 0 {
		if !primer.HasPinned() {
			if len(issues) > 0 {
				s.logger.Debug("knowledge primer: no keywords extracted from issues", "issue_count", len(issues))
			}
			return knowledgeInjection{}
		}
		s.logger.Debug("knowledge primer: no keywords, priming pinned entries only", "issue_count", len(issues))
	} else {
		s.logger.Info("knowledge primer: searching", "keywords", len(keywords), "sample", keywordSample(keywords))
	}
	var scope *knowledge.TOCScope
	if sc, ok := cfg.KnowledgeAgentScope(agentName); ok {
		agentScope := knowledge.AgentScope(sc.Layers, sc.Repos, sc.Types, sc.Tags, sc.IncludeStates)
		if knowledge.ListsDraft(sc.IncludeStates) {
			agentScope.DraftAuthors = kickDraftAuthors(cfg, agentName)
		}
		scope = &agentScope
	}
	kc := kickContextFor(cfg, agentName, issues[:limit])
	kc.Workflow = workflow
	primed := primer.PrimeForKick(context.Background(), scope, kc, keywords)
	result, omitted := primed.Render()
	s.primedSlugs.Store(agentName, primed.RenderedSlugs())
	inj := knowledgeInjection{
		Section:       result,
		Bytes:         len(result),
		Entries:       len(primed.Facts) - omitted.Facts,
		SkippedForCap: omitted.Facts,
		CapBytes:      primer.MaxBytes(),
		Primed:        true,
	}
	if omitted.Any() {
		// The render carries its own marker; this is the operator-side half so
		// a cap that is too tight for the vault shows up in logs, not only in
		// a kick transcript (#12124).
		// Steady state for a vault larger than the cap: INFO the first time
		// per (agent, cap) and whenever the omitted count changes, DEBUG after.
		lvl := slog.LevelDebug
		key := fmt.Sprintf("%s|%d", agentName, primed.MaxBytes)
		if prev, ok := s.primerCapLogged.Load(key); !ok || prev != omitted.Facts {
			s.primerCapLogged.Store(key, omitted.Facts)
			lvl = slog.LevelInfo
		}
		s.logger.Log(context.Background(), lvl, "knowledge primer: dropped facts over the byte cap",
			"omitted_facts", omitted.Facts, "omitted_hints", omitted.Hints,
			"omitted_bytes", omitted.Bytes, "cap_bytes", primed.MaxBytes)
	}
	return inj
}

// kickDraftAuthors lists the identities whose draft knowledge a kick for
// agentName may carry once that agent's agent_scopes entry opts into drafts
// (#17076): the agent itself, its base agent for a replica, and the hive's
// owner logins, so an operator's hand-written draft reaches the agents they
// opted in. Owner entries are stored as "alice" or "github:alice"; the
// provider prefix is dropped so either form matches an author: line.
func kickDraftAuthors(cfg *config.Config, agentName string) []string {
	var out []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		for _, have := range out {
			if strings.EqualFold(have, name) {
				return
			}
		}
		out = append(out, name)
	}
	add(agentName)
	if cfg != nil {
		add(cfg.BaseAgentName(agentName))
		for _, login := range cfg.Dashboard.OwnerLogins() {
			if _, bare, ok := strings.Cut(login, ":"); ok {
				login = bare
			}
			add(login)
		}
	}
	return out
}

// logKnowledgeInjection emits the one knowledge line per kick (#17049):
//
//	knowledge: injected N bytes from M entries (skipped K for cap)
//
// with the primer cap and the sizes of the AGENTS.md and skills blocks that
// share the kick, so the whole knowledge payload is readable from one line
// next to "kick rendered". It is emitted even when N is 0 — a primed kick
// that found nothing is a signal, not silence — but not when the primer did
// not run (knowledge disabled or nothing to prime), which would otherwise
// print a zero line on every kick of a hive that has no knowledge store.
func (s *Scheduler) logKnowledgeInjection(agentName string, inj knowledgeInjection, agentsMdBytes, skillsBytes int) {
	if s == nil || s.logger == nil || (!inj.Primed && agentsMdBytes == 0 && skillsBytes == 0) {
		return
	}
	s.logger.Info(fmt.Sprintf("knowledge: injected %d bytes from %d entries (skipped %d for cap)",
		inj.Bytes, inj.Entries, inj.SkippedForCap),
		"agent", agentName,
		"injected_bytes", inj.Bytes,
		"entries", inj.Entries,
		"skipped_for_cap", inj.SkippedForCap,
		"cap_bytes", inj.CapBytes,
		"primed", inj.Primed,
		"agents_md_bytes", agentsMdBytes,
		"skills_bytes", skillsBytes,
	)
}

// KickPrimedSlugs returns the knowledge slugs the most recent kick message
// built for agentName actually rendered in its `# Relevant Knowledge` block.
// The mid-task advisor (#17052) uses it to never repeat what the kick carried;
// facts the byte cap dropped are not in it and so stay eligible.
func (s *Scheduler) KickPrimedSlugs(agentName string) []string {
	v, ok := s.primedSlugs.Load(agentName)
	if !ok {
		return nil
	}
	slugs, _ := v.([]string)
	return slugs
}

// kickSummaryMaxRunes caps KickSummary.Text, the kick context the mid-task
// advisor's ranking pass hands its model (#17155).
const kickSummaryMaxRunes = 600

// KickSummary is what the mid-task advisor's ranking pass knows about an
// agent's current kick (#17155): an identity that changes every time the
// scheduler primes a kick for the agent, and the primed issue refs, titles and
// labels, capped at kickSummaryMaxRunes. Refs lists the primed issue/PR refs
// that carry a repo ("owner/repo#N"), uncapped, so the advisor's decision
// store can join decisions to beads (#17211).
type KickSummary struct {
	ID   string
	Text string
	Refs []string
}

// recordKickSummary stores a fresh KickSummary for agentName. It runs for
// every primed kick, including one with no issues, so the identity always
// moves with the kick.
func (s *Scheduler) recordKickSummary(agentName string, issues []github.Issue) {
	var parts, refs []string
	for _, issue := range issues {
		ref := fmt.Sprintf("#%d", issue.Number)
		if issue.Repo != "" {
			ref = issue.Repo + ref
			refs = append(refs, ref)
		}
		part := ref + " " + strings.Join(strings.Fields(issue.Title), " ")
		if len(issue.Labels) > 0 {
			part += " [" + strings.Join(issue.Labels, ", ") + "]"
		}
		parts = append(parts, part)
	}
	text := strings.Join(parts, "; ")
	if r := []rune(text); len(r) > kickSummaryMaxRunes {
		text = string(r[:kickSummaryMaxRunes])
	}
	id := fmt.Sprintf("%s#%d", agentName, s.kickSeq.Add(1))
	s.kickSummaries.Store(agentName, KickSummary{ID: id, Text: text, Refs: refs})
}

// KickSummary returns the summary of the most recent kick primed for
// agentName; ok is false before the first one.
func (s *Scheduler) KickSummary(agentName string) (KickSummary, bool) {
	v, ok := s.kickSummaries.Load(agentName)
	if !ok {
		return KickSummary{}, false
	}
	sum, ok := v.(KickSummary)
	return sum, ok
}

// kickContextFor is the kick context a scoped knowledge entry is matched
// against (#17045): the base lane name (a replica resolves to the agent it
// replicates) and the union of the primed issues' labels. File paths are not
// known on the kick path, so entries scoped by paths alone wait for a caller
// that has them.
func kickContextFor(cfg *config.Config, agentName string, issues []github.Issue) knowledge.KickContext {
	kc := knowledge.KickContext{Lane: cfg.BaseAgentName(agentName)}
	seen := make(map[string]bool)
	for _, issue := range issues {
		for _, label := range issue.Labels {
			lower := strings.ToLower(strings.TrimSpace(label))
			if lower == "" || seen[lower] {
				continue
			}
			seen[lower] = true
			kc.Labels = append(kc.Labels, lower)
		}
	}
	return kc
}

// extractKeywords pulls searchable terms from issue labels and titles.
// Title words are included because labels alone are often all noise
// (triage/accepted, kind/bug) and produce zero keywords after filtering.
func extractKeywords(issues []github.Issue) []string {
	seen := make(map[string]bool)
	var keywords []string

	for _, issue := range issues {
		for _, label := range issue.Labels {
			lower := strings.ToLower(label)
			if !seen[lower] && !isNoiseLabel(lower) {
				keywords = append(keywords, lower)
				seen[lower] = true
			}
		}

		if issue.ComplexityTier != "" {
			tier := strings.ToLower(issue.ComplexityTier)
			if !seen[tier] {
				keywords = append(keywords, tier)
				seen[tier] = true
			}
		}

		for _, word := range splitTitleWords(issue.Title) {
			if !seen[word] && !isNoiseWord(word) {
				keywords = append(keywords, word)
				seen[word] = true
			}
		}
	}

	return keywords
}

// splitTitleWords extracts lowercase words from an issue title, dropping
// short words and punctuation.
func splitTitleWords(title string) []string {
	const minWordLen = 3
	var words []string
	for _, word := range strings.Fields(strings.ToLower(title)) {
		clean := strings.TrimFunc(word, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_'
		})
		if len(clean) >= minWordLen {
			words = append(words, clean)
		}
	}
	return words
}

var noiseWords = map[string]bool{
	"the": true, "and": true, "for": true, "not": true,
	"are": true, "but": true, "with": true, "this": true,
	"that": true, "from": true, "have": true, "has": true,
	"was": true, "were": true, "been": true, "being": true,
	"does": true, "did": true, "will": true, "would": true,
	"should": true, "could": true, "can": true, "may": true,
	"add": true, "fix": true, "update": true, "remove": true,
	"issue": true, "bug": true, "error": true, "when": true,
	"after": true, "before": true, "into": true, "about": true,
}

func isNoiseWord(word string) bool {
	return noiseWords[word]
}

func keywordSample(keywords []string) string {
	const maxSampleKeywords = 8
	n := len(keywords)
	if n > maxSampleKeywords {
		n = maxSampleKeywords
	}
	return strings.Join(keywords[:n], ", ")
}

var noiseLabels = map[string]bool{
	"triage/accepted":  true,
	"ai-fix-requested": true,
	"kind/bug":         true,
	"kind/feature":     true,
	"kind/task":        true,
	"good first issue": true,
	"help wanted":      true,
	"hold":             true,
}

func isNoiseLabel(label string) bool {
	return noiseLabels[label]
}
