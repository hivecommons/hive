package dashboard

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/knowledge"
	"github.com/hivecommons/hive/pkg/knowledge/climemory"
)

func (s *Server) handleKnowledgeToggle(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	s.deps.Config.Knowledge.Enabled = body.Enabled

	// The KnowledgeAPI is kept on disable: the bead synthesizer and vault
	// browsing use it regardless of knowledge.enabled, and ensureKnowledge
	// would only recreate a poorer one (no boot-connected vaults or git
	// sources) on the next poll. What knowledge.enabled gates is the kick
	// primer, handled below (#9231).
	if body.Enabled && s.deps.Knowledge == nil {
		layers := make([]knowledge.LayerConfig, len(s.deps.Config.Knowledge.Layers))
		for i, l := range s.deps.Config.Knowledge.Layers {
			layers[i] = knowledge.LayerConfig{Type: knowledge.LayerType(l.Type), Path: l.Path, URL: l.URL, Shared: l.Shared}
		}
		kcfg := knowledge.KnowledgeConfig{
			Enabled: true,
			Engine:  s.deps.Config.Knowledge.Engine,
			Layers:  layers,
			Primer: knowledge.PrimerConfig{
				MaxFacts:      s.deps.Config.Knowledge.Primer.MaxFacts,
				MergeStrategy: s.deps.Config.Knowledge.Primer.MergeStrategy,
				MaxBytes:      s.deps.Config.Knowledge.Primer.MaxBytes,
			},
		}
		api := knowledge.NewKnowledgeAPI(layers, kcfg, s.deps.Logger)
		s.deps.Knowledge = api
	}

	var primer KnowledgePrimerStatus
	if s.deps.KnowledgePrimer != nil {
		primer = s.deps.KnowledgePrimer.SetKnowledgePrimer(body.Enabled)
	} else {
		primer = noKnowledgePrimerControlStatus(s.deps.Config)
	}

	if s.deps.BeadSynthesizer != nil {
		if body.Enabled && s.deps.Config.Knowledge.BeadSynthesizer.IsEnabled() {
			s.deps.BeadSynthesizer.StartBackground(s.deps.Ctx)
			s.logger.Info("bead synthesizer started via knowledge toggle")
		} else if !body.Enabled {
			s.deps.BeadSynthesizer.Stop()
			s.logger.Info("bead synthesizer stopped via knowledge toggle")
		}
	}

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after knowledge toggle", "error", err)
	}
	s.auditFromRequest(r, "knowledge_toggle", auditDetail("enabled", fmt.Sprintf("%v", body.Enabled)), "")
	s.refreshAndPersist()
	jsonResponse(w, map[string]interface{}{
		"ok":      true,
		"status":  "updated",
		"enabled": fmt.Sprintf("%v", body.Enabled),
		"primer":  primer,
	})
}

// knowledgePrimerStatus reports whether kicks are primed with knowledge —
// the dashboard's meaning of knowledge "enabled" (#9231).
func (s *Server) knowledgePrimerStatus() KnowledgePrimerStatus {
	if s.deps == nil {
		return noKnowledgePrimerControlStatus(nil)
	}
	if s.deps.KnowledgePrimer != nil {
		return s.deps.KnowledgePrimer.KnowledgePrimerStatus()
	}
	return noKnowledgePrimerControlStatus(s.deps.Config)
}

// noKnowledgePrimerControlStatus is the status when no process-side primer
// control is wired: no primer can be registered live, so a persisted
// knowledge.enabled: true only takes effect after a restart.
func noKnowledgePrimerControlStatus(cfg *config.Config) KnowledgePrimerStatus {
	st := KnowledgePrimerStatus{Sources: []knowledge.PrimerSource{}}
	if cfg != nil && cfg.Knowledge.Enabled {
		st.RestartRequired = true
		st.RestartReason = "knowledge.enabled is saved, but this process cannot register a kick primer live; restart the hive to prime kicks"
	}
	return st
}

func (s *Server) handleBeadSynthStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.Config.Knowledge.BeadSynthesizer
	running := false
	if s.deps.BeadSynthesizer != nil {
		running = s.deps.BeadSynthesizer.IsRunning()
	}
	jsonResponse(w, map[string]interface{}{
		"enabled":             cfg.IsEnabled(),
		"running":             running,
		"schedule":            cfg.Schedule,
		"min_confidence":      cfg.MinConfidence,
		"target_layer":        cfg.TargetLayer,
		"max_facts_per_cycle": cfg.MaxFactsPerCycle,
		"vault_path":          cfg.VaultPath,
	})
}

func (s *Server) handleBeadSynthToggle(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	enabled := body.Enabled
	s.deps.Config.Knowledge.BeadSynthesizer.Enabled = &enabled

	if s.deps.BeadSynthesizer != nil {
		if enabled {
			s.deps.BeadSynthesizer.StartBackground(s.deps.Ctx)
			s.logger.Info("bead synthesizer enabled via dashboard")
		} else {
			s.deps.BeadSynthesizer.Stop()
			s.logger.Info("bead synthesizer disabled via dashboard")
		}
	}

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after bead-synth toggle", "error", err)
	}
	s.auditFromRequest(r, "bead_synth_toggle", auditDetail("enabled", fmt.Sprintf("%v", enabled)), "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated", "bead_synthesizer_enabled": fmt.Sprintf("%v", enabled)})
}

func (s *Server) handleKnowledgeList(w http.ResponseWriter, r *http.Request) {
	states, ok := knowledgeListStates(w, r)
	if !ok {
		return
	}
	if !s.ensureKnowledge() {
		jsonResponse(w, map[string]interface{}{"enabled": false, "facts": []interface{}{}})
		return
	}

	includeStates, err := knowledgeIncludeStates(r)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	limit, offset := knowledgeListPagination(r)
	typeFilter := r.URL.Query().Get("type")
	all := s.deps.Knowledge.SearchAllWithVaults(s.deps.Ctx, "", typeFilter, 0)
	var facts []knowledge.Fact
	if len(states) > 0 {
		facts = filterFactsByExactState(all, states)
	} else {
		facts = knowledge.FilterByLifecycle(all, includeStates)
	}
	facts = filterFactsByAllTags(facts, splitCSV(r.URL.Query().Get("tag")))
	facts = s.filterHiddenInboxFacts(r, facts)
	// Search merges multiple stores; impose a stable order before slicing pages.
	sort.SliceStable(facts, func(i, j int) bool {
		if facts[i].Layer != facts[j].Layer {
			return facts[i].Layer < facts[j].Layer
		}
		return facts[i].Slug < facts[j].Slug
	})
	total := len(facts)
	if offset > total {
		offset = total
	}
	end := offset + min(limit, total-offset)
	page := append([]knowledge.Fact{}, facts[offset:end]...)
	jsonResponse(w, map[string]interface{}{
		"enabled":  true,
		"count":    len(page),
		"total":    total,
		"limit":    limit,
		"offset":   offset,
		"has_more": end < total,
		"facts":    page,
	})
}

