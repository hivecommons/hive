package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/beads"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

const (
	beadSynthDefaultScheduleHours = 1
	beadSynthDailyScheduleHours   = 24
	beadSynthMaxBodyLen           = 500
	beadSynthDedupSearchLimit     = 5
	beadSynthHighPriorityBoost    = 0.1

	beadSynthMetaKeySynthesizedAt = "synthesized_at"
	beadSynthMetaKeySkippedAt     = "synthesis_skipped_at"

	prDescriptionMaxLen = 300
	prEnricherCacheSize = 200

	prEnricherMissCacheSize      = 5000
	prEnricherMissTTLEnv         = "HIVE_BEAD_SYNTH_MISS_TTL"
	prEnricherDefaultMissTTL     = 24 * time.Hour
	prEnricherMaxAPICallsEnv     = "HIVE_BEAD_SYNTH_MAX_API_CALLS"
	prEnricherDefaultMaxAPICalls = 40
	prEnricherUnlimitedAPICalls  = 0
)

// BeadSynthesizer periodically scans completed beads across all agents and
// synthesizes them into wiki facts for the shared knowledge layer.
type BeadSynthesizer struct {
	beadStores       map[string]*beads.Store
	knowledgeAPI     *KnowledgeAPI
	config           BeadSynthesizerConfig
	logger           *slog.Logger
	vaultBaseDir     string
	enricher         *PREnricher
	lifecycleManager *BeadLifecycleManager
	graphStore       *GraphStore
	publisher        *beadPublishBatch

	mu      sync.Mutex
	cancel  context.CancelFunc
	running bool
}

// SetGraphStore attaches a graph store so synthesized facts emit relationship triples.
func (s *BeadSynthesizer) SetGraphStore(gs *GraphStore) {
	s.graphStore = gs
}

// NewBeadSynthesizer creates a synthesizer that bridges bead stores to the wiki.
func NewBeadSynthesizer(
	stores map[string]*beads.Store,
	api *KnowledgeAPI,
	config BeadSynthesizerConfig,
	logger *slog.Logger,
	ghClient *gh.Client,
) *BeadSynthesizer {
	s := &BeadSynthesizer{
		beadStores:   stores,
		knowledgeAPI: api,
		config:       config,
		logger:       logger,
		vaultBaseDir: config.VaultPath,
	}

	if ghClient != nil && config.Org != "" {
		s.enricher = NewPREnricher(ghClient, config.Org, config.Repos, logger)
		s.enricher.maxAPICalls = beadSynthMaxAPICalls(config.MaxAPICallsPerCycle)
	}

	if config.RetentionPolicy != nil {
		s.lifecycleManager = NewBeadLifecycleManager(stores, config.RetentionPolicy, logger)
	}

	return s
}

// SetLifecycleManager attaches or replaces the lifecycle manager.
func (s *BeadSynthesizer) SetLifecycleManager(lm *BeadLifecycleManager) {
	s.lifecycleManager = lm
}

// Start runs the synthesis loop in the background until ctx is cancelled.
func (s *BeadSynthesizer) Start(ctx context.Context) {
	interval := ParseSynthSchedule(s.config.Schedule)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	s.runOnce(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runOnce(ctx)
		}
	}
}

// StartBackground launches the synthesis loop in a goroutine and tracks its
// lifecycle so it can be stopped and restarted via the dashboard toggle. The
// loop runs under the named panic guard (#28086).
func (s *BeadSynthesizer) StartBackground(parent context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	s.running = true
	spawnBackgroundLoop(s.logger, "knowledge-bead-synthesizer", func() {
		s.Start(ctx)
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	})
}

// Stop cancels the background synthesis loop.
func (s *BeadSynthesizer) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

// IsRunning returns whether the background synthesis loop is active.
func (s *BeadSynthesizer) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

func (s *BeadSynthesizer) runOnce(ctx context.Context) {
	count, err := s.RunSynthesis(ctx)
	if err != nil {
		s.logger.Warn("bead synthesis cycle failed", "error", err)
		return
	}
	if count > 0 {
		s.logger.Info("bead synthesis cycle complete", "facts_synthesized", count)
	}

	if s.lifecycleManager != nil {
		archived, err := s.lifecycleManager.RunCulling(ctx)
		if err != nil {
			s.logger.Warn("bead lifecycle culling failed", "error", err)
		} else if archived > 0 {
			s.logger.Info("bead lifecycle culling complete", "beads_archived", archived)
		}
	}

	if s.enricher != nil {
		s.enricher.ClearCache()
	}
}

// beadCandidate pairs a bead with its source agent for provenance tracking.
type beadCandidate struct {
	bead  *beads.Bead
	agent string
}

