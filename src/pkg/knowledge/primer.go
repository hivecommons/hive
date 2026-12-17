package knowledge

import (
	"context"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Primer queries wiki layers and merges results with precedence for injection
// into agent kick prompts. It runs during kick preparation — agents never talk
// to the wiki directly.
//
// After collecting BM25 results from wiki layers, the primer reranks them using
// Fisher-Rao geodesic distance on term-frequency embeddings. This catches
// semantic matches that keyword search misses.
// Context7Suggester checks if Context7 has docs for a keyword. Returns a hint
// string if docs are available and not yet imported, or "" if not.
type Context7Suggester func(ctx context.Context, keyword string) string

type Primer struct {
	layers          []layerClient
	fileStores      []localStore
	pinned          []*pinnedSource
	graphStore      *GraphStore
	config          PrimerConfig
	logger          *slog.Logger
	embedder        *EmbeddingCache
	context7Suggest Context7Suggester
}

type layerClient struct {
	layerType LayerType
	client    *Client
}

// localStore pairs a FileStore with the layer it belongs to.
type localStore struct {
	layerType LayerType
	store     *FileStore
	name      string
}

// NewPrimer creates a primer from the configured wiki layers. Layers that are
// unreachable at construction time are skipped with a warning — the primer
// degrades gracefully.
func NewPrimer(layers []LayerConfig, config PrimerConfig, logger *slog.Logger) *Primer {
	var clients []layerClient
	for _, l := range layers {
		endpoint := l.Endpoint()
		if endpoint == "" {
			logger.Debug("skipping local-only layer (no HTTP endpoint)", "type", l.Type)
			continue
		}
		c := NewClient(endpoint, logger)
		clients = append(clients, layerClient{
			layerType: l.Type,
			client:    c,
		})
	}

	if config.MaxFacts <= 0 {
		config.MaxFacts = 25
	}
	if config.MaxBytes <= 0 {
		config.MaxBytes = DefaultPrimerMaxBytes
	}

	return &Primer{
		layers:   clients,
		config:   config,
		logger:   logger,
		embedder: NewEmbeddingCache(NewTFEmbedder(EmbeddingDim)),
	}
}

// AddFileStore registers a local FileStore (from a git source or vault) so
// the primer includes its facts alongside HTTP wiki layer results.
func (p *Primer) AddFileStore(name string, store *FileStore, layer LayerType) {
	p.fileStores = append(p.fileStores, localStore{
		layerType: layer,
		store:     store,
		name:      name,
	})
	p.logger.Info("primer: added file store", "name", name, "layer", layer)
}

// Prime queries all reachable wiki layers for facts relevant to the given
// file paths and keywords, merges with precedence, and returns a result ready
// for prompt injection.
func (p *Primer) Prime(ctx context.Context, filePaths []string, keywords []string) *PrimedKnowledge {
	return p.PrimeScoped(ctx, nil, filePaths, keywords)
}

// PrimeScoped is Prime restricted to an agent's knowledge scope
// (knowledge.agent_scopes, #11201). A nil scope is unrestricted. The scope is
// applied on top of the primer's lifecycle filter, so it can only narrow what
// the agent is shown, and graph expansion never pulls in an out-of-scope fact.
func (p *Primer) PrimeScoped(ctx context.Context, scope *TOCScope, filePaths []string, keywords []string) *PrimedKnowledge {
	return p.PrimeForKick(ctx, scope, KickContext{Paths: filePaths}, keywords)
}

// PrimeForKick is PrimeScoped with the kick's context (#17045): the lane, the
// labels of the issues being primed and, when the caller knows them, the file
// paths being touched. Facts that carry a `scope:` are kept only when the
// context matches one of its dimensions (FactScope.Admits); unscoped facts are
// selected by relevance exactly as before. kc.Paths also feed the search query,
// as filePaths did in PrimeScoped. The count of relevant facts the context
// excluded is reported in PrimedKnowledge.ScopedOut.
func (p *Primer) PrimeForKick(ctx context.Context, scope *TOCScope, kc KickContext, keywords []string) *PrimedKnowledge {
	start := time.Now()

	// An agent that opted into its own drafts (TOCScope.DraftAuthors, #17076)
	// gets those on top of what the primer's lifecycle filter admits.
	var draftAuthors []string
	if scope != nil {
		draftAuthors = scope.DraftAuthors
	}
	pinned := p.pinnedFacts(scope, kc, draftAuthors)

	// Knowledge aging (#23961): entries a registry page retires never prime a
	// kick, and entries older than the configured threshold are marked stale
	// and ranked last rather than injected as plain fact.
	gate := p.newAgingGate(time.Now())
	pinned = gate.markStale(gate.withhold(pinned))

	query := buildQuery(kc.Paths, keywords)
	if query == "" {
		if len(pinned) == 0 {
			return &PrimedKnowledge{Stale: gate.stale, Retired: gate.retiredCount}
		}
		return &PrimedKnowledge{Facts: pinned, MaxBytes: p.config.MaxBytes, Stale: gate.stale, Retired: gate.retiredCount}
	}

	// Query each HTTP wiki layer; collect results tagged with their layer.
	var allFacts []Fact
	for _, lc := range p.layers {
		results, err := lc.client.Search(ctx, query, "", p.config.MaxFacts)
		if err != nil {
			p.logger.Warn("wiki layer unreachable, skipping",
				"layer", lc.layerType,
				"error", err,
			)
			continue
		}

		for _, r := range results {
			allFacts = append(allFacts, applyConfidence(Fact{
				Slug:       r.Slug,
				Title:      r.Title,
				Type:       FactType(r.Type),
				Body:       r.Snippet,
				Confidence: r.Confidence,
				Status:     r.Status,
				Tags:       r.Tags,
				Layer:      lc.layerType,
			}, confidenceInput{Raw: r.Confidence, HasRaw: r.Confidence > 0, Type: FactType(r.Type), Layer: lc.layerType, Status: r.Status, Tags: r.Tags}))
		}
	}

	// Query local FileStores (git sources, vaults). An entry scoped to a
	// path the kick touches is a candidate on scope alone (#24804); the
	// precedence merge below drops the copy a search also returned.
	for _, ls := range p.fileStores {
		facts := ls.store.Search(query, p.config.MaxFacts)
		facts = append(facts, ls.store.PathScopedFacts(kc.Paths)...)
		for i := range facts {
			facts[i].Layer = ls.layerType
		}
		allFacts = append(allFacts, facts...)
	}

	// Filter after the precedence merge so a higher-precedence layer that
	// deprecates a slug hides it rather than surfacing a lower layer's copy.
	merged := FilterByLifecycleFor(p.mergeWithPrecedence(gate.withhold(allFacts)), p.config.IncludeStates, draftAuthors)
	if scope != nil {
		merged = scope.Filter(merged)
	}
	merged, scopedOut := FilterByKickContext(merged, kc)
	reranked := p.rerankFisherRao(query, merged)
	prioritized := p.applyPriority(reranked)
	prioritized, collapsed := p.collapseAndDiversify(prioritized)
	prioritized = gate.demoteStale(prioritized)

	if len(pinned) > 0 {
		prioritized = withPinned(pinned, prioritized, p.config.MaxFacts)
	}
	if len(prioritized) > p.config.MaxFacts && len(pinned) == 0 {
		prioritized = prioritized[:p.config.MaxFacts]
	}

	prioritized = p.expandWithGraph(prioritized, scope, kc, gate)

	elapsed := time.Since(start).Milliseconds()
	p.logger.Info("knowledge primed",
		"facts", len(prioritized),
		"scoped_out", scopedOut,
		"stale", gate.stale,
		"retired", gate.retiredCount,
		"http_layers", len(p.layers),
		"file_stores", len(p.fileStores),
		"graph", p.graphStore != nil,
		"query_ms", elapsed,
	)

	var hints []string
	if p.context7Suggest != nil {
		seen := make(map[string]bool)
		for _, kw := range keywords {
			if seen[kw] {
				continue
			}
			seen[kw] = true
			if hint := p.context7Suggest(ctx, kw); hint != "" {
				hints = append(hints, hint)
			}
		}
	}

	return &PrimedKnowledge{
		Facts:     prioritized,
		Hints:     hints,
		QueryTime: elapsed,
		MaxBytes:  p.config.MaxBytes,
		ScopedOut: scopedOut,
		Collapsed: collapsed,
		Stale:     gate.stale,
		Retired:   gate.retiredCount,
	}
}

// rerankFisherRao reranks facts using Fisher-Rao similarity between the query
// embedding and each fact's title+body embedding. The Confidence field is updated
// to reflect the geometric score, which the downstream priority sort uses as a
// tiebreaker within the same fact type.
func (p *Primer) rerankFisherRao(query string, facts []Fact) []Fact {
	if len(facts) == 0 {
		return facts
	}

	queryEmb := p.embedder.Embed(query)
	queryGaussian := NewGaussianFromEmbedding(queryEmb, defaultSigmaInitial)

	for i := range facts {
		factText := facts[i].Title + " " + facts[i].Body
		factEmb := p.embedder.Embed(factText)
		factGaussian := NewGaussianFromEmbedding(factEmb, defaultSigmaInitial)

		frScore := GraduatedScore(queryGaussian, factGaussian, facts[i].UsageCount)

		// Blend with the original wiki confidence so BM25 signal isn't lost.
		const bm25Weight = 0.4
		facts[i].Confidence = clampScore(bm25Weight*facts[i].Confidence + (1-bm25Weight)*frScore)
	}

	sort.Slice(facts, func(i, j int) bool {
		return facts[i].Confidence > facts[j].Confidence
	})

	return facts
}

// mergeWithPrecedence deduplicates facts by slug, keeping the version from the
// highest-precedence layer (personal > project > org > community).
func (p *Primer) mergeWithPrecedence(facts []Fact) []Fact {
	seen := make(map[string]Fact)
	for _, f := range facts {
		existing, exists := seen[f.Slug]
		if !exists || f.Layer.Precedence() < existing.Layer.Precedence() {
			seen[f.Slug] = f
		}
	}

	result := make([]Fact, 0, len(seen))
	for _, f := range seen {
		result = append(result, f)
	}
	return result
}

// applyPriority sorts facts by configured type priority, then by confidence.
func (p *Primer) applyPriority(facts []Fact) []Fact {
	priorityMap := make(map[string]int)
	for i, typ := range p.config.Priority {
		priorityMap[typ] = i
	}
	defaultPriority := len(p.config.Priority)

	sort.Slice(facts, func(i, j int) bool {
		pi := defaultPriority
		pj := defaultPriority
		if idx, ok := priorityMap[string(facts[i].Type)]; ok {
			pi = idx
		}
		if idx, ok := priorityMap[string(facts[j].Type)]; ok {
			pj = idx
		}
		if pi != pj {
			return pi < pj
		}
		return facts[i].Confidence > facts[j].Confidence
	})

	return facts
}

const (
	// DefaultPrimerMMRLambda is λ in the maximal-marginal-relevance objective
	// (#22340): the next fact maximizes λ·relevance − (1−λ)·max similarity to
	// the facts already selected. 0.7 keeps relevance in charge while still
	// preferring a different source (bead vs retro vs reviewer rule) over a
	// restatement. Override with knowledge.primer.mmr_lambda.
	DefaultPrimerMMRLambda = 0.7
	// primerDuplicateSimilarity is the TF cosine above which two facts are the
	// same knowledge restated: the lower-ranked one folds into the
	// higher-ranked representative before the budget is spent.
	primerDuplicateSimilarity = 0.85
	// DefaultPrimerMaxAgeDays is the knowledge-aging threshold (#23961): an
	// approved entry whose provenance is older than this many days is no
	// longer injected into a kick as plain fact. 180 matches the freshness
	// bucket the confidence scoring already uses (<180d), so the primer ages
	// on the same clock the search layer scores. Override with
	// knowledge.primer.max_age_days or HIVE_KNOWLEDGE_PRIMER_MAX_AGE_DAYS.
	DefaultPrimerMaxAgeDays = 180
	// primerMaxAgeDaysEnv overrides the configured aging threshold.
	primerMaxAgeDaysEnv = "HIVE_KNOWLEDGE_PRIMER_MAX_AGE_DAYS"
)

// EffectiveMaxAgeDays resolves the aging threshold: the
// HIVE_KNOWLEDGE_PRIMER_MAX_AGE_DAYS environment variable wins, then the
// configured value, then DefaultPrimerMaxAgeDays. A configured zero means
// "use the default"; an unparsable or negative env value is ignored.
func (c PrimerConfig) EffectiveMaxAgeDays() int {
	fallback := DefaultPrimerMaxAgeDays
	if c.MaxAgeDays > 0 {
		fallback = c.MaxAgeDays
	}
	raw := strings.TrimSpace(os.Getenv(primerMaxAgeDaysEnv))
	if raw == "" {
		return fallback
	}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		return n
	}
	return fallback
}