// knowledgeListStates parses the list's ?state= filter, a comma-separated
// list of lifecycle states (or "all") that the listed facts must be in.
// Listing any state other than approved exposes unapproved knowledge, so it
// requires a verified owner and is refused, not silently clamped, otherwise.
func knowledgeListStates(w http.ResponseWriter, r *http.Request) ([]knowledge.LifecycleState, bool) {
	states, err := knowledge.ParseLifecycleStates(r.URL.Query().Get("state"))
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return nil, false
	}
	for _, st := range states {
		if st != knowledge.StateApproved {
			if !requireOwnerRole(w, r) {
				return nil, false
			}
			break
		}
	}
	return states, true
}

// filterFactsByExactState keeps only facts whose effective lifecycle state is
// listed in states, with State populated.
func filterFactsByExactState(facts []knowledge.Fact, states []knowledge.LifecycleState) []knowledge.Fact {
	out := make([]knowledge.Fact, 0, len(facts))
	for _, f := range facts {
		st := f.EffectiveState()
		for _, want := range states {
			if st == want {
				f.State = st
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// filterFactsByAllTags keeps facts carrying every tag (case-insensitive).
func filterFactsByAllTags(facts []knowledge.Fact, tags []string) []knowledge.Fact {
	if len(tags) == 0 {
		return facts
	}
	out := make([]knowledge.Fact, 0, len(facts))
	for _, f := range facts {
		if factHasAllTags(f, tags) {
			out = append(out, f)
		}
	}
	return out
}

func factHasAllTags(f knowledge.Fact, tags []string) bool {
	for _, want := range tags {
		found := false
		for _, t := range f.Tags {
			if strings.EqualFold(strings.TrimSpace(t), want) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// knowledgeListPagination bounds list responses, including omitted or invalid limits.
func knowledgeListPagination(r *http.Request) (limit, offset int) {
	limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// titleCaseWords capitalizes the first letter following each run of
// whitespace, replicating the exact word-boundary rule of the deprecated
// strings.Title (boundary = unicode.IsSpace, not "non-letter" — so
// underscore-joined identifiers like "test_scaffold" are left as
// "Test_scaffold", matching prior output byte-for-byte). It exists only as a
// dependency-free fallback for a fact type absent from typeLabels;
// golang.org/x/text/cases is not a module dependency here.
func titleCaseWords(s string) string {
	prevSpace := true
	return strings.Map(func(r rune) rune {
		if prevSpace && unicode.IsLetter(r) {
			r = unicode.ToTitle(r)
		}
		prevSpace = unicode.IsSpace(r)
		return r
	}, s)
}

func (s *Server) handleKnowledgeExport(w http.ResponseWriter, r *http.Request) {
	contributorExport := s.contributorKnowledgeExport(r)
	if !s.allowKnowledgeExport(w, r) {
		return
	}

	if !s.ensureKnowledge() {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = w.Write([]byte("# Agent Knowledge\n\nKnowledge base not available.\n"))
		return
	}

	// The export seeds contributor agents' startup context, so it carries
	// approved knowledge only, whoever asks (#14546).
	facts := knowledge.FilterByLifecycle(s.deps.Knowledge.SearchAllWithVaults(s.deps.Ctx, "", "", 0), nil)
	facts = s.filterHiddenInboxFacts(r, facts)

	grouped := make(map[string][]knowledge.Fact)
	for _, f := range facts {
		t := string(f.Type)
		if t == "" {
			t = "general"
		}
		grouped[t] = append(grouped[t], f)
	}

	typeLabels := map[string]string{
		"pattern":       "Patterns",
		"gotcha":        "Gotchas",
		"decision":      "Decisions",
		"regression":    "Regressions",
		"test_scaffold": "Test Scaffolds",
		"integration":   "Integration",
		"coverage_rule": "Coverage Rules",
		"idea":          "Ideas",
		"vision":        "Vision",
		"constitution":  "Constitution",
		"requirement":   "Requirements",
		"constraint":    "Constraints",
		"stakeholder":   "Stakeholders",
		"general":       "General",
	}

	var sb strings.Builder
	sb.WriteString("# Agent Knowledge\n\n")
	sb.WriteString("This file is auto-generated from the hive knowledge base.\n")
	sb.WriteString("It refreshes periodically — do not edit manually.\n\n")
	if contributorExport {
		sb.WriteString("This contributor export is a bounded startup summary. Fetch specific entries on demand with `hive knowledge` or the Hive MCP knowledge tool instead of relying on all knowledge being in initial context.\n\n")
	}

	order := []string{"constitution", "constraint", "requirement", "decision",
		"pattern", "gotcha", "regression", "coverage_rule", "test_scaffold",
		"integration", "idea", "vision", "stakeholder", "general"}

	maxFacts := 0
	if contributorExport {
		maxFacts = contributorKnowledgeExportMaxFacts()
	}
	writtenFacts := 0
	omittedFacts := 0

	for _, t := range order {
		ff, ok := grouped[t]
		if !ok || len(ff) == 0 {
			continue
		}
		// Facts within a type group arrive aggregated across layers, vaults, and
		// git sources, so their relative order is not stable between fetches
		// (see #3090). Sort by the natural identifier (Slug, then Title, then
		// Body) so identical knowledge always serializes byte-for-byte the same
		// and unchanged data does not rewrite downstream files on every refresh.
		sortFactsStable(ff)
		label := typeLabels[t]
		if label == "" {
			label = titleCaseWords(t)
		}
		sb.WriteString("## " + label + "\n\n")
		for _, f := range ff {
			if maxFacts > 0 && writtenFacts >= maxFacts {
				omittedFacts++
				continue
			}
			writtenFacts++
			sb.WriteString("### " + f.Title + "\n\n")
			if f.Body != "" {
				body := f.Body
				if contributorExport {
					body = contributorKnowledgeSummary(body)
				}
				sb.WriteString(body + "\n\n")
			}
			if len(f.Tags) > 0 {
				sb.WriteString("Tags: " + strings.Join(f.Tags, ", ") + "\n\n")
			}
		}
	}
	if omittedFacts > 0 {
		sb.WriteString(fmt.Sprintf("[Hive knowledge export truncated: %d entries omitted from the contributor startup summary. Fetch targeted knowledge on demand with `hive knowledge` or the Hive MCP knowledge tool.]\n\n", omittedFacts))
	}

	body := sb.String()
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	// ETag over the rendered body (not just the fact count) so consumers can
	// skip a rewrite whenever the content is unchanged, and always see a new
	// tag when it genuinely changes.
	sum := sha256.Sum256([]byte(body))
	w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sum))
	_, _ = w.Write([]byte(body))
}

const (
	defaultContributorKnowledgeExportMaxFacts = 80
	contributorKnowledgeSummaryRunes          = 240
)

func contributorKnowledgeExportMaxFacts() int {
	raw := strings.TrimSpace(os.Getenv("HIVE_CONTRIBUTOR_KNOWLEDGE_EXPORT_MAX_FACTS"))
	if raw == "" {
		return defaultContributorKnowledgeExportMaxFacts
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return defaultContributorKnowledgeExportMaxFacts
	}
	return n
}

func contributorKnowledgeSummary(body string) string {
	runes := []rune(strings.TrimSpace(body))
	if len(runes) <= contributorKnowledgeSummaryRunes {
		return string(runes)
	}
	return string(runes[:contributorKnowledgeSummaryRunes]) + "…"
}

func (s *Server) contributorKnowledgeExport(r *http.Request) bool {
	return s.contributorProfileFromAuthorization(r) != nil
}

func (s *Server) allowKnowledgeExport(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("X-Hive-Role") != "" {
		return true
	}
	if profile := s.contributorProfileFromAuthorization(r); profile != nil && profile.TrustTier != "revoked" {
		r.Header.Set("X-Hive-User", profile.GitHubUsername)
		r.Header.Set("X-Hive-Role", config.RoleRead)
		return true
	}
	jsonError(w, "knowledge export authentication required", http.StatusUnauthorized)
	return false
}

// sortFactsStable orders facts by their natural identifier so an unchanged
// knowledge base serializes to byte-identical output regardless of the order
// facts were aggregated across sources. Slug is the primary key (unique per
// fact); Title and Body are tiebreakers for facts that lack a slug.
func sortFactsStable(facts []knowledge.Fact) {
	sort.SliceStable(facts, func(i, j int) bool {
		if facts[i].Slug != facts[j].Slug {
			return facts[i].Slug < facts[j].Slug
		}
		if facts[i].Title != facts[j].Title {
			return facts[i].Title < facts[j].Title
		}
		return facts[i].Body < facts[j].Body
	})
}

func (s *Server) handleKnowledgeSearch(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonResponse(w, map[string]interface{}{"results": []interface{}{}})
		return
	}

	query := r.URL.Query().Get("q")
	tagFilter := r.URL.Query().Get("tag")
	if query == "" && tagFilter == "" {
		jsonError(w, "q or tag parameter is required", http.StatusBadRequest)
		return
	}

	// Search defaults to approved (current) knowledge; owners may opt into
	// draft/deprecated/superseded facts with include_states, e.g.
	// "deprecated,superseded" or "all".
	includeStates, err := knowledgeIncludeStates(r)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	typeFilter := r.URL.Query().Get("type")
	limitStr := r.URL.Query().Get("limit")
	limit := 0
	if limitStr != "" {
		limit, _ = strconv.Atoi(limitStr)
	}

	var results []knowledge.Fact
	if tagFilter != "" {
		all := knowledge.FilterByLifecycle(s.deps.Knowledge.SearchAllWithVaults(s.deps.Ctx, "", typeFilter, 0), includeStates)
		for _, f := range all {
			for _, t := range f.Tags {
				if strings.EqualFold(t, tagFilter) {
					results = append(results, f)
					break
				}
			}
		}
		if limit > 0 && len(results) > limit {
			results = results[:limit]
		}
	} else {
		results = knowledge.FilterByLifecycle(s.deps.Knowledge.SearchAllWithVaults(s.deps.Ctx, query, typeFilter, limit), includeStates)
	}

	results = s.filterHiddenInboxFacts(r, results)
	jsonResponse(w, map[string]interface{}{
		"query":   query,
		"tag":     tagFilter,
		"count":   len(results),
		"results": results,
	})
}

// filterHiddenInboxFacts drops Knowledge facts that back an Inbox item the
// caller may not see, so a private item cannot resurface through Knowledge.
func (s *Server) filterHiddenInboxFacts(r *http.Request, facts []knowledge.Fact) []knowledge.Fact {
	if len(facts) == 0 {
		return facts
	}
	hidden, resolved := s.inboxHiddenFactSlugs(r)
	return factsAfterInboxHidden(facts, hidden, resolved)
}

// factsAfterInboxHidden removes facts whose slug backs a hidden Inbox item.
// When inbox visibility could not be resolved (resolved false) it returns
// nothing: fail closed rather than expose facts that may be private.
func factsAfterInboxHidden(facts []knowledge.Fact, hidden map[string]bool, resolved bool) []knowledge.Fact {
	if !resolved {
		return []knowledge.Fact{}
	}
	if len(hidden) == 0 {
		return facts
	}
	out := make([]knowledge.Fact, 0, len(facts))
	for _, f := range facts {
		if hidden[strings.TrimSpace(f.Slug)] {
			continue
		}
		out = append(out, f)
	}
	return out
}

// handleKnowledgeHealth reports per-layer health plus the kick primer
// registration. "enabled" is primer registration — whether kicks receive
// knowledge — not KnowledgeAPI existence (#9231).
func (s *Server) handleKnowledgeHealth(w http.ResponseWriter, r *http.Request) {
	primer := s.knowledgePrimerStatus()
	layers := []knowledge.LayerStatus{}
	if s.deps.Knowledge != nil {
		layers = s.deps.Knowledge.Health(s.deps.Ctx)
	}
	jsonResponse(w, map[string]interface{}{
		"enabled": primer.Registered,
		"layers":  layers,
		"primer":  primer,
	})
}

func (s *Server) handleKnowledgeStats(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonResponse(w, map[string]interface{}{"enabled": false})
		return
	}
	stats := s.deps.Knowledge.Stats(s.deps.Ctx)
	// The API object exists whatever knowledge.enabled says (the bead
	// synthesizer and vault browsing need it), so its own config cannot say
	// whether kicks are primed; the primer registration can (#9231).
	primer := s.knowledgePrimerStatus()
	stats["enabled"] = primer.Registered
	stats["primer"] = primer
	stats["vaults"] = s.deps.Knowledge.Vaults()
	stats["git_sources"] = s.deps.Knowledge.GitSources()

	if layers, ok := stats["layers"].([]map[string]interface{}); ok {
		total := 0
		for _, m := range layers {
			if p, ok := m["total_pages"].(int); ok {
				total += p
			}
		}
		s.AppendFactHistory(total)
	}

	// A viewer's poll also takes a cost sample (throttled to the same 5-min
	// cadence); the server-side ticker (runCostSampler) is what guarantees one
	// regardless of viewers (#13483).
	s.sampleCostHistory()

	jsonResponse(w, stats)
}

func (s *Server) handleKnowledgeGraph(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonResponse(w, knowledge.GraphData{Nodes: []knowledge.GraphNode{}, Edges: []knowledge.GraphEdge{}})
		return
	}
	gs := s.deps.Knowledge.GraphStore()
	if gs == nil {
		jsonResponse(w, knowledge.GraphData{Nodes: []knowledge.GraphNode{}, Edges: []knowledge.GraphEdge{}})
		return
	}
	rootSlug := r.URL.Query().Get("root")
	const defaultGraphDepth = 2
	depth := defaultGraphDepth
	if d := r.URL.Query().Get("depth"); d != "" {
		if v, err := strconv.Atoi(d); err == nil && v > 0 {
			depth = v
		}
	}
	stores := s.deps.Knowledge.FileStores()
	data := gs.BuildGraphData(stores, rootSlug, depth)
	jsonResponse(w, data)
}

func (s *Server) handleKnowledgeLayer(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonResponse(w, map[string]interface{}{"enabled": false, "facts": []interface{}{}})
		return
	}

	includeStates, err := knowledgeIncludeStates(r)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	layer := r.PathValue("layer")
	typeFilter := r.URL.Query().Get("type")

	const gitSourcePrefix = "git_source:"
	if strings.HasPrefix(layer, gitSourcePrefix) {
		name := strings.TrimPrefix(layer, gitSourcePrefix)
		facts := knowledge.FilterByLifecycle(s.deps.Knowledge.GitSourceFacts(name, typeFilter), includeStates)
		facts = s.filterHiddenInboxFacts(r, facts)
		if facts == nil {
			facts = []knowledge.Fact{}
		}
		jsonResponse(w, map[string]interface{}{
			"layer": layer,
			"count": len(facts),
			"facts": facts,
		})
		return
	}

	knowledgeLayer := knowledge.LayerType(layer)
	facts := knowledge.FilterByLifecycle(s.deps.Knowledge.LayerFacts(s.deps.Ctx, knowledgeLayer, typeFilter), includeStates)
	facts = s.filterHiddenInboxFacts(r, facts)
	jsonResponse(w, map[string]interface{}{
		"layer": layer,
		"count": len(facts),
		"facts": facts,
	})
}

func (s *Server) handleKnowledgeFact(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonError(w, "knowledge not enabled", http.StatusNotFound)
		return
	}

	includeStates, err := knowledgeIncludeStates(r)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	slug := r.PathValue("slug")
	layer := knowledge.LayerType(r.PathValue("layer"))
	var fact *knowledge.Fact
	if layer == "all" {
		fact, err = s.deps.Knowledge.ReadFact(s.deps.Ctx, slug)
	} else {
		fact, err = s.deps.Knowledge.ReadFactInLayer(s.deps.Ctx, layer, slug)
	}
	if err != nil || fact == nil {
		jsonError(w, "fact not found", http.StatusNotFound)
		return
	}
	// A fact hidden from lists must not be readable by guessing its slug.
	visible := knowledge.FilterByLifecycle([]knowledge.Fact{*fact}, includeStates)
	// A private Inbox item's fact is hidden the same way; fail closed.
	visible = s.filterHiddenInboxFacts(r, visible)
	if len(visible) == 0 {
		jsonError(w, "fact not found", http.StatusNotFound)
		return
	}
	jsonResponse(w, visible[0])
}

func (s *Server) handleKnowledgeCreate(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	var req knowledge.CreateFactRequest
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.Title == "" || req.Body == "" {
		jsonError(w, "title and body are required", http.StatusBadRequest)
		return
	}
	state, err := knowledge.ParseCreateState(req.State)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	// A fact that claims to be drained from CLI memory must enter as a
	// draft carrying only the drain's own tags (#17056).
	if err := climemory.ValidateCreate(req.State, req.Tags); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if state == "" {
		state = knowledge.StateApproved
	}
	if req.Layer == "" {
		req.Layer = "project"
	}
	if req.Type == "" {
		req.Type = "pattern"
	}
	const defaultConfidence = 0.7
	if req.Confidence <= 0 {
		req.Confidence = defaultConfidence
	}

	if err := s.deps.Knowledge.CreateFact(s.deps.Ctx, req); err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, knowledge.ErrNoDraftChannel):
			status = http.StatusBadRequest
		case errors.Is(err, knowledge.ErrFactExists):
			status = http.StatusConflict
		case errors.Is(err, knowledge.ErrReadOnlyLayer):
			status = http.StatusBadRequest
		case errors.Is(err, knowledge.ErrReservedChannel):
			status = http.StatusBadRequest
		}
		jsonError(w, err.Error(), status)
		return
	}
	s.auditFromRequest(r, "knowledge_create_fact", auditDetail("title", req.Title, "layer", req.Layer, "state", string(state)), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "title": req.Title, "layer": req.Layer, "state": state})
}