// RunSynthesis scans all bead stores for unsynthesized done/closed beads,
// classifies them into facts, deduplicates, and ingests into the wiki.
func (s *BeadSynthesizer) RunSynthesis(ctx context.Context) (int, error) {
	s.mu.Lock()
	publisher := s.publisher
	s.mu.Unlock()
	// Flush even when there are no new candidates: daily batches and failed
	// publishes must not depend on another bead completing to be retried.
	defer func() {
		if err := publisher.flush(ctx); err != nil {
			s.logger.Warn("bead fact publish failed; batch retained", "error", err)
		}
	}()
	var candidates []beadCandidate

	for agentName, store := range s.beadStores {
		if err := store.Reload(); err != nil {
			s.logger.Warn("failed to reload bead store", "agent", agentName, "error", err)
			continue
		}

		for _, b := range store.Unsynthesized() {
			candidates = append(candidates, beadCandidate{bead: b, agent: agentName})
		}
	}

	if len(candidates) == 0 {
		return 0, nil
	}

	if s.enricher != nil {
		s.enricher.BeginCycle()
	}

	var classified []classifiedFact
	for _, c := range candidates {
		if s.shouldSkipSynthesisCandidate(c.bead) {
			continue
		}
		factType, confidence := ClassifyBead(c.bead)
		if factType == "" {
			continue
		}
		if confidence < s.config.MinConfidence {
			continue
		}

		body, markSkipped := s.buildEnrichedBody(ctx, c.bead, c.agent)
		if body == "" {
			if markSkipped {
				s.markSynthesisSkipped(c)
			}
			continue
		}

		fact := ExtractedFact{
			Title:      c.bead.Title,
			Body:       body,
			Type:       factType,
			Confidence: confidence,
			Tags:       extractBeadTags(c.bead),
			Related:    s.resolveBeadRelations(c.bead, c.agent),
			SourcePR:   fmt.Sprintf("bead:%s/%s", c.agent, c.bead.ID),
			SourceDate: c.bead.UpdatedAt.Time,
		}
		fact.Sensitive = IsSensitiveFact(fact)

		classified = append(classified, classifiedFact{fact: fact, candidate: c})
	}

	deduped := s.deduplicate(ctx, classified)

	cap := s.config.MaxFactsPerCycle
	if cap > 0 && len(deduped) > cap {
		deduped = deduped[:cap]
	}

	ingested := 0
	for _, cf := range deduped {
		if err := s.ingestFact(ctx, cf.fact); err != nil {
			s.logger.Warn("failed to ingest bead fact",
				"bead_id", cf.candidate.bead.ID,
				"agent", cf.candidate.agent,
				"error", err,
			)
			continue
		}

		publisher.enqueue(cf.fact)

		s.markBead(cf.candidate, beadSynthMetaKeySynthesizedAt, "failed to mark bead as synthesized")

		ingested++
	}

	return ingested, nil
}

func (s *BeadSynthesizer) shouldSkipSynthesisCandidate(b *beads.Bead) bool {
	if b == nil {
		return true
	}
	skippedAt := strings.TrimSpace(b.Meta(beadSynthMetaKeySkippedAt))
	if skippedAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, skippedAt)
	if err != nil {
		return false
	}
	return !time.Now().UTC().After(t.Add(beadSynthMissTTL()))
}

func (s *BeadSynthesizer) markSynthesisSkipped(c beadCandidate) {
	s.markBead(c, beadSynthMetaKeySkippedAt, "failed to mark bead synthesis skipped")
}

// markBead stamps a synthesis marker on a candidate's bead. The bead can be
// archived or removed while the cycle waits on GitHub or the wiki, and a bead
// that is gone needs no marker (hivecommons/hive#27956).
func (s *BeadSynthesizer) markBead(c beadCandidate, key, failureMsg string) {
	store := s.beadStores[c.agent]
	if store == nil {
		return
	}
	err := store.SetMetadata(c.bead.ID, key, time.Now().UTC().Format(time.RFC3339))
	switch {
	case errors.Is(err, beads.ErrNotFound):
		s.logger.Debug("bead removed before it could be marked",
			"bead_id", c.bead.ID, "agent", c.agent, "marker", key)
	case err != nil:
		s.logger.Warn(failureMsg,
			"bead_id", c.bead.ID,
			"agent", c.agent,
			"error", err,
		)
	}
}