// agingGate carries one kick's knowledge-aging decisions (#23961): the
// freshness cut-off and the retirement registry. It withholds entries a
// registry page retires, marks entries older than the cut-off stale (they
// stay in the kick, flagged with their date and ranked last), and counts
// both so the render and the logs can say what happened.
type agingGate struct {
	cutoff       time.Time
	retired      map[string]bool
	stale        int
	retiredCount int
}

// newAgingGate builds the gate for a kick primed at now. A nil-safe zero
// gate (no registry, threshold from the primer config) never withholds on
// freshness alone when no provenance is recorded.
func (p *Primer) newAgingGate(now time.Time) *agingGate {
	g := &agingGate{
		cutoff:  now.AddDate(0, 0, -p.config.EffectiveMaxAgeDays()),
		retired: make(map[string]bool),
	}
	for _, ls := range p.fileStores {
		for id := range ls.store.RetiredSlugs() {
			g.retired[id] = true
		}
	}
	for _, ps := range p.pinned {
		if store := ps.open(p); store != nil {
			for id := range store.RetiredSlugs() {
				g.retired[id] = true
			}
		}
	}
	return g
}

// withhold drops every fact whose slug a registry page retires. Retired
// entries stay in their store and searchable; they just never prime a kick.
func (g *agingGate) withhold(facts []Fact) []Fact {
	if len(g.retired) == 0 || len(facts) == 0 {
		return facts
	}
	out := facts[:0:0]
	for _, f := range facts {
		if g.retired[f.Slug] {
			g.retiredCount++
			continue
		}
		out = append(out, f)
	}
	return out
}