func (s *Server) handleKnowledgeUpdate(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	layer := r.PathValue("layer")
	slug := r.PathValue("slug")

	var req knowledge.UpdateFactRequest
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if err := s.deps.Knowledge.UpdateFact(s.deps.Ctx, knowledge.LayerType(layer), slug, req); err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "knowledge_update_fact", auditDetail("slug", slug, "layer", layer), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "slug": slug, "layer": layer})
}

func (s *Server) handleKnowledgeDelete(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	layer := r.PathValue("layer")
	slug := r.PathValue("slug")

	if err := s.deps.Knowledge.DeleteFact(s.deps.Ctx, knowledge.LayerType(layer), slug); err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "knowledge_delete_fact", auditDetail("slug", slug, "layer", layer), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "deleted": slug})
}

func (s *Server) handleKnowledgePromote(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	var req knowledge.PromoteRequest
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.Slug == "" || req.FromLayer == "" || req.ToLayer == "" {
		jsonError(w, "slug, from_layer, and to_layer are required", http.StatusBadRequest)
		return
	}
	if req.Promoter == "" {
		req.Promoter = "dashboard"
	}

	result := s.deps.Knowledge.PromoteFact(s.deps.Ctx, req)
	if !result.Success {
		var fact *knowledge.Fact
		var err error
		switch {
		case strings.HasPrefix(string(req.FromLayer), "vault:"):
			fact, err = s.deps.Knowledge.ReadFactInLayer(s.deps.Ctx, req.FromLayer, req.Slug)
		case knowledge.IsUpwardPromotion(req.FromLayer, req.ToLayer) && !slices.Contains(s.deps.Knowledge.Layers(), req.FromLayer):
			fact, err = s.deps.Knowledge.VaultFactInScope(req.FromLayer, req.Slug)
		}
		if err != nil || fact == nil {
			jsonError(w, result.Error, http.StatusBadRequest)
			return
		}
		if !knowledge.IsUpwardPromotion(fact.Layer, req.ToLayer) {
			jsonError(w, "promotion only flows upward", http.StatusBadRequest)
			return
		}
		syncReq := knowledge.ObsidianSyncRequest{
			Filename: req.Slug + ".md",
			Content:  fact.Body,
		}
		syncReq.Frontmatter = map[string]interface{}{
			"title":      fact.Title,
			"type":       string(fact.Type),
			"layer":      string(req.ToLayer),
			"confidence": fact.Confidence,
			"tags":       fact.Tags,
		}
		syncResult, syncErr := s.deps.Knowledge.ObsidianSync(s.deps.Ctx, syncReq)
		if syncErr != nil {
			jsonError(w, syncErr.Error(), http.StatusInternalServerError)
			return
		}
		s.auditFromRequest(r, "knowledge_promote_fact", auditDetail("slug", req.Slug, "from", string(req.FromLayer), "to", string(req.ToLayer)), "")
		jsonResponse(w, knowledge.PromoteResult{
			Slug:      syncResult.Slug,
			FromLayer: req.FromLayer,
			ToLayer:   req.ToLayer,
			Success:   true,
		})
		return
	}
	s.auditFromRequest(r, "knowledge_promote_fact", auditDetail("slug", req.Slug, "from", string(req.FromLayer), "to", string(req.ToLayer)), "")
	jsonResponse(w, result)
}