// ClassifyBead maps a bead's type and metadata to a wiki FactType and confidence score.
func ClassifyBead(b *beads.Bead) (FactType, float64) {
	findingType := b.Meta("finding_type")

	var factType FactType
	var confidence float64

	switch b.Type {
	case beads.TypeBug:
		if findingType == "regression" {
			factType = FactRegression
			confidence = 0.8
		} else {
			factType = FactGotcha
			confidence = 0.7
		}

	case beads.TypeDecision:
		factType = FactDecision
		confidence = 0.7

	case beads.TypeAdvisory:
		switch findingType {
		case "pattern", "convention":
			factType = FactPattern
			confidence = 0.6
		case "security", "vulnerability":
			factType = FactGotcha
			confidence = 0.8
		case "test", "coverage":
			factType = FactTestScaff
			confidence = 0.5
		default:
			factType, confidence = classifyByKeywords(b.Notes)
			if factType == "" {
				factType = FactPattern
				confidence = 0.5
			}
		}

	case beads.TypeFeature:
		factType = FactPattern
		confidence = 0.5

	case beads.TypeEpic:
		factType = FactDecision
		confidence = 0.6

	case beads.TypeTask:
		factType = FactPattern
		confidence = 0.4

	case beads.TypeChore:
		return "", 0

	default:
		return "", 0
	}

	if refined, refConf := classifyByKeywords(b.Notes); refined != "" && refConf > confidence {
		factType = refined
		confidence = refConf
	}

	if b.Priority <= beads.PriorityHigh {
		confidence += beadSynthHighPriorityBoost
		if confidence > 1.0 {
			confidence = 1.0
		}
	}

	return factType, confidence
}

// classifyByKeywords scans text for knowledge signal keywords.
func classifyByKeywords(text string) (FactType, float64) {
	if text == "" {
		return "", 0
	}
	lower := strings.ToLower(text)

	switch {
	case containsAny(lower, "regression", "broke", "broke again", "reverted"):
		return FactRegression, 0.8
	case containsAny(lower, "always", "never", "must", "do not", "don't"):
		return FactGotcha, 0.7
	case containsAny(lower, "decided", "agreed", "going forward", "from now on"):
		return FactDecision, 0.7
	case containsAny(lower, "pattern", "convention", "prefer", "should use", "best practice"):
		return FactPattern, 0.6
	case containsAny(lower, "test", "coverage", "mock", "fixture", "assert"):
		return FactTestScaff, 0.5
	default:
		return "", 0
	}
}

// BuildFactBody composes a structured fact body from a bead's fields.
func BuildFactBody(b *beads.Bead, agent string) string {
	var buf strings.Builder

	if b.Notes != "" {
		buf.WriteString(b.Notes)
		buf.WriteString("\n")
	}

	detail := b.Meta("detail")
	if detail != "" {
		buf.WriteString("\n")
		buf.WriteString(detail)
		buf.WriteString("\n")
	}

	var meta []string
	if file := b.Meta("file"); file != "" {
		meta = append(meta, "File: "+file)
	}
	if sev := b.Meta("severity"); sev != "" {
		meta = append(meta, "Severity: "+sev)
	}
	if rec := b.Meta("recommendation"); rec != "" {
		meta = append(meta, "Recommendation: "+rec)
	}
	if b.ExternalRef != "" {
		meta = append(meta, "External: "+b.ExternalRef)
	}
	meta = append(meta, fmt.Sprintf("Source: bead:%s/%s", agent, b.ID))

	if len(meta) > 0 {
		buf.WriteString("\n")
		for _, m := range meta {
			buf.WriteString("- ")
			buf.WriteString(m)
			buf.WriteString("\n")
		}
	}

	body := buf.String()
	if len([]rune(body)) > beadSynthMaxBodyLen {
		body = string([]rune(body)[:beadSynthMaxBodyLen]) + "..."
	}

	return body
}

// extractBeadTags pulls tags from bead notes using the same keyword approach as curator.
func extractBeadTags(b *beads.Bead) []string {
	return extractTags(b.Title + " " + b.Notes)
}

type classifiedFact struct {
	fact      ExtractedFact
	candidate beadCandidate
}

// deduplicate removes duplicate facts within the batch and against existing wiki entries.
func (s *BeadSynthesizer) deduplicate(ctx context.Context, classified []classifiedFact) []classifiedFact {
	seen := make(map[string]bool)
	var result []classifiedFact

	for _, cf := range classified {
		slug := slugify(cf.fact.Title)
		if seen[slug] {
			continue
		}
		seen[slug] = true

		existing := s.knowledgeAPI.SearchAllWithVaults(ctx, cf.fact.Title, "", beadSynthDedupSearchLimit)
		if hasMatchingFact(existing, cf.fact.Title) {
			s.logger.Debug("bead fact already in wiki, skipping",
				"title", cf.fact.Title,
				"bead_id", cf.candidate.bead.ID,
			)
			continue
		}

		result = append(result, cf)
	}

	return result
}