// markOne flags one fact older than the cut-off. A fact with no recorded
// freshness is never aged: unknown provenance is not staleness.
func (g *agingGate) markOne(f Fact) Fact {
	if when := f.FreshnessTime(); !when.IsZero() && when.Before(g.cutoff) {
		f.Stale = true
		g.stale++
	}
	return f
}

// markStale flags facts older than the cut-off, in place.
func (g *agingGate) markStale(facts []Fact) []Fact {
	for i := range facts {
		facts[i] = g.markOne(facts[i])
	}
	return facts
}

// demoteStale is markStale plus reordering: fresh facts keep the rank the
// primer computed and stale ones move to the back, so the max_facts budget
// is spent on fresh knowledge before stale knowledge, and a stale entry
// only reaches the kick when fresh ones did not fill it.
func (g *agingGate) demoteStale(facts []Fact) []Fact {
	facts = g.markStale(facts)
	fresh := make([]Fact, 0, len(facts))
	var stale []Fact
	for _, f := range facts {
		if f.Stale {
			stale = append(stale, f)
		} else {
			fresh = append(fresh, f)
		}
	}
	return append(fresh, stale...)
}

// collapseAndDiversify folds near-duplicates into their highest-ranked
// representative and then orders the survivors by maximal marginal relevance
// (#22340). candidates arrive in the primer's deterministic rank order
// (type priority, then confidence); the returned slice is in MMR selection
// order and its length is the input's — the caller's max-facts cap still
// applies. The count of folded facts is returned for the render's marker.
func (p *Primer) collapseAndDiversify(candidates []Fact) ([]Fact, int) {
	if len(candidates) < 2 || p.embedder == nil {
		return candidates, 0
	}

	// Collapse: visit in rank order so the first of a cluster is the
	// representative, and compare each fact only with representatives already
	// kept. Embeddings are cached, so each fact is embedded once.
	reps := make([]Fact, 0, len(candidates))
	repsEmb := make([][]float64, 0, len(candidates))
	collapsed := 0
	for _, f := range candidates {
		emb := p.embedder.Embed(primerFactText(f))
		duplicate := false
		for i := range reps {
			if CosineSimilarity(emb, repsEmb[i]) >= primerDuplicateSimilarity {
				duplicate = true
				break
			}
		}
		if duplicate {
			collapsed++
			continue
		}
		reps = append(reps, f)
		repsEmb = append(repsEmb, emb)
	}

	return p.mmrSelect(reps, repsEmb, p.mmrLambda()), collapsed
}