func (s *Server) handleKnowledgeImport(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		Content string `json:"content"`
		Format  string `json:"format"`
		Layer   string `json:"layer"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.Content == "" {
		jsonError(w, "content is required", http.StatusBadRequest)
		return
	}
	if req.Layer == "" {
		req.Layer = "project"
	}
	if req.Format == "" {
		req.Format = "markdown"
	}

	count, err := s.deps.Knowledge.ImportFacts(s.deps.Ctx, knowledge.LayerType(req.Layer), req.Content, req.Format)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "knowledge_import", auditDetail("layer", req.Layer, "format", req.Format), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "imported": count, "layer": req.Layer, "format": req.Format})
}

// handleKnowledgeChannelsList returns the user-writable channels (vaults) that
// facts can be imported into. The reserved automation vault is excluded (#3581).
func (s *Server) handleKnowledgeChannelsList(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonResponse(w, []interface{}{})
		return
	}
	jsonResponse(w, s.deps.Knowledge.WritableVaults())
}

// handleKnowledgeChannelCreate creates a new local channel (vault) to import into.
func (s *Server) handleKnowledgeChannelCreate(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	info, err := s.deps.Knowledge.CreateVault(req.Name)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.auditFromRequest(r, "knowledge_channel_create", auditDetail("channel", info.Name), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "channel": info})
}

func (s *Server) handleKnowledgeSubsList(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonResponse(w, []interface{}{})
		return
	}
	jsonResponse(w, s.deps.Knowledge.Subscriptions())
}

func (s *Server) handleKnowledgeSubsAdd(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	var sub knowledge.Subscription
	if err := decodeBody(r, &sub); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if sub.URL == "" {
		jsonError(w, "url is required", http.StatusBadRequest)
		return
	}
	if !strings.HasPrefix(sub.URL, "https://") && !strings.HasPrefix(sub.URL, "http://") {
		jsonError(w, "url must use http or https scheme", http.StatusBadRequest)
		return
	}
	if isPrivateURL(r.Context(), sub.URL) {
		jsonError(w, "subscription url must not point to private/internal addresses", http.StatusBadRequest)
		return
	}
	if sub.Layer == "" {
		sub.Layer = knowledge.LayerOrg
	}

	if err := s.deps.Knowledge.AddSubscription(sub); err != nil {
		jsonError(w, err.Error(), http.StatusConflict)
		return
	}
	s.auditFromRequest(r, "knowledge_add_subscription", auditDetail("url", sub.URL), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "subscription": sub})
}

func (s *Server) handleKnowledgeSubsRemove(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		URL string `json:"url"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.URL == "" {
		jsonError(w, "url is required", http.StatusBadRequest)
		return
	}

	if err := s.deps.Knowledge.RemoveSubscription(req.URL); err != nil {
		jsonError(w, err.Error(), http.StatusNotFound)
		return
	}
	s.auditFromRequest(r, "knowledge_remove_subscription", auditDetail("url", req.URL), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "removed": req.URL})
}