// hasMatchingFact checks if any existing fact closely matches the given title.
func hasMatchingFact(existing []Fact, title string) bool {
	normalizedTitle := strings.ToLower(strings.TrimSpace(title))
	for _, f := range existing {
		existingTitle := strings.ToLower(strings.TrimSpace(f.Title))
		if existingTitle == normalizedTitle {
			return true
		}
		if strings.Contains(existingTitle, normalizedTitle) || strings.Contains(normalizedTitle, existingTitle) {
			return true
		}
	}
	return false
}

// ingestFact tries CreateFact, falling back to writing a vault file if no
// HTTP endpoint is configured for the target layer.
func (s *BeadSynthesizer) ingestFact(ctx context.Context, fact ExtractedFact) error {
	req := CreateFactRequest{
		Title:      fact.Title,
		Body:       fact.Body,
		Type:       string(fact.Type),
		Tags:       fact.Tags,
		Layer:      s.config.TargetLayer,
		Confidence: fact.Confidence,
	}

	err := s.knowledgeAPI.CreateFact(ctx, req)
	// CreateFact refuses the reserved automation channel, which is this
	// synthesizer's own target; write it directly like the no-endpoint case.
	if err != nil && (strings.Contains(err.Error(), "no configured endpoint") || errors.Is(err, ErrReservedChannel)) {
		return s.writeFactToVault(fact)
	}
	return err
}

// writeFactToVault writes a fact as a markdown file with YAML frontmatter,
// following the pattern from obsidianSyncToFile.
func (s *BeadSynthesizer) writeFactToVault(fact ExtractedFact) error {
	dir := s.vaultBaseDir
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating vault dir: %w", err)
	}

	slug := vaultFileSlug(fact.Title)
	filename := strings.ReplaceAll(slug+".md", "/", "_")
	path := filepath.Join(dir, filename)

	var buf strings.Builder
	buf.WriteString("---\n")
	fmt.Fprintf(&buf, "title: %s\n", sanitizeFrontmatterValue(fact.Title))
	fmt.Fprintf(&buf, "type: %s\n", sanitizeFrontmatterValue(string(fact.Type)))
	fmt.Fprintf(&buf, "layer: %s\n", sanitizeFrontmatterValue(s.config.TargetLayer))
	fmt.Fprintf(&buf, "confidence: %.2f\n", fact.Confidence)
	if len(fact.Tags) > 0 {
		fmt.Fprintf(&buf, "tags: [%s]\n", sanitizeFrontmatterList(fact.Tags))
	}
	if len(fact.Related) > 0 {
		fmt.Fprintf(&buf, "related: [%s]\n", sanitizeFrontmatterList(fact.Related))
	}
	fmt.Fprintf(&buf, "source: %s\n", sanitizeFrontmatterValue(fact.SourcePR))
	fmt.Fprintf(&buf, "synthesized: %s\n", time.Now().UTC().Format(time.RFC3339))
	// Every synthesized entry carries a verifiable provenance timestamp
	// (#23961): the source PR's date when it is known, else the synthesis
	// time. It feeds the same freshness signal the confidence scoring and the
	// primer's aging gate read, so an entry ages from when it was proven,
	// not from when this feature shipped.
	verifiedAt := fact.SourceDate
	if verifiedAt.IsZero() {
		verifiedAt = time.Now().UTC()
	}
	fmt.Fprintf(&buf, "verified_at: %s\n", verifiedAt.Format(time.RFC3339))
	buf.WriteString("---\n\n")
	buf.WriteString(fact.Body)

	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(buf.String()), 0o644); err != nil {
		return fmt.Errorf("writing vault file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("renaming vault file: %w", err)
	}

	s.knowledgeAPI.triggerVaultReindex(dir)

	if s.graphStore != nil && len(fact.Related) > 0 {
		factSlug := slugify(fact.Title)
		for _, rel := range fact.Related {
			if err := s.graphStore.AddTriple(Triple{
				Subject:   factSlug,
				Predicate: "related_to",
				Object:    rel,
			}); err != nil {
				s.logger.Warn("failed to add graph triple",
					"subject", factSlug,
					"object", rel,
					"error", err,
				)
			}
		}
	}

	return nil
}

// resolveBeadRelations maps a bead's DependsOn IDs to fact slugs by looking up
// each dependent bead across all stores and slugifying its title, then enriches
// with tag-based matches from vault FileStores so facts sharing tags are linked.
func (s *BeadSynthesizer) resolveBeadRelations(b *beads.Bead, agent string) []string {
	seen := make(map[string]bool)
	var related []string

	selfSlug := slugify(b.Title)
	seen[selfSlug] = true

	for _, depID := range b.DependsOn {
		for _, store := range s.beadStores {
			dep, err := store.Get(depID)
			if err != nil || dep == nil {
				continue
			}
			slug := slugify(dep.Title)
			if slug != "" && !seen[slug] {
				seen[slug] = true
				related = append(related, slug)
			}
			break
		}
	}

	tags := extractBeadTags(b)
	tagRelated := s.findRelatedByTags(tags, seen)
	related = append(related, tagRelated...)

	return related
}