// primerFactText is the text a fact's similarity is measured on: the same
// title+body the Fisher-Rao rerank embeds.
func primerFactText(f Fact) string { return f.Title + " " + f.Body }

// mmrLambda returns the configured λ, or the default when unset or invalid.
func (p *Primer) mmrLambda() float64 {
	if p.config.MMRLambda > 0 && p.config.MMRLambda <= 1 {
		return p.config.MMRLambda
	}
	return DefaultPrimerMMRLambda
}

// mmrSelect orders facts by maximal marginal relevance. The first pick is the
// candidate the primer already ranked first; each later pick maximizes
// λ·relevance − (1−λ)·max similarity to the selection so far. Relevance is the
// candidate's rank (n−i)/n, so the type-priority-then-confidence order the
// caller established stays the dominant signal and MMR only breaks near ties
// toward a different source. Ties break toward the earlier candidate in rank
// order, so the output is deterministic for a given input.
func (p *Primer) mmrSelect(candidates []Fact, embs [][]float64, lambda float64) []Fact {
	n := len(candidates)
	if n < 2 {
		return candidates
	}

	maxSim := make([]float64, n) // similarity to the nearest selected fact
	chosen := make([]bool, n)
	out := make([]Fact, 0, n)
	for len(out) < n {
		best := -1
		var bestScore float64
		for i := range candidates {
			if chosen[i] {
				continue
			}
			relevance := float64(n-i) / float64(n)
			score := lambda*relevance - (1-lambda)*maxSim[i]
			if best < 0 || score > bestScore {
				best, bestScore = i, score
			}
		}
		chosen[best] = true
		out = append(out, candidates[best])
		for i := range candidates {
			if chosen[i] {
				continue
			}
			if s := CosineSimilarity(embs[best], embs[i]); s > maxSim[i] {
				maxSim[i] = s
			}
		}
	}
	return out
}