func (s *Server) handleVaultsList(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonResponse(w, []interface{}{})
		return
	}
	jsonResponse(w, s.deps.Knowledge.Vaults())
}

// vaultPathDeniedPrefixes lists filesystem subtrees that must never be indexed
// as knowledge vaults regardless of caller role. These prefixes contain secrets,
// credentials, and sensitive OS/runtime state that an attacker could exfiltrate
// via the knowledge search API if connected as a vault.
var vaultPathDeniedPrefixes = []string{
	"/etc",
	"/proc",
	"/sys",
	"/run",
	"/var/run",
	"/dev",
	"/root",
	"/boot",
}

func (s *Server) handleVaultsConnect(w http.ResponseWriter, r *http.Request) {
	// Vault connection is an owner-only operation: it indexes an entire directory
	// tree and makes its contents queryable. Restricting to owner prevents a
	// write-role contributor from exfiltrating secrets via the knowledge API.
	if !requireOwnerRole(w, r) {
		return
	}

	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Path == "" {
		jsonError(w, "path is required", http.StatusBadRequest)
		return
	}
	if strings.Contains(req.Path, "..") {
		jsonError(w, "vault path must not contain '..'", http.StatusBadRequest)
		return
	}
	if !filepath.IsAbs(req.Path) {
		jsonError(w, "vault path must be absolute", http.StatusBadRequest)
		return
	}
	// Reject well-known sensitive filesystem prefixes regardless of role to
	// prevent accidental or deliberate secret exposure via the knowledge search.
	cleanPath := filepath.Clean(req.Path)
	for _, denied := range vaultPathDeniedPrefixes {
		if cleanPath == denied || strings.HasPrefix(cleanPath, denied+"/") {
			jsonError(w, "vault path is in a restricted filesystem location", http.StatusBadRequest)
			return
		}
	}
	if req.Name == "" {
		req.Name = filepath.Base(req.Path)
	}

	if err := s.deps.Knowledge.ConnectVault(req.Path, req.Name); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.auditFromRequest(r, "vault_connect", auditDetail("name", req.Name, "path", req.Path), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "name": req.Name, "path": req.Path})
}