const maxTagRelatedFacts = 10

// findRelatedByTags searches all vault FileStores for facts that share at least
// one tag with the given set, returning their slugs (excluding already-seen ones).
func (s *BeadSynthesizer) findRelatedByTags(tags []string, seen map[string]bool) []string {
	if len(tags) == 0 {
		return nil
	}

	matches := make(map[string]int)
	for _, store := range s.knowledgeAPI.FileStores() {
		for _, tag := range tags {
			for _, fact := range store.ListPages(tag) {
				if seen[fact.Slug] {
					continue
				}
				matches[fact.Slug]++
			}
		}
	}

	if len(matches) == 0 {
		return nil
	}

	type scored struct {
		slug  string
		count int
	}
	ranked := make([]scored, 0, len(matches))
	for slug, count := range matches {
		ranked = append(ranked, scored{slug: slug, count: count})
	}
	sort.Slice(ranked, func(i, j int) bool {
		return ranked[i].count > ranked[j].count
	})

	cap := maxTagRelatedFacts
	if len(ranked) < cap {
		cap = len(ranked)
	}
	result := make([]string, cap)
	for i := 0; i < cap; i++ {
		result[i] = ranked[i].slug
		seen[ranked[i].slug] = true
	}
	return result
}

// buildEnrichedBody produces the fact body, enriching with GitHub PR data when possible.
// Returns empty string if the bead is too low-quality to synthesize.
func (s *BeadSynthesizer) buildEnrichedBody(ctx context.Context, b *beads.Bead, agent string) (string, bool) {
	baseBody := BuildFactBody(b, agent)

	enriched := ""
	enrichStatus := prFetchMiss
	if s.enricher != nil && b.ExternalRef != "" {
		enriched, enrichStatus = s.enricher.enrichBody(ctx, b, agent)
		if enriched != "" {
			return enriched, false
		}
		if enrichStatus == prFetchBudgetExhausted {
			return baseBody, false
		}
	}

	if isLowQualityBead(b) {
		s.logger.Debug("skipping low-quality bead",
			"bead_id", b.ID, "title", b.Title, "enrichment_attempted", enriched == "" && s.enricher != nil)
		return "", enrichStatus == prFetchMiss
	}

	return baseBody, false
}

// isLowQualityBead detects beads with no substantive content beyond the title.
func isLowQualityBead(b *beads.Bead) bool {
	if strings.TrimSpace(b.Notes) != "" {
		return false
	}
	if b.Meta("detail") != "" || b.Meta("recommendation") != "" {
		return false
	}
	return true
}

// CleanupVault removes low-quality facts from the vault directory that were
// previously synthesized without enrichment. Call at startup to purge junk.
func (s *BeadSynthesizer) CleanupVault() (int, error) {
	if s.vaultBaseDir == "" {
		return 0, nil
	}

	entries, err := os.ReadDir(s.vaultBaseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("reading vault dir: %w", err)
	}

	removed := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}

		path := filepath.Join(s.vaultBaseDir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}

		content := string(data)
		if isJunkFact(content) {
			if err := os.Remove(path); err != nil {
				s.logger.Warn("failed to remove junk fact", "path", path, "error", err)
				continue
			}
			removed++
		}
	}

	if removed > 0 {
		s.knowledgeAPI.triggerVaultReindex(s.vaultBaseDir)
	}

	return removed, nil
}

// isJunkFact detects vault files whose body contains only metadata lines
// (External/Source/Severity/File/Recommendation) with no substantive content.
func isJunkFact(content string) bool {
	bodyStart := strings.Index(content, "---\n")
	if bodyStart < 0 {
		return false
	}
	secondFence := strings.Index(content[bodyStart+4:], "---\n")
	if secondFence < 0 {
		return false
	}

	body := strings.TrimSpace(content[bodyStart+4+secondFence+4:])
	if body == "" {
		return true
	}

	lines := strings.Split(body, "\n")
	substantiveLines := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "- External:") ||
			strings.HasPrefix(trimmed, "- Source:") ||
			strings.HasPrefix(trimmed, "- Severity:") ||
			strings.HasPrefix(trimmed, "- File:") ||
			strings.HasPrefix(trimmed, "- Recommendation:") {
			continue
		}
		substantiveLines++
	}

	return substantiveLines == 0
}