// SetContext7Suggester sets the callback that checks Context7 for library docs.
func (p *Primer) SetContext7Suggester(fn Context7Suggester) {
	p.context7Suggest = fn
}

// SetGraphStore attaches a graph store for one-hop related-fact expansion.
func (p *Primer) SetGraphStore(gs *GraphStore) {
	p.graphStore = gs
	p.logger.Info("primer: graph store attached")
}

const graphExpansionConfidenceDecay = 0.8

// expandWithGraph performs one-hop traversal from each primed fact's slug,
// pulling in related facts that aren't already in the result set. A non-nil
// scope excludes related facts outside it, and a related fact's own `scope:`
// must admit the kick context. The aging gate applies to related facts too:
// a retired id is never pulled in, and a stale one is marked (#23961).
func (p *Primer) expandWithGraph(facts []Fact, scope *TOCScope, kc KickContext, gate *agingGate) []Fact {
	if p.graphStore == nil || len(facts) == 0 {
		return facts
	}

	slugSet := make(map[string]bool, len(facts))
	for _, f := range facts {
		slugSet[f.Slug] = true
	}

	const graphTraversalDepth = 1
	var expanded []Fact
	for _, f := range facts {
		neighbors := p.graphStore.Neighbors(f.Slug, graphTraversalDepth)
		for _, t := range neighbors {
			relSlug := t.Object
			if t.Object == f.Slug {
				relSlug = t.Subject
			}
			if slugSet[relSlug] || gate.retired[relSlug] {
				continue
			}
			slugSet[relSlug] = true
			for _, ls := range p.fileStores {
				if relFact, err := ls.store.ReadPage(relSlug); err == nil {
					relFact.Layer = ls.layerType
					var draftAuthors []string
					if scope != nil {
						draftAuthors = scope.DraftAuthors
					}
					if !lifecycleAllowedFor(*relFact, relFact.EffectiveState(), p.config.IncludeStates, draftAuthors) {
						break
					}
					if scope != nil && !scope.InScope(*relFact) {
						break
					}
					if !relFact.Scope.Admits(kc) {
						break
					}
					relFact.Confidence *= graphExpansionConfidenceDecay
					expanded = append(expanded, gate.markOne(*relFact))
					break
				}
			}
		}
	}

	facts = append(facts, expanded...)
	if len(facts) > p.config.MaxFacts {
		facts = facts[:p.config.MaxFacts]
	}
	return facts
}