func (s *Server) handleVaultsDisconnect(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		Path string `json:"path"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Path == "" {
		jsonError(w, "path is required", http.StatusBadRequest)
		return
	}
	if strings.Contains(req.Path, "..") {
		jsonError(w, "vault path must not contain '..'", http.StatusBadRequest)
		return
	}
	if !filepath.IsAbs(req.Path) {
		jsonError(w, "vault path must be absolute", http.StatusBadRequest)
		return
	}

	if err := s.deps.Knowledge.DisconnectVault(req.Path); err != nil {
		jsonError(w, err.Error(), http.StatusNotFound)
		return
	}
	s.auditFromRequest(r, "vault_disconnect", auditDetail("path", req.Path), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "removed": req.Path})
}

func (s *Server) handleVaultsReindex(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		Path string `json:"path"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Path == "" {
		jsonError(w, "path is required", http.StatusBadRequest)
		return
	}
	if strings.Contains(req.Path, "..") {
		jsonError(w, "path must not contain '..'", http.StatusBadRequest)
		return
	}
	if !filepath.IsAbs(req.Path) {
		jsonError(w, "path must be absolute", http.StatusBadRequest)
		return
	}

	if err := s.deps.Knowledge.ReindexVault(req.Path); err != nil {
		jsonError(w, err.Error(), http.StatusNotFound)
		return
	}
	s.auditFromRequest(r, "vault_reindex", auditDetail("path", req.Path), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "reindexed": req.Path})
}

func (s *Server) handleVaultFacts(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonResponse(w, []interface{}{})
		return
	}

	includeStates, err := knowledgeIncludeStates(r)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := r.PathValue("name")
	facts := knowledge.FilterByLifecycle(s.deps.Knowledge.VaultFacts(name), includeStates)
	jsonResponse(w, s.filterHiddenInboxFacts(r, facts))
}

func (s *Server) handleGitSourcesList(w http.ResponseWriter, r *http.Request) {
	if s.deps.Knowledge == nil {
		jsonResponse(w, []interface{}{})
		return
	}
	jsonResponse(w, s.deps.Knowledge.GitSources())
}