// PREnricher fetches structured PR data from GitHub to produce meaningful
// fact bodies instead of just echoing bead titles.
type PREnricher struct {
	ghClient *gh.Client
	org      string
	repos    []string
	logger   *slog.Logger
	mu       sync.Mutex
	cache    map[string]*gh.PullRequest
	// misses records PR references that resolved to NOTHING, so they are not
	// re-fetched. This matters most for fetchPRFromRepos, whose repo-probing
	// fan-out costs len(repos) API calls per lookup — a stale bead referencing
	// a PR that exists nowhere used to cost the FULL fan-out on every
	// synthesizer cycle, forever. On a 39-repo hive that fan-out alone ran the
	// GitHub App installation over its entire hourly allowance (measured:
	// 235 GET /repos/*/*/pulls/{n} per minute during a pass, 60% of all API
	// traffic), and once the allowance is gone every other subsystem 403s for
	// the rest of the window. Bounded like cache; entries live for the
	// miss TTL, so dead issue refs do not burn the full repo fan-out every
	// hourly synthesis cycle while still allowing later-created PRs to be seen.
	misses      map[string]time.Time
	now         func() time.Time
	missTTL     time.Duration
	maxAPICalls int
	apiCalls    int
	// etags survives ClearCache so unchanged PRs revalidate with
	// If-None-Match; a 304 is not charged against the GitHub rate limit.
	etags map[string]prETagEntry
}

type prETagEntry struct {
	etag string
	pr   *gh.PullRequest
}

type prFetchStatus int

const (
	prFetchFound prFetchStatus = iota
	prFetchMiss
	prFetchTransient
	prFetchBudgetExhausted
)

var (
	ghRefPattern   = regexp.MustCompile(`^gh-(\d+)$`)
	repoRefPattern = regexp.MustCompile(`^(?:([^/]+)/)?([^#]+)#(\d+)$`)
)

// NewPREnricher creates an enricher with the given GitHub client and repo context.
func NewPREnricher(client *gh.Client, org string, repos []string, logger *slog.Logger) *PREnricher {
	return &PREnricher{
		ghClient:    client,
		org:         org,
		repos:       repos,
		logger:      logger,
		cache:       make(map[string]*gh.PullRequest),
		misses:      make(map[string]time.Time),
		now:         time.Now,
		missTTL:     beadSynthMissTTL(),
		maxAPICalls: beadSynthMaxAPICalls(0),
		etags:       make(map[string]prETagEntry),
	}
}

// BeginCycle resets per-cycle API accounting.
func (e *PREnricher) BeginCycle() {
	e.mu.Lock()
	e.apiCalls = 0
	e.mu.Unlock()
}

// ClearCache resets the positive in-memory PR cache between synthesis cycles
// and prunes expired misses. Negative misses intentionally survive cycles.
func (e *PREnricher) ClearCache() {
	e.mu.Lock()
	e.cache = make(map[string]*gh.PullRequest)
	e.pruneExpiredMissesLocked(e.now())
	e.mu.Unlock()
}

// EnrichBody fetches PR data for a bead's ExternalRef and builds a fact body
// with the PR description, labels, and change stats.
func (e *PREnricher) EnrichBody(ctx context.Context, b *beads.Bead, agent string) string {
	body, _ := e.enrichBody(ctx, b, agent)
	return body
}

func (e *PREnricher) enrichBody(ctx context.Context, b *beads.Bead, agent string) (string, prFetchStatus) {
	owner, repo, number := e.parseRef(b.ExternalRef)
	if number == 0 {
		return "", prFetchTransient
	}

	pr, status := e.fetchPRWithStatus(ctx, owner, repo, number)
	if pr == nil {
		return "", status
	}

	var buf strings.Builder

	desc := pr.GetBody()
	if desc != "" {
		desc = strings.TrimSpace(desc)
		if len([]rune(desc)) > prDescriptionMaxLen {
			desc = string([]rune(desc)[:prDescriptionMaxLen]) + "..."
		}
		buf.WriteString(desc)
		buf.WriteString("\n")
	}

	buf.WriteString("\n")

	if changed := pr.GetChangedFiles(); changed > 0 {
		fmt.Fprintf(&buf, "- Changed: %d files (+%d, -%d)\n",
			changed, pr.GetAdditions(), pr.GetDeletions())
	}

	var labelNames []string
	for _, l := range pr.Labels {
		labelNames = append(labelNames, l.GetName())
	}
	if len(labelNames) > 0 {
		fmt.Fprintf(&buf, "- Labels: %s\n", strings.Join(labelNames, ", "))
	}

	if mergedAt := pr.GetMergedAt(); !mergedAt.IsZero() {
		fmt.Fprintf(&buf, "- Merged: %s\n", mergedAt.Format("2006-01-02"))
	}

	fmt.Fprintf(&buf, "- Source: bead:%s/%s\n", agent, b.ID)

	body := buf.String()
	if len([]rune(body)) > beadSynthMaxBodyLen {
		body = string([]rune(body)[:beadSynthMaxBodyLen]) + "..."
	}

	return body, prFetchFound
}