// buildQuery constructs a search string from file paths and keywords.
func buildQuery(filePaths []string, keywords []string) string {
	var parts []string

	for _, fp := range filePaths {
		segments := strings.Split(fp, "/")
		if len(segments) > 0 {
			filename := segments[len(segments)-1]
			name := strings.TrimSuffix(filename, ".go")
			name = strings.TrimSuffix(name, ".ts")
			name = strings.TrimSuffix(name, ".tsx")
			name = strings.TrimSuffix(name, ".js")
			if name != "" && name != "index" {
				parts = append(parts, name)
			}
		}
	}

	parts = append(parts, keywords...)

	return strings.Join(parts, " ")
}

// FileStoreNames returns the names of the registered file stores in
// registration order.
func (p *Primer) FileStoreNames() []string {
	out := make([]string, 0, len(p.fileStores))
	for _, s := range p.fileStores {
		out = append(out, s.name)
	}
	return out
}

// PrimerSource is one source a primer draws kick facts from.
type PrimerSource struct {
	// Name is the file store's registered name, or the layer type for an
	// HTTP wiki layer (its endpoint is deliberately not exposed).
	Name  string    `json:"name"`
	Layer LayerType `json:"layer"`
	// Kind is "wiki" for an HTTP wiki layer, "store" for a local FileStore
	// (vault, git source, bead-synth vault).
	Kind string `json:"kind"`
}

// Sources lists every source the primer queries: HTTP wiki layers first,
// then local file stores in registration order.
func (p *Primer) Sources() []PrimerSource {
	out := make([]PrimerSource, 0, len(p.layers)+len(p.fileStores))
	for _, l := range p.layers {
		out = append(out, PrimerSource{Name: string(l.layerType), Layer: l.layerType, Kind: "wiki"})
	}
	for _, s := range p.fileStores {
		out = append(out, PrimerSource{Name: s.name, Layer: s.layerType, Kind: "store"})
	}
	return out
}

// MaxBytes is the rendered-prompt cap this primer applies (PrimerConfig.MaxBytes
// after defaults).
func (p *Primer) MaxBytes() int { return p.config.MaxBytes }