func (s *Server) handleGitSourcesConnect(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	if !s.ensureKnowledge() {
		jsonError(w, "knowledge not available", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		Name    string `json:"name"`
		URL     string `json:"url"`
		Branch  string `json:"branch"`
		Subpath string `json:"subpath"`
		Layer   string `json:"layer"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.URL == "" || req.Name == "" {
		jsonError(w, "name and url are required", http.StatusBadRequest)
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	// Context-aware so the SSRF DNS lookup inherits this request's deadline and
	// cancellation rather than running on a background context.
	if err := knowledge.ValidateGitSourceURLContext(r.Context(), req.URL); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := validateGitSourceFields(req.Name, req.Branch, req.Subpath); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.Layer == "" {
		req.Layer = "project"
	}

	gsConfig := knowledge.GitSourceConfig{
		Name:    req.Name,
		URL:     req.URL,
		Branch:  req.Branch,
		Subpath: req.Subpath,
		Layer:   knowledge.LayerType(req.Layer),
	}
	if err := s.deps.Knowledge.ConnectGitSource(s.deps.Ctx, gsConfig); err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// A blank branch was resolved to the remote default; record what was indexed.
	for _, info := range s.deps.Knowledge.GitSources() {
		if info.URL == req.URL && info.Subpath == req.Subpath {
			req.Branch = info.Branch
			break
		}
	}

	alreadyInConfig := false
	for _, gs := range s.deps.Config.Knowledge.GitSources {
		if gs.URL == req.URL && gs.Subpath == req.Subpath {
			alreadyInConfig = true
			break
		}
	}
	if !alreadyInConfig {
		s.deps.Config.Knowledge.GitSources = append(s.deps.Config.Knowledge.GitSources, config.GitSourceConfigYAML{
			Name:    req.Name,
			URL:     req.URL,
			Branch:  req.Branch,
			Subpath: req.Subpath,
			Layer:   req.Layer,
		})
	}
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after git source connect", "error", err)
	}

	s.auditFromRequest(r, "git_source_connect", auditDetail("name", req.Name, "url", req.URL), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "name": req.Name, "url": req.URL, "branch": req.Branch})
}

func (s *Server) handleGitSourcesDisconnect(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		URL     string `json:"url"`
		Subpath string `json:"subpath"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.URL == "" {
		jsonError(w, "url is required", http.StatusBadRequest)
		return
	}

	if err := s.deps.Knowledge.DisconnectGitSource(req.URL, req.Subpath); err != nil {
		jsonError(w, err.Error(), http.StatusNotFound)
		return
	}

	filtered := make([]config.GitSourceConfigYAML, 0, len(s.deps.Config.Knowledge.GitSources))
	for _, gs := range s.deps.Config.Knowledge.GitSources {
		if gs.URL == req.URL && gs.Subpath == req.Subpath {
			continue
		}
		filtered = append(filtered, gs)
	}
	s.deps.Config.Knowledge.GitSources = filtered
	// Remember the disconnect: with git_sources now possibly empty, the
	// boot seed would otherwise re-add the primary repo's knowledge dir.
	s.deps.Config.Knowledge.GitSourcesDisconnected = true
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after git source disconnect", "error", err)
	}

	s.auditFromRequest(r, "git_source_disconnect", auditDetail("url", req.URL), "")
	jsonResponse(w, map[string]interface{}{"ok": true, "removed": req.URL})
}

// validateGitSourceFields rejects name, branch and subpath values that could
// escape the clone directory or be read as git flags. Connect and Update share
// it so the two handlers cannot drift.
func validateGitSourceFields(name, branch, subpath string) error {
	if strings.Contains(name, "..") || strings.ContainsAny(name, "/\\") {
		return errors.New("invalid name")
	}
	if strings.HasPrefix(branch, "-") {
		return errors.New("branch must not start with '-'")
	}
	if subpath != "" && (strings.HasPrefix(subpath, "-") || strings.Contains(subpath, "..")) {
		return errors.New("subpath must not start with '-' or contain '..'")
	}
	return nil
}

// handleGitSourcesUpdate edits the connected git source identified by
// {url, subpath}. Omitted fields keep their current value; new_url and
// new_subpath move the source, and an explicit empty branch ("") re-resolves
// the remote's default branch, matching POST. A name/layer-only edit updates
// metadata in place without touching the clone, while a url/branch/subpath
// change swaps in a freshly cloned source in this one request, so correcting a
// typo no longer needs Remove + re-add.
func (s *Server) handleGitSourcesUpdate(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	if s.deps.Knowledge == nil {
		jsonError(w, "knowledge not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		URL        string  `json:"url"`
		Subpath    string  `json:"subpath"`
		NewURL     *string `json:"new_url"`
		NewSubpath *string `json:"new_subpath"`
		Name       string  `json:"name"`
		Branch     *string `json:"branch"`
		Layer      string  `json:"layer"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	if req.URL == "" {
		jsonError(w, "url is required", http.StatusBadRequest)
		return
	}

	var current *knowledge.GitSourceInfo
	for _, gs := range s.deps.Knowledge.GitSources() {
		if gs.URL == req.URL && gs.Subpath == req.Subpath {
			current = &gs
			break
		}
	}
	if current == nil {
		err := fmt.Errorf("%w: %s (subpath: %s)", knowledge.ErrGitSourceNotFound, req.URL, req.Subpath)
		jsonError(w, err.Error(), http.StatusNotFound)
		return
	}

	next := knowledge.GitSourceConfig{
		Name:    current.Name,
		URL:     current.URL,
		Branch:  current.Branch,
		Subpath: current.Subpath,
		Layer:   current.Layer,
	}
	if req.NewURL != nil {
		next.URL = strings.TrimSpace(*req.NewURL)
	}
	if req.NewSubpath != nil {
		next.Subpath = *req.NewSubpath
	}
	if req.Name != "" {
		next.Name = req.Name
	}
	if req.Branch != nil {
		next.Branch = strings.TrimSpace(*req.Branch)
	}
	if req.Layer != "" {
		next.Layer = knowledge.LayerType(req.Layer)
	}

	if next.URL == "" {
		jsonError(w, "url must not be empty", http.StatusBadRequest)
		return
	}
	if next.URL != current.URL {
		if err := knowledge.ValidateGitSourceURLContext(r.Context(), next.URL); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if err := validateGitSourceFields(next.Name, next.Branch, next.Subpath); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// A blank branch means "the remote default". The handler resolves it here,
	// before deciding whether a re-clone is needed, so a no-op Save with a
	// blank field compares the resolved name against the current branch and
	// does not re-clone. (ReplaceGitSource also resolves a blank branch for
	// direct library callers; it never sees one from this handler.)
	if next.Branch == "" {
		branch, err := knowledge.ResolveGitSourceDefaultBranch(r.Context(), next.URL)
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		next.Branch = branch
	}

	recloned := next.URL != current.URL || next.Subpath != current.Subpath || next.Branch != current.Branch
	var err error
	if recloned {
		err = s.deps.Knowledge.ReplaceGitSource(s.deps.Ctx, current.URL, current.Subpath, next)
	} else {
		err = s.deps.Knowledge.UpdateGitSourceMetadata(current.URL, current.Subpath, next.Name, next.Layer)
	}
	switch {
	case errors.Is(err, knowledge.ErrGitSourceNotFound):
		jsonError(w, err.Error(), http.StatusNotFound)
		return
	case errors.Is(err, knowledge.ErrGitSourceConflict):
		jsonError(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	updated := false
	sources := make([]config.GitSourceConfigYAML, 0, len(s.deps.Config.Knowledge.GitSources)+1)
	for _, gs := range s.deps.Config.Knowledge.GitSources {
		if gs.URL == current.URL && gs.Subpath == current.Subpath {
			if updated {
				continue
			}
			updated = true
			gs.Name = next.Name
			gs.Layer = string(next.Layer)
			if recloned {
				gs.URL = next.URL
				gs.Subpath = next.Subpath
				gs.Branch = next.Branch
			}
		} else if recloned && gs.URL == next.URL && gs.Subpath == next.Subpath {
			continue
		}
		sources = append(sources, gs)
	}
	if !updated {
		sources = append(sources, config.GitSourceConfigYAML{
			Name:    next.Name,
			URL:     next.URL,
			Branch:  next.Branch,
			Subpath: next.Subpath,
			Layer:   string(next.Layer),
		})
	}
	s.deps.Config.Knowledge.GitSources = sources
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after git source update", "error", err)
	}

	s.auditFromRequest(r, "knowledge_git_source_update", auditDetail(
		"name", next.Name, "url", next.URL, "subpath", next.Subpath,
		"previous_url", current.URL, "previous_subpath", current.Subpath,
		"recloned", strconv.FormatBool(recloned)), "")
	jsonResponse(w, map[string]interface{}{
		"ok":       true,
		"name":     next.Name,
		"url":      next.URL,
		"subpath":  next.Subpath,
		"branch":   next.Branch,
		"layer":    next.Layer,
		"recloned": recloned,
	})
}

func (s *Server) ensureKnowledge() bool {
	if s.deps == nil {
		return false
	}
	s.knowledgeMu.Lock()
	defer s.knowledgeMu.Unlock()
	if s.deps.Knowledge == nil {
		s.deps.Knowledge = knowledge.NewKnowledgeAPI(nil, knowledge.KnowledgeConfig{Enabled: true, Engine: "file"}, s.logger)
		s.logger.Info("created file-based knowledge API for vault/obsidian access")
		entries, err := os.ReadDir("/data/knowledge")
		if err == nil {
			for _, e := range entries {
				if e.IsDir() {
					dir := filepath.Join("/data/knowledge", e.Name())
					if connErr := s.deps.Knowledge.ConnectVault(dir, e.Name()); connErr == nil {
						s.logger.Info("auto-connected knowledge vault", "name", e.Name(), "dir", dir)
					}
				}
			}
		}
	}
	return true
}

func (s *Server) handleObsidianSync(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonError(w, "server not initialized", http.StatusServiceUnavailable)
		return
	}

	var req knowledge.ObsidianSyncRequest
	if err := decodeBody(r, &req); err != nil {
		s.logger.Warn("obsidian sync: json decode failed", "error", err)
		jsonError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}

	if req.Filename == "" {
		jsonError(w, "filename is required", http.StatusBadRequest)
		return
	}
	if req.Content == "" {
		if title, ok := req.Frontmatter["title"]; ok {
			if s, ok := title.(string); ok && s != "" {
				req.Content = s
			}
		}
		if req.Content == "" {
			req.Content = "(no body)"
		}
	}

	result, err := s.deps.Knowledge.ObsidianSync(s.deps.Ctx, req)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	jsonResponse(w, map[string]interface{}{
		"ok":     true,
		"slug":   result.Slug,
		"action": result.Action,
		"fact":   result.Fact,
	})
}

func (s *Server) handleDocumentsList(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonError(w, "knowledge not configured", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, s.deps.Knowledge.ListDocuments())
}

func (s *Server) handleDocumentsImport(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonError(w, "knowledge not configured", http.StatusServiceUnavailable)
		return
	}

	var req knowledge.DocSourceConfig
	if err := decodeBody(r, &req); err != nil {
		jsonError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Name == "" {
		jsonError(w, "name is required", http.StatusBadRequest)
		return
	}
	if req.URL == "" && req.FilePath == "" && req.Context7ID == "" {
		jsonError(w, "url, file_path, or context7_id is required", http.StatusBadRequest)
		return
	}
	if req.URL != "" {
		if !strings.HasPrefix(req.URL, "https://") && !strings.HasPrefix(req.URL, "http://") {
			jsonError(w, "document url must use http or https scheme", http.StatusBadRequest)
			return
		}
		if isPrivateURL(r.Context(), req.URL) {
			jsonError(w, "document url must not point to private/internal addresses", http.StatusBadRequest)
			return
		}
	}
	if req.Layer == "" {
		req.Layer = knowledge.LayerProject
	}

	meta, err := s.deps.Knowledge.ImportDocument(s.deps.Ctx, req)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.persistDocumentSource(req)
	s.auditFromRequest(r, "document_import", auditDetail("name", req.Name), "")
	jsonResponse(w, meta)
}

// persistDocumentSource records a dashboard-imported document in
// knowledge.documents, as handleGitSourcesConnect does for git sources. The
// document's metadata.json on the data volume was its only record, so an
// upgrade that lost it dropped the document while config-backed git sources
// survived (#18058); boot re-imports configured documents that are missing.
// Context7 imports are not recorded: knowledge.documents has no context7_id
// and Context7 has its own auto_import list.
func (s *Server) persistDocumentSource(req knowledge.DocSourceConfig) {
	if s.deps.Config == nil || req.Context7ID != "" {
		return
	}
	slug := knowledge.DocumentSlug(req.Name)
	for _, d := range s.deps.Config.Knowledge.Documents {
		if knowledge.DocumentSlug(d.Name) == slug {
			return
		}
	}
	s.deps.Config.Knowledge.Documents = append(s.deps.Config.Knowledge.Documents, config.DocSourceConfigYAML{
		Name:     req.Name,
		URL:      req.URL,
		FilePath: req.FilePath,
		Layer:    string(req.Layer),
	})
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after document import", "error", err)
	}
}

// unpersistDocumentSource drops a deleted document from knowledge.documents
// so boot does not re-import it.
func (s *Server) unpersistDocumentSource(slug string) {
	if s.deps.Config == nil {
		return
	}
	docs := s.deps.Config.Knowledge.Documents
	filtered := make([]config.DocSourceConfigYAML, 0, len(docs))
	for _, d := range docs {
		if knowledge.DocumentSlug(d.Name) == slug {
			continue
		}
		filtered = append(filtered, d)
	}
	if len(filtered) == len(docs) {
		return
	}
	s.deps.Config.Knowledge.Documents = filtered
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after document delete", "error", err)
	}
}

func (s *Server) handleDocumentGet(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonError(w, "knowledge not configured", http.StatusServiceUnavailable)
		return
	}

	slug := r.PathValue("slug")
	meta, err := s.deps.Knowledge.GetDocument(slug)
	if err != nil {
		jsonError(w, err.Error(), http.StatusNotFound)
		return
	}
	jsonResponse(w, meta)
}

func (s *Server) handleDocumentDelete(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonError(w, "knowledge not configured", http.StatusServiceUnavailable)
		return
	}

	slug := r.PathValue("slug")
	if err := s.deps.Knowledge.DeleteDocument(slug); err != nil {
		jsonError(w, err.Error(), http.StatusNotFound)
		return
	}
	s.unpersistDocumentSource(slug)
	s.auditFromRequest(r, "document_delete", auditDetail("slug", slug), "")
	okResponse(w, map[string]string{"status": "deleted", "slug": slug})
}

func (s *Server) handleDocumentReimport(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonError(w, "knowledge not configured", http.StatusServiceUnavailable)
		return
	}

	slug := r.PathValue("slug")
	meta, err := s.deps.Knowledge.ReimportDocument(s.deps.Ctx, slug)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "document_reimport", auditDetail("slug", slug), "")
	jsonResponse(w, meta)
}

func (s *Server) handleCleanupOrphans(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonError(w, "knowledge not configured", http.StatusServiceUnavailable)
		return
	}

	removed, err := s.deps.Knowledge.CleanupOrphanedDocFacts()
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, map[string]interface{}{"ok": true, "removed": removed})
}

func (s *Server) handleContext7Search(w http.ResponseWriter, r *http.Request) {
	if !s.ensureKnowledge() {
		jsonError(w, "knowledge not configured", http.StatusServiceUnavailable)
		return
	}

	query := r.URL.Query().Get("q")
	if query == "" {
		jsonError(w, "missing q parameter", http.StatusBadRequest)
		return
	}

	results, err := s.deps.Knowledge.SearchContext7Libraries(r.Context(), query)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	jsonResponse(w, results)
}