// parseRef extracts owner, repo, and PR number from an ExternalRef string.
func (e *PREnricher) parseRef(ref string) (string, string, int) {
	if m := ghRefPattern.FindStringSubmatch(ref); m != nil {
		n, _ := strconv.Atoi(m[1])
		return e.org, "", n
	}

	ref = strings.TrimPrefix(ref, "gh-")

	if m := repoRefPattern.FindStringSubmatch(ref); m != nil {
		owner := m[1]
		if owner == "" {
			owner = e.org
		}
		repo := m[2]
		n, _ := strconv.Atoi(m[3])
		return owner, repo, n
	}

	return "", "", 0
}

// fetchPR retrieves a PR from GitHub, using the in-memory cache first.
func (e *PREnricher) fetchPR(ctx context.Context, owner, repo string, number int) *gh.PullRequest {
	pr, _ := e.fetchPRWithStatus(ctx, owner, repo, number)
	return pr
}

func (e *PREnricher) fetchPRWithStatus(ctx context.Context, owner, repo string, number int) (*gh.PullRequest, prFetchStatus) {
	if e.ghClient == nil {
		return nil, prFetchTransient
	}
	if repo == "" {
		return e.fetchPRFromReposWithStatus(ctx, owner, number)
	}

	key := fmt.Sprintf("%s/%s#%d", owner, repo, number)

	e.mu.Lock()
	now := e.now()
	if cached, ok := e.cache[key]; ok {
		e.mu.Unlock()
		return cached, prFetchFound
	}
	if e.isMissCachedLocked(key, now) {
		e.mu.Unlock()
		return nil, prFetchMiss
	}
	if !e.reserveAPICallLocked() {
		e.mu.Unlock()
		return nil, prFetchBudgetExhausted
	}
	e.mu.Unlock()

	pr, resp, err := e.getPRConditional(ctx, key, owner, repo, number)
	if err != nil {
		// Only a definitive 404 is a cacheable miss. A transient failure
		// (rate limit, network) must stay retryable, or one bad window would
		// wrongly blacklist real PRs for the rest of the run.
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			e.mu.Lock()
			e.cacheMissLocked(key, e.now())
			e.mu.Unlock()
		}
		e.logger.Debug("failed to fetch PR for enrichment",
			"owner", owner, "repo", repo, "number", number, "error", err)
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return nil, prFetchMiss
		}
		return nil, prFetchTransient
	}

	e.mu.Lock()
	if len(e.cache) < prEnricherCacheSize {
		e.cache[key] = pr
	}
	e.mu.Unlock()

	return pr, prFetchFound
}

// getPRConditional GETs a PR, sending If-None-Match when a previous body is
// remembered and returning that body on 304.
func (e *PREnricher) getPRConditional(ctx context.Context, key, owner, repo string, number int) (*gh.PullRequest, *gh.Response, error) {
	req, err := e.ghClient.NewRequest("GET", fmt.Sprintf("repos/%v/%v/pulls/%d", owner, repo, number), nil)
	if err != nil {
		return nil, nil, err
	}
	e.mu.Lock()
	prev, hadPrev := e.etags[key]
	e.mu.Unlock()
	if hadPrev {
		req.Header.Set("If-None-Match", prev.etag)
	}

	pr := new(gh.PullRequest)
	resp, err := e.ghClient.Do(hgithub.WithRESTCaller(ctx, "hive:bead_synthesizer"), req, pr)
	if resp != nil && resp.StatusCode == http.StatusNotModified && hadPrev {
		return prev.pr, resp, nil
	}
	if err != nil {
		return nil, resp, err
	}
	if etag := resp.Header.Get("ETag"); etag != "" {
		e.mu.Lock()
		if _, ok := e.etags[key]; ok || len(e.etags) < prEnricherMissCacheSize {
			e.etags[key] = prETagEntry{etag: etag, pr: pr}
		}
		e.mu.Unlock()
	}
	return pr, resp, nil
}

// fetchPRFromRepos tries each configured repo to find the PR.
//
// This fan-out is the expensive path: len(repos) API calls to answer one
// lookup, and the full count when the PR exists nowhere. The per-repo 404s are
// negative-cached by fetchPR, so a miss costs the fan-out ONCE per run instead
// of once per bead per cycle; the fan-out-level miss is cached here too so
// repeated references to the same dead number skip the loop entirely.
func (e *PREnricher) fetchPRFromRepos(ctx context.Context, owner string, number int) *gh.PullRequest {
	pr, _ := e.fetchPRFromReposWithStatus(ctx, owner, number)
	return pr
}

func (e *PREnricher) fetchPRFromReposWithStatus(ctx context.Context, owner string, number int) (*gh.PullRequest, prFetchStatus) {
	fanKey := fmt.Sprintf("%s/*#%d", owner, number)
	e.mu.Lock()
	if e.isMissCachedLocked(fanKey, e.now()) {
		e.mu.Unlock()
		return nil, prFetchMiss
	}
	e.mu.Unlock()

	allMisses := true
	for _, repo := range e.repos {
		pr, status := e.fetchPRWithStatus(ctx, owner, repo, number)
		if pr != nil {
			return pr, prFetchFound
		}
		switch status {
		case prFetchBudgetExhausted:
			return nil, prFetchBudgetExhausted
		case prFetchMiss:
		default:
			allMisses = false
		}
	}
	if allMisses {
		e.mu.Lock()
		e.cacheMissLocked(fanKey, e.now())
		e.mu.Unlock()
		return nil, prFetchMiss
	}
	return nil, prFetchTransient
}

func (e *PREnricher) isMissCachedLocked(key string, now time.Time) bool {
	until, ok := e.misses[key]
	if !ok {
		return false
	}
	if now.After(until) {
		delete(e.misses, key)
		return false
	}
	return true
}

func (e *PREnricher) cacheMissLocked(key string, now time.Time) {
	if e.missTTL <= 0 {
		return
	}
	e.pruneExpiredMissesLocked(now)
	e.misses[key] = now.Add(e.missTTL)
	e.evictOldestMissesLocked()
}

func (e *PREnricher) pruneExpiredMissesLocked(now time.Time) {
	for key, until := range e.misses {
		if now.After(until) {
			delete(e.misses, key)
		}
	}
}

func (e *PREnricher) evictOldestMissesLocked() {
	for len(e.misses) > prEnricherMissCacheSize {
		var victim string
		var oldest time.Time
		for key, until := range e.misses {
			if victim == "" || until.Before(oldest) {
				victim = key
				oldest = until
			}
		}
		if victim == "" {
			return
		}
		delete(e.misses, victim)
	}
}

func (e *PREnricher) reserveAPICallLocked() bool {
	if e.maxAPICalls == prEnricherUnlimitedAPICalls {
		return true
	}
	if e.apiCalls >= e.maxAPICalls {
		return false
	}
	e.apiCalls++
	return true
}

func beadSynthMissTTL() time.Duration {
	raw := strings.TrimSpace(os.Getenv(prEnricherMissTTLEnv))
	if raw == "" {
		return prEnricherDefaultMissTTL
	}
	if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
		return d
	}
	if hours, err := strconv.Atoi(raw); err == nil && hours >= 0 {
		return time.Duration(hours) * time.Hour
	}
	return prEnricherDefaultMissTTL
}

// beadSynthMaxAPICalls resolves the per-cycle cap: the env var wins, then the
// configured value, then the default.
func beadSynthMaxAPICalls(configured int) int {
	fallback := prEnricherDefaultMaxAPICalls
	if configured > 0 {
		fallback = configured
	}
	raw := strings.TrimSpace(os.Getenv(prEnricherMaxAPICallsEnv))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}

// ParseSynthSchedule converts a schedule string to a duration.
func ParseSynthSchedule(schedule string) time.Duration {
	switch strings.ToLower(strings.TrimSpace(schedule)) {
	case "daily":
		return time.Duration(beadSynthDailyScheduleHours) * time.Hour
	case "hourly", "":
		return time.Duration(beadSynthDefaultScheduleHours) * time.Hour
	default:
		return time.Duration(beadSynthDefaultScheduleHours) * time.Hour
	}
}

// maxVaultSlugLen keeps "<slug>.md.tmp" well under the 255-byte NAME_MAX.
const maxVaultSlugLen = 200

// vaultFileSlug slugs a title for use as a vault filename. Slugs within the
// limit are unchanged; longer ones are truncated with a short hash suffix of
// the full slug so distinct long titles stay distinct.
func vaultFileSlug(title string) string {
	slug := slugify(title)
	if len(slug) <= maxVaultSlugLen {
		return slug
	}
	sum := sha256.Sum256([]byte(slug))
	suffix := hex.EncodeToString(sum[:])[:8]
	return strings.TrimRight(slug[:maxVaultSlugLen-len(suffix)-1], "-") + "-" + suffix
}
