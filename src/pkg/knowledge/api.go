package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const localKnowledgeDir = "/data/knowledge"

// knowledgeBaseDir is the root for imported document metadata and document
// vaults. Production uses localKnowledgeDir; tests override it for hermetic
// temp-dir-backed ingestion.
var knowledgeBaseDir = localKnowledgeDir

// SetBaseDirForTest redirects package storage to dir for the lifetime of t.
func SetBaseDirForTest(t interface {
	Helper()
	Cleanup(func())
}, dir string) {
	t.Helper()
	old := knowledgeBaseDir
	knowledgeBaseDir = dir
	t.Cleanup(func() { knowledgeBaseDir = old })
}

// vaultsBaseDir is where user-created knowledge channels (vaults) are stored on
// the spoke's data volume, one directory per channel. It mirrors the location the
// bead synthesizer uses for its own vault. A var (not const) only so purge/create
// tests can point it at a temp dir; production never reassigns it.
var vaultsBaseDir = "/data/vaults"

// reservedVaultName is the automation vault the bead synthesizer writes into. It
// must never be offered to users as an import target nor be creatable/writable by
// hand: importing into it would corrupt the synthesizer's own store, and it is
// deliberately hidden from every user-facing channel picker. See issue #3581,
// where the Import Facts dropdown surfaced this vault as the only option and every
// import failed with "layer bead-synth-wiki has no configured endpoint".
const reservedVaultName = "bead-synth-wiki"

// KnowledgeAPI provides a unified interface for dashboard endpoints to query
// across all configured wiki layers.
type KnowledgeAPI struct {
	mu             sync.RWMutex
	layers         []layerClient
	config         KnowledgeConfig
	promoter       *Promoter
	subscriptions  []Subscription
	vaults         []*FileStore
	gitSources     []*GitSource
	docSources     []*DocumentSource
	graphStore     *GraphStore
	logger         *slog.Logger
	context7APIKey string
}

// Subscription represents a user-added wiki endpoint.
type Subscription struct {
	URL   string    `json:"url"`
	Layer LayerType `json:"layer"`
	Name  string    `json:"name"`
	Added time.Time `json:"added"`
}

// NewKnowledgeAPI creates a dashboard-facing API from the full knowledge config.
func NewKnowledgeAPI(layers []LayerConfig, config KnowledgeConfig, logger *slog.Logger) *KnowledgeAPI {
	var clients []layerClient
	for _, l := range layers {
		endpoint := l.Endpoint()
		if endpoint == "" {
			continue
		}
		clients = append(clients, layerClient{
			layerType: l.Type,
			client:    NewClient(endpoint, logger),
		})
	}

	promoter := NewPromoter(layers, config.Curator, logger)

	api := &KnowledgeAPI{
		layers:         clients,
		config:         config,
		promoter:       promoter,
		logger:         logger,
		context7APIKey: os.Getenv("CONTEXT7_API_KEY"),
	}
	api.reloadDocuments()
	api.autoImportContext7()
	return api
}

// SetContext7APIKey configures the API key for Context7 library imports.
func (k *KnowledgeAPI) SetContext7APIKey(key string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.context7APIKey = key
}

// WireContext7Suggester attaches a Context7 suggestion callback to the primer.
// When the primer builds knowledge for an agent kick, it checks if Context7
// has docs for any of the task's keywords that aren't already imported.
func (k *KnowledgeAPI) WireContext7Suggester(primer *Primer) {
	if k.context7APIKey == "" {
		return
	}
	primer.SetContext7Suggester(func(ctx context.Context, keyword string) string {
		k.mu.RLock()
		for _, ds := range k.docSources {
			if strings.Contains(strings.ToLower(ds.metadata.Title), strings.ToLower(keyword)) {
				k.mu.RUnlock()
				return ""
			}
		}
		k.mu.RUnlock()

		results, err := SearchContext7(ctx, keyword, k.context7APIKey)
		if err != nil || len(results) == 0 {
			return ""
		}
		best := results[0]
		return fmt.Sprintf("Context7 docs available for **%s** (%s) — run `bd kb import-ctx7 %s` to import", best.Title, best.ID, best.ID)
	})
}

// LayerStatus describes the health of a single wiki layer.
type LayerStatus struct {
	Type    LayerType `json:"type"`
	URL     string    `json:"url"`
	Healthy bool      `json:"healthy"`
	Pages   int       `json:"pages,omitempty"`
}

// SearchAll queries all reachable layers and returns tagged results.
func (k *KnowledgeAPI) SearchAll(ctx context.Context, query string, typeFilter string, limit int) []Fact {
	var all []Fact
	for _, lc := range k.wikiLayers() {
		results, err := lc.client.Search(ctx, query, typeFilter, limit)
		if err != nil {
			k.logger.Warn("knowledge search failed", "layer", lc.layerType, "error", err)
			continue
		}
		source := lc.wikiSourceLayer()
		for _, r := range results {
			all = append(all, applyConfidence(Fact{
				Slug:        r.Slug,
				Title:       r.Title,
				Type:        FactType(r.Type),
				Body:        r.Snippet,
				Confidence:  r.Confidence,
				Status:      r.Status,
				Tags:        r.Tags,
				Layer:       lc.layerType,
				SourceLayer: source,
			}, confidenceInput{Raw: r.Confidence, HasRaw: r.Confidence > 0, Type: FactType(r.Type), Layer: lc.layerType, Status: r.Status, Tags: r.Tags}))
		}
	}
	return all
}

// LayerFacts returns facts from a specific layer.
func (k *KnowledgeAPI) LayerFacts(ctx context.Context, layer LayerType, typeFilter string) []Fact {
	for _, lc := range k.wikiLayers() {
		if !lc.matchesWikiLayer(layer) {
			continue
		}
		results, err := lc.client.ListPages(ctx, typeFilter)
		if err != nil {
			k.logger.Warn("layer list failed", "layer", layer, "error", err)
			return nil
		}
		facts := make([]Fact, len(results))
		source := lc.wikiSourceLayer()
		for i, r := range results {
			facts[i] = applyConfidence(Fact{
				Slug:        r.Slug,
				Title:       r.Title,
				Type:        FactType(r.Type),
				Body:        r.Snippet,
				Confidence:  r.Confidence,
				Status:      r.Status,
				Tags:        r.Tags,
				Layer:       lc.layerType,
				SourceLayer: source,
			}, confidenceInput{Raw: r.Confidence, HasRaw: r.Confidence > 0, Type: FactType(r.Type), Layer: lc.layerType, Status: r.Status, Tags: r.Tags})
		}
		return facts
	}
	return nil
}

// ReadFact returns a single fact from the first layer that has it.
func (k *KnowledgeAPI) ReadFact(ctx context.Context, slug string) (*Fact, error) {
	if f := k.readWikiFact(ctx, "", slug); f != nil {
		return f, nil
	}
	if f, err := k.VaultFact(slug); err == nil {
		return f, nil
	}
	return nil, nil
}

// ReadFactInLayer reads a fact only from the requested wiki, vault or git source.
func (k *KnowledgeAPI) ReadFactInLayer(ctx context.Context, layer LayerType, slug string) (*Fact, error) {
	if layer == "" {
		return nil, nil
	}
	if name, ok := strings.CutPrefix(string(layer), "git_source:"); ok {
		return k.readGitSourceFact(name, slug)
	}
	name, qualified := strings.CutPrefix(string(layer), "vault:")
	if !qualified && (strings.HasPrefix(string(layer), wikiSourcePrefix) || k.clientForLayer(layer) != nil) {
		return k.readWikiFact(ctx, layer, slug), nil
	}
	if store := vaultForRead(k.FileStores(), name); store != nil {
		f, err := store.ReadPage(slug)
		if err == nil {
			f.SourceLayer = vaultSourceLayer(store)
		}
		return f, err
	}
	if !qualified {
		return k.readGitSourceFact(name, slug)
	}
	return nil, nil
}

func (k *KnowledgeAPI) readWikiFact(ctx context.Context, layer LayerType, slug string) *Fact {
	for _, lc := range k.wikiLayers() {
		if layer != "" && !lc.matchesWikiLayer(layer) {
			continue
		}
		page, err := lc.client.ReadPage(ctx, slug)
		if err != nil {
			continue
		}
		f := applyConfidence(Fact{
			Slug:        page.Slug,
			Title:       page.Title,
			Type:        FactType(page.Type),
			Body:        page.Body,
			Confidence:  page.Confidence,
			Status:      page.Status,
			Tags:        page.Tags,
			Layer:       lc.layerType,
			SourceLayer: lc.wikiSourceLayer(),
		}, confidenceInput{Raw: page.Confidence, HasRaw: page.Confidence > 0, Type: FactType(page.Type), Layer: lc.layerType, Status: page.Status, Tags: page.Tags})
		return &f
	}
	return nil
}

// Health checks all configured layers and returns their status.
func (k *KnowledgeAPI) Health(ctx context.Context) []LayerStatus {
	layers := k.wikiLayers()
	statuses := make([]LayerStatus, len(layers))
	for i, lc := range layers {
		statuses[i] = LayerStatus{
			Type:    lc.layerType,
			URL:     lc.client.baseURL,
			Healthy: lc.client.Healthy(ctx),
		}
		if statuses[i].Healthy {
			stats, err := lc.client.Stats(ctx)
			if err == nil {
				statuses[i].Pages = stats.TotalPages
			}
		}
	}
	return statuses
}

// Stats returns aggregate stats across all layers.
func (k *KnowledgeAPI) Stats(ctx context.Context) map[string]interface{} {
	result := map[string]interface{}{
		"enabled": k.config.Enabled,
		"engine":  k.config.Engine,
	}

	layers := k.wikiLayers()
	vaults := k.FileStores()
	layerStats := make([]map[string]interface{}, 0, len(layers)+len(vaults))
	for _, lc := range layers {
		ls := map[string]interface{}{
			"type":         lc.layerType,
			"source_layer": lc.wikiSourceLayer(),
			"url":          lc.client.baseURL,
			"healthy":      false,
		}
		stats, err := lc.client.Stats(ctx)
		if err == nil {
			ls["healthy"] = true
			ls["total_pages"] = stats.TotalPages
			ls["by_type"] = stats.ByType
			ls["by_status"] = stats.ByStatus
			ls["stale"] = stats.Stale
			ls["orphaned"] = stats.Orphaned
		}
		layerStats = append(layerStats, ls)
	}

	for _, v := range vaults {
		vs := v.Stats()
		layerStats = append(layerStats, map[string]interface{}{
			"type":         v.Name(),
			"source_layer": vaultSourceLayer(v),
			"healthy":      true,
			"total_pages":  vs.TotalPages,
			// Aged counts entries older than the primer's aging threshold
			// by their provenance date (#23961): the re-verification
			// backlog the dashboard's Knowledge view surfaces.
			"aged": v.AgedCount(time.Now().AddDate(0, 0, -k.config.Primer.EffectiveMaxAgeDays())),
		})
	}

	sources := k.gitSourceSnapshot()
	gitLayers := gitSourceLayers(sources)
	for _, gs := range sources {
		info := gs.Info()
		ls := map[string]interface{}{
			"type":        "git_source:" + info.Name,
			"layer":       info.Layer,
			"url":         info.URL,
			"subpath":     info.Subpath,
			"healthy":     info.Ready,
			"total_pages": info.Pages,
		}
		if source := gitLayers[gs]; source != LayerType("git_source:"+info.Name) {
			ls["source_layer"] = source
		}
		layerStats = append(layerStats, ls)
	}

	result["layers"] = layerStats
	result["layers_count"] = len(layerStats)

	return result
}

// CreateFactRequest is the payload for creating a new fact.
//
// State is the lifecycle state the fact is created in: empty or "approved"
// (the default) ingests into the layer as before; "draft" writes the fact
// into the local vault (channel) named Layer with `state: draft`, because
// only a local channel records lifecycle state and lets an operator approve
// or discard the fact later (#17056). Deprecated and superseded are states
// a fact moves into, never ones it is created in.
type CreateFactRequest struct {
	Title      string   `json:"title"`
	Body       string   `json:"body"`
	Type       string   `json:"type"`
	Tags       []string `json:"tags"`
	Layer      string   `json:"layer"`
	Confidence float64  `json:"confidence"`
	SourceRef  string   `json:"source_ref,omitempty"`
	State      string   `json:"state,omitempty"`
}

var (
	// ErrNoDraftChannel is returned by CreateFact for a draft fact whose
	// Layer names no connected local channel.
	ErrNoDraftChannel = errors.New("draft facts are written to a local channel")
	// ErrFactExists is returned by CreateFact for a draft fact whose title
	// maps to an entry that already exists in the channel.
	ErrFactExists = errors.New("a fact with this title already exists")
	// ErrReadOnlyLayer is returned by CreateFact when the target is a
	// read-only source such as a git repository.
	ErrReadOnlyLayer = errors.New("knowledge layer is read-only")
	// ErrReservedChannel is returned by CreateFact when the target is the
	// automation channel the bead synthesizer owns.
	ErrReservedChannel = errors.New("knowledge channel is reserved for automation")
)

// ParseCreateState validates the state a fact is created in. Empty means
// the default (approved); only draft and approved are accepted.
func ParseCreateState(s string) (LifecycleState, error) {
	if strings.TrimSpace(s) == "" {
		return "", nil
	}
	st, err := ParseLifecycleState(s)
	if err != nil {
		return "", err
	}
	if st != StateDraft && st != StateApproved {
		return "", fmt.Errorf("a fact is created as %s or %s, not %s", StateDraft, StateApproved, st)
	}
	return st, nil
}

// CreateFact ingests a new fact into the specified layer.
func (k *KnowledgeAPI) CreateFact(ctx context.Context, req CreateFactRequest) error {
	state, err := ParseCreateState(req.State)
	if err != nil {
		return err
	}
	// The reserved automation channel is never a user write target, whatever
	// the requested state; the bead synthesizer owns it (#3581, #21678).
	if strings.EqualFold(strings.TrimSpace(req.Layer), reservedVaultName) {
		return fmt.Errorf("%w: %q cannot accept facts; pick or create another channel", ErrReservedChannel, reservedVaultName)
	}
	fact := ExtractedFact{
		Title:      req.Title,
		Body:       req.Body,
		Type:       FactType(req.Type),
		Confidence: req.Confidence,
		Tags:       req.Tags,
		SourcePR:   createFactSource(req.SourceRef),
		SourceDate: time.Now(),
	}
	if state == StateDraft {
		return k.createDraftFact(req.Layer, fact)
	}

	layer := LayerType(req.Layer)
	if strings.HasPrefix(string(layer), "git_source:") {
		return fmt.Errorf("%w: %s cannot accept facts", ErrReadOnlyLayer, layer)
	}
	// A connected local channel is writable too. Mirror ImportFacts and prefer
	// it over a remote endpoint of the same name, so a hive with only local
	// channels (the common spoke case) can still create facts (#21678).
	if v := k.vaultByName(string(layer)); v != nil {
		if err := v.WriteFacts([]ExtractedFact{fact}); err != nil {
			return fmt.Errorf("writing fact to channel %q: %w", layer, err)
		}
		k.triggerVaultReindex(v.RootDir())
		k.logger.Info("fact created", "title", req.Title, "channel", layer, "type", req.Type)
		return nil
	}
	client := k.clientForLayer(layer)
	if client == nil {
		return fmt.Errorf("layer %s has no configured endpoint", req.Layer)
	}

	if err := client.IngestFacts(ctx, []ExtractedFact{fact}); err != nil {
		return fmt.Errorf("ingesting fact: %w", err)
	}

	k.logger.Info("fact created", "title", req.Title, "layer", req.Layer, "type", req.Type)
	return nil
}

func createFactSource(sourceRef string) string {
	sourceRef = strings.TrimSpace(sourceRef)
	if sourceRef == "" {
		return "manual"
	}
	return sourceRef
}

// createDraftFact writes fact with `state: draft` into the local channel
// named channel. A remote wiki layer cannot hold a draft: it records only a
// status, and an unknown status loads as approved, so a draft sent there
// would reach primers at once. An existing entry with the same title is
// never overwritten, so a draft cannot replace an approved fact.
func (k *KnowledgeAPI) createDraftFact(channel string, fact ExtractedFact) error {
	v := k.vaultByName(channel)
	if v == nil {
		return fmt.Errorf("%w; no channel named %q", ErrNoDraftChannel, channel)
	}
	if strings.TrimSpace(fact.Title) == "" {
		return errors.New("a draft fact needs a title")
	}
	if _, err := os.Lstat(v.factPath(fact.Title)); err == nil {
		return fmt.Errorf("%w in channel %q: %q", ErrFactExists, channel, fact.Title)
	}
	fact.State = StateDraft
	if err := v.WriteFacts([]ExtractedFact{fact}); err != nil {
		return fmt.Errorf("writing draft fact to channel %q: %w", channel, err)
	}
	k.triggerVaultReindex(v.RootDir())
	k.logger.Info("draft fact created", "title", fact.Title, "channel", channel, "type", fact.Type)
	return nil
}

// UpdateFactRequest is the payload for updating an existing fact.
//
// State and SupersededBy change a fact's lifecycle (#11102). On a local
// vault (channel) they rewrite the fact's frontmatter; SupersededBy marks the
// fact superseded and links both facts. Remote wiki layers only carry a
// status, so State is forwarded as the status there and SupersededBy is
// rejected.
type UpdateFactRequest struct {
	Title        string   `json:"title"`
	Body         string   `json:"body"`
	Type         string   `json:"type"`
	Tags         []string `json:"tags"`
	Status       string   `json:"status"`
	Confidence   float64  `json:"confidence"`
	State        string   `json:"state,omitempty"`
	SupersededBy string   `json:"superseded_by,omitempty"`
}

// UpdateFact modifies an existing fact in the specified layer.
func (k *KnowledgeAPI) UpdateFact(ctx context.Context, layer LayerType, slug string, req UpdateFactRequest) error {
	if req.State != "" || req.SupersededBy != "" {
		if v := k.vaultByName(string(layer)); v != nil {
			return k.updateVaultLifecycle(v, slug, req)
		}
	}

	client := k.clientForLayer(layer)
	if client == nil {
		return fmt.Errorf("layer %s has no configured endpoint", layer)
	}
	if req.SupersededBy != "" {
		return fmt.Errorf("layer %s does not support supersession links; supersede facts in a local channel", layer)
	}
	if req.State != "" {
		st, err := ParseLifecycleState(req.State)
		if err != nil {
			return err
		}
		if req.Status == "" {
			req.Status = string(st)
		}
	}

	update := pageUpdateRequest{
		Title:      req.Title,
		Body:       req.Body,
		Type:       req.Type,
		Confidence: req.Confidence,
		Tags:       req.Tags,
		Status:     req.Status,
	}

	if err := client.UpdatePage(ctx, slug, update); err != nil {
		return fmt.Errorf("updating fact %s: %w", slug, err)
	}

	k.logger.Info("fact updated", "slug", slug, "layer", layer)
	return nil
}

// updateVaultLifecycle applies a lifecycle change to a fact in a local vault.
func (k *KnowledgeAPI) updateVaultLifecycle(v *FileStore, slug string, req UpdateFactRequest) error {
	if req.SupersededBy != "" {
		if req.State != "" {
			st, err := ParseLifecycleState(req.State)
			if err != nil {
				return err
			}
			if st != StateSuperseded {
				return fmt.Errorf("superseded_by requires state %q, got %q", StateSuperseded, st)
			}
		}
		if err := v.Supersede(slug, req.SupersededBy); err != nil {
			return fmt.Errorf("superseding fact %s: %w", slug, err)
		}
		k.logger.Info("fact superseded", "slug", slug, "superseded_by", req.SupersededBy, "channel", v.Name())
		return nil
	}
	st, err := ParseLifecycleState(req.State)
	if err != nil {
		return err
	}
	if err := v.SetLifecycleState(slug, st); err != nil {
		return fmt.Errorf("updating lifecycle of fact %s: %w", slug, err)
	}
	k.logger.Info("fact lifecycle updated", "slug", slug, "state", st, "channel", v.Name())
	return nil
}

// ErrEntryNotWritable reports that no writable local channel holds the entry.
var ErrEntryNotWritable = errors.New("knowledge entry not found in a writable channel")

// ErrReplacementNotInChannel reports that a supersession target is missing
// from the channel holding the superseded entry.
var ErrReplacementNotInChannel = errors.New("replacement entry not found in the same channel")

// EntryStateChange describes a lifecycle change applied by SetEntryState.
type EntryStateChange struct {
	Channel  string
	Previous LifecycleState
	Fact     *Fact
}

// SetEntryState changes the lifecycle state of the entry id in whichever
// writable local channel holds it. A non-empty supersededBy marks the entry
// superseded by that entry, which must live in the same channel.
func (k *KnowledgeAPI) SetEntryState(id string, state LifecycleState, supersededBy string) (EntryStateChange, error) {
	return k.SetEntryStateInLayer("", id, state, supersededBy)
}

// SetEntryStateInLayer changes an entry in its identified vault. An empty
// source retains the legacy lookup by slug for existing callers.
func (k *KnowledgeAPI) SetEntryStateInLayer(source LayerType, id string, state LifecycleState, supersededBy string) (EntryStateChange, error) {
	v, before := k.writableVaultHolding(source, id)
	if v == nil {
		return EntryStateChange{}, k.notWritableError(id)
	}
	if supersededBy != "" {
		if _, err := v.ReadPage(supersededBy); err != nil {
			return EntryStateChange{}, ErrReplacementNotInChannel
		}
	}
	change := EntryStateChange{Channel: v.Name(), Previous: before.EffectiveState()}
	if err := k.updateVaultLifecycle(v, id, UpdateFactRequest{State: string(state), SupersededBy: supersededBy}); err != nil {
		return change, err
	}
	after, err := v.ReadPage(id)
	if err != nil {
		return change, err
	}
	after.SourceLayer = vaultSourceLayer(v)
	change.Fact = after
	return change, nil
}

// writableVaultHolding returns the first vault holding id whose entries a
// lifecycle change may rewrite, and the entry as currently stored. The
// reserved bead-synth vault is skipped except for drained CLI-memory entries
// (`source: cli-memory`, #17058): the drain writes those once and never
// rewrites them, so approving or discarding one cannot fight the
// synthesizer, and review is the only way a drained draft is ever primed.
func (k *KnowledgeAPI) writableVaultHolding(source LayerType, id string) (*FileStore, *Fact) {
	if id == "" {
		return nil, nil
	}
	for _, v := range k.FileStores() {
		if source != "" && source != vaultSourceLayer(v) {
			continue
		}
		f, err := v.ReadPage(id)
		if err != nil {
			continue
		}
		if v.Name() == reservedVaultName && !strings.EqualFold(strings.TrimSpace(f.Origin), AutoMemoryTag) {
			continue
		}
		return v, f
	}
	return nil, nil
}

// notWritableError is what SetEntryStateInLayer returns when no writable
// local channel holds id (#23961). The live #23349 run showed the bare
// sentinel left the operator with nowhere to go: every stale entry lived in
// a synthesized or git-source layer the state API cannot rewrite. When the
// entry can be located in a readable source, the error names that layer and
// the retirement path that does work for non-writable layers, so the next
// owner run is actionable instead of a dead end.
func (k *KnowledgeAPI) notWritableError(id string) error {
	if src := k.locateEntrySource(id); src != "" {
		return fmt.Errorf("%w: %q is held by the read-only source layer %q; the state API rewrites local writable channels only. Retire it with a retires: registry page in a repository knowledge folder (src/docs/knowledge-lifecycle.md), or re-verify the entry where it is synthesized", ErrEntryNotWritable, id, src)
	}
	return ErrEntryNotWritable
}

// locateEntrySource finds which readable source holds id: any connected
// vault (including the reserved automation channel), then git sources, then
// remote wiki layers. It returns the source layer exactly as search results
// report it, or "" when no source has the entry.
func (k *KnowledgeAPI) locateEntrySource(id string) LayerType {
	if id == "" {
		return ""
	}
	for _, v := range k.FileStores() {
		if _, err := v.ReadPage(id); err == nil {
			return vaultSourceLayer(v)
		}
	}
	for _, gs := range k.gitSourceSnapshot() {
		if f, err := k.readGitSourceFact(gs.Config().Name, id); err == nil && f != nil {
			return f.SourceLayer
		}
	}
	if f := k.readWikiFact(context.Background(), "", id); f != nil {
		return f.SourceLayer
	}
	return ""
}

// AutoMemoryVault returns the connected bead-synth vault that CLI-memory
// drains write their drafts into, or nil when it is not connected.
func (k *KnowledgeAPI) AutoMemoryVault() *FileStore {
	k.mu.RLock()
	defer k.mu.RUnlock()
	for _, v := range k.vaults {
		if v.Name() == reservedVaultName {
			return v
		}
	}
	return nil
}

// DeleteFact removes a fact from the specified layer.
func (k *KnowledgeAPI) DeleteFact(ctx context.Context, layer LayerType, slug string) error {
	client := k.clientForLayer(layer)
	if client == nil {
		return fmt.Errorf("layer %s has no configured endpoint", layer)
	}

	if err := client.DeletePage(ctx, slug); err != nil {
		return fmt.Errorf("deleting fact %s: %w", slug, err)
	}

	k.logger.Info("fact deleted", "slug", slug, "layer", layer)
	return nil
}

// Promoter exposes the layer promoter so the scheduled promotion loop can be
// built over the same clients the dashboard's manual promote path uses.
func (k *KnowledgeAPI) Promoter() *Promoter {
	return k.promoter
}

// PromoteFact promotes a fact from one layer to another (upward only).
func (k *KnowledgeAPI) PromoteFact(ctx context.Context, req PromoteRequest) PromoteResult {
	if strings.HasPrefix(string(req.FromLayer), wikiSourcePrefix) {
		source := k.wikiLayerFor(req.FromLayer)
		return k.promoter.promoteFrom(ctx, req, source.layerType, source.client)
	}
	return k.promoter.Promote(ctx, req)
}

// ImportFacts parses markdown or JSON content and ingests extracted facts.
func (k *KnowledgeAPI) ImportFacts(ctx context.Context, layer LayerType, content string, format string) (int, error) {
	// The reserved automation vault is never a valid user import target — writing
	// into it would corrupt the bead synthesizer's store (issue #3581).
	if string(layer) == reservedVaultName {
		return 0, fmt.Errorf("%q is a reserved automation channel and cannot be imported into; pick or create another channel", reservedVaultName)
	}

	var facts []ExtractedFact
	switch format {
	case "json":
		if err := parseJSONFacts(content, &facts); err != nil {
			return 0, fmt.Errorf("parsing JSON: %w", err)
		}
	case "markdown", "md":
		facts = parseMarkdownFacts(content)
	default:
		facts = parseMarkdownFacts(content)
	}
	if len(facts) == 0 {
		return 0, nil
	}

	// Prefer a local vault (channel) with this name — the common case on a spoke
	// with no remote wiki layers configured, and the fix for #3581 where import
	// used to fail because only remote "layers" were writable. Fall back to a
	// configured remote layer endpoint when no vault matches.
	if v := k.vaultByName(string(layer)); v != nil {
		if err := v.WriteFacts(facts); err != nil {
			return 0, fmt.Errorf("writing facts to channel %q: %w", layer, err)
		}
		k.triggerVaultReindex(v.RootDir())
		k.logger.Info("facts imported to vault", "count", len(facts), "channel", layer, "format", format)
		return len(facts), nil
	}

	client := k.clientForLayer(layer)
	if client == nil {
		return 0, fmt.Errorf("no writable channel named %q — create a channel first, or configure a wiki endpoint for that layer", layer)
	}
	if err := client.IngestFacts(ctx, facts); err != nil {
		return 0, fmt.Errorf("ingesting imported facts: %w", err)
	}
	k.logger.Info("facts imported", "count", len(facts), "layer", layer, "format", format)
	return len(facts), nil
}

// vaultByName returns the connected vault whose name matches (case-sensitive),
// or nil. The reserved automation vault is intentionally NOT matchable here — it
// is filtered so it can never be resolved as an import target.
func (k *KnowledgeAPI) vaultByName(name string) *FileStore {
	if name == reservedVaultName {
		return nil
	}
	return k.readableVaultByName(name)
}

func (k *KnowledgeAPI) readableVaultByName(name string) *FileStore {
	if name == "" {
		return nil
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	for _, v := range k.vaults {
		if v.Name() == name {
			return v
		}
	}
	return nil
}

// WritableVaults returns the connected vaults a user may import into — every
// vault except the reserved automation one. This is the source of truth for the
// dashboard's channel pickers (issue #3581).
func (k *KnowledgeAPI) WritableVaults() []VaultInfo {
	all := k.Vaults()
	out := make([]VaultInfo, 0, len(all))
	for _, v := range all {
		if v.Name == reservedVaultName {
			continue
		}
		out = append(out, v)
	}
	return out
}

// CreateVault creates a brand-new local knowledge channel (vault) under
// vaultsBaseDir and connects it so users can import facts into it. The name must
// be path-safe and must not collide with the reserved automation vault. Creating
// an already-existing channel is idempotent (it just connects it).
func (k *KnowledgeAPI) CreateVault(name string) (VaultInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return VaultInfo{}, fmt.Errorf("channel name is required")
	}
	if name == reservedVaultName {
		return VaultInfo{}, fmt.Errorf("%q is reserved for automation and cannot be created", reservedVaultName)
	}
	if !isSafeVaultName(name) {
		return VaultInfo{}, fmt.Errorf("invalid channel name %q: use letters, numbers, spaces, dashes or underscores", name)
	}

	dir := filepath.Join(vaultsBaseDir, slugify(name))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return VaultInfo{}, fmt.Errorf("creating channel dir: %w", err)
	}
	// ConnectVault is idempotent-ish: it errors if this exact dir is already
	// connected, which for a create-or-connect flow we treat as success.
	if err := k.ConnectVault(dir, name); err != nil && !strings.Contains(err.Error(), "already connected") {
		return VaultInfo{}, err
	}
	for _, v := range k.Vaults() {
		if v.RootDir == dir {
			return v, nil
		}
	}
	return VaultInfo{Name: name, RootDir: dir}, nil
}

// isSafeVaultName rejects names that could escape vaultsBaseDir or break the
// on-disk layout. Deliberately conservative: a channel name is a human label.
func isSafeVaultName(name string) bool {
	if len(name) > 64 || strings.ContainsAny(name, "/\\") || strings.Contains(name, "..") {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == ' ' || r == '-' || r == '_':
		default:
			return false
		}
	}
	return true
}

// Subscriptions returns the current list of subscribed wiki endpoints.
func (k *KnowledgeAPI) Subscriptions() []Subscription {
	subs := make([]Subscription, len(k.subscriptions))
	copy(subs, k.subscriptions)
	return subs
}

// AddSubscription adds a new wiki endpoint and connects a client for it.
func (k *KnowledgeAPI) AddSubscription(sub Subscription) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	for _, existing := range k.subscriptions {
		if existing.URL == sub.URL {
			return fmt.Errorf("subscription already exists: %s", sub.URL)
		}
	}

	sub.Added = time.Now()
	k.subscriptions = append(k.subscriptions, sub)

	k.layers = append(k.layers, layerClient{
		layerType: sub.Layer,
		client:    NewClient(sub.URL, k.logger),
	})

	k.logger.Info("subscription added", "url", sub.URL, "layer", sub.Layer, "name", sub.Name)
	return nil
}

// RemoveSubscription disconnects a wiki endpoint by URL.
func (k *KnowledgeAPI) RemoveSubscription(url string) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	found := false
	newSubs := make([]Subscription, 0, len(k.subscriptions))
	for _, s := range k.subscriptions {
		if s.URL == url {
			found = true
			continue
		}
		newSubs = append(newSubs, s)
	}
	if !found {
		return fmt.Errorf("subscription not found: %s", url)
	}
	k.subscriptions = newSubs

	newLayers := make([]layerClient, 0, len(k.layers))
	for _, lc := range k.layers {
		if lc.client.baseURL == url {
			continue
		}
		newLayers = append(newLayers, lc)
	}
	k.layers = newLayers

	k.logger.Info("subscription removed", "url", url)
	return nil
}

// VaultInfo describes a connected Obsidian/file-based vault for the dashboard.
type VaultInfo struct {
	Name        string         `json:"name"`
	RootDir     string         `json:"root_dir"`
	Pages       int            `json:"pages"`
	LastIndexed time.Time      `json:"last_indexed"`
	TagCounts   map[string]int `json:"tag_counts,omitempty"`
}

// ConnectVault adds a file-based vault (Obsidian, MindStudio export, or any
// directory of markdown files) as a knowledge source.
func (k *KnowledgeAPI) ConnectVault(rootDir string, name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	for _, v := range k.vaults {
		if v.RootDir() == rootDir {
			return fmt.Errorf("vault already connected: %s", rootDir)
		}
	}

	store, err := NewFileStore(rootDir, name, k.logger)
	if err != nil {
		return fmt.Errorf("connecting vault: %w", err)
	}

	k.vaults = append(k.vaults, store)
	k.logger.Info("vault connected", "name", name, "dir", rootDir, "pages", store.Stats().TotalPages)
	return nil
}

// DisconnectVault removes a file-based vault by root directory.
func (k *KnowledgeAPI) DisconnectVault(rootDir string) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	found := false
	newVaults := make([]*FileStore, 0, len(k.vaults))
	for _, v := range k.vaults {
		if v.RootDir() == rootDir {
			found = true
			continue
		}
		newVaults = append(newVaults, v)
	}
	if !found {
		return fmt.Errorf("vault not found: %s", rootDir)
	}
	k.vaults = newVaults
	k.logger.Info("vault disconnected", "dir", rootDir)
	return nil
}

// PurgeVault disconnects a vault AND deletes its files from disk. This is the
// destructive "delete channel" path (vs DisconnectVault, which only un-indexes
// and leaves files in place). It is guarded hard: the directory MUST live under
// vaultsBaseDir and MUST NOT be the reserved automation vault — a purge outside
// the vaults tree, or of bead-synth-wiki, is refused. The disconnect happens
// first so agents stop reading it before the files vanish.
func (k *KnowledgeAPI) PurgeVault(rootDir string) error {
	clean := filepath.Clean(rootDir)
	base := filepath.Clean(vaultsBaseDir)
	// Must be strictly inside vaultsBaseDir (not the base itself, not a sibling).
	if clean == base || !strings.HasPrefix(clean, base+string(filepath.Separator)) {
		return fmt.Errorf("refusing to purge %q: not inside %s", rootDir, base)
	}
	if filepath.Base(clean) == reservedVaultName {
		return fmt.Errorf("%q is reserved for automation and cannot be purged", reservedVaultName)
	}
	// Disconnect first (best effort — a vault may be purged even if it was never
	// indexed as a connected vault, e.g. a leftover dir), then remove the files.
	if err := k.DisconnectVault(rootDir); err != nil {
		k.logger.Info("purge: vault not connected, removing files anyway", "dir", clean, "err", err)
	}
	if err := os.RemoveAll(clean); err != nil {
		return fmt.Errorf("deleting channel files: %w", err)
	}
	k.logger.Info("vault purged", "dir", clean)
	return nil
}

// Vaults returns info about all connected file-based vaults.
func (k *KnowledgeAPI) Vaults() []VaultInfo {
	infos := make([]VaultInfo, len(k.vaults))
	for i, v := range k.vaults {
		stats := v.Stats()
		infos[i] = VaultInfo{
			Name:        stats.Name,
			RootDir:     stats.RootDir,
			Pages:       stats.TotalPages,
			LastIndexed: stats.LastIndexed,
			TagCounts:   stats.TagCounts,
		}
	}
	return infos
}

// GetVaultStore returns the underlying FileStore for a vault by root directory.
// This is used by the git syncer to trigger reindex after pulls.
func (k *KnowledgeAPI) GetVaultStore(rootDir string) *FileStore {
	k.mu.RLock()
	defer k.mu.RUnlock()
	for _, v := range k.vaults {
		if v.RootDir() == rootDir {
			return v
		}
	}
	return nil
}

// SetGraphStore attaches the knowledge graph for relationship-based queries.
func (k *KnowledgeAPI) SetGraphStore(gs *GraphStore) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.graphStore = gs
}

// GraphStore returns the attached graph store, or nil.
func (k *KnowledgeAPI) GraphStore() *GraphStore {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.graphStore
}

// FileStores returns all connected vault FileStores.
func (k *KnowledgeAPI) FileStores() []*FileStore {
	k.mu.RLock()
	defer k.mu.RUnlock()
	result := make([]*FileStore, len(k.vaults))
	copy(result, k.vaults)
	return result
}

// ReindexVault forces a re-scan of a specific vault.
func (k *KnowledgeAPI) ReindexVault(rootDir string) error {
	for _, v := range k.vaults {
		if v.RootDir() == rootDir {
			v.Reindex()
			return nil
		}
	}
	return fmt.Errorf("vault not found: %s", rootDir)
}

// VaultSourceLayerForFile identifies the connected vault at the file's parent directory.
func (k *KnowledgeAPI) VaultSourceLayerForFile(path string) LayerType {
	if path == "" {
		return ""
	}
	dir := filepath.Dir(path)
	k.mu.RLock()
	defer k.mu.RUnlock()
	for _, vault := range k.vaults {
		if filepath.Clean(vault.RootDir()) == dir {
			return vaultSourceLayer(vault)
		}
	}
	return ""
}

// Use the vault root to keep selectors stable across changes to display names.
func vaultSourceLayer(v *FileStore) LayerType {
	return LayerType(fmt.Sprintf("vault:sha256:%x", sha256.Sum256([]byte(v.RootDir()))))
}

func vaultForRead(vaults []*FileStore, selector string) *FileStore {
	if selector == "" {
		return nil
	}
	if digest, ok := strings.CutPrefix(selector, "sha256:"); ok && len(digest) == sha256.Size*2 {
		source := LayerType("vault:" + selector)
		for _, v := range vaults {
			if vaultSourceLayer(v) == source {
				return v
			}
		}
		return nil
	}
	for _, v := range vaults {
		if v.Name() == selector {
			return v
		}
	}
	return nil
}

// SearchAllWithVaults queries wiki layers, file-based vaults, and git sources.
func (k *KnowledgeAPI) SearchAllWithVaults(ctx context.Context, query string, typeFilter string, limit int) []Fact {
	k.mu.RLock()
	vaults := k.vaults
	sources := k.gitSources
	k.mu.RUnlock()

	results := k.SearchAll(ctx, query, typeFilter, limit)
	for _, v := range vaults {
		var facts []Fact
		if query == "" {
			facts = v.ListPages(typeFilter)
		} else {
			facts = v.Search(query, limit)
		}
		source := vaultSourceLayer(v)
		for i := range facts {
			facts[i].SourceLayer = source
		}
		results = append(results, facts...)
	}

	gitLayers := gitSourceLayers(sources)
	for _, gs := range sources {
		if !gs.Ready() {
			continue
		}
		store := gs.Store()
		var facts []Fact
		if query == "" {
			facts = store.ListPages(typeFilter)
		} else {
			facts = store.Search(query, limit)
		}
		for i := range facts {
			facts[i].Layer = gs.Config().Layer
			facts[i].SourceLayer = gitLayers[gs]
		}
		results = append(results, facts...)
	}

	return results
}

// VaultFacts returns all facts from a specific vault by name.
func (k *KnowledgeAPI) VaultFacts(name string) []Fact {
	vaults := k.FileStores()
	if v := vaultForRead(vaults, name); v != nil {
		facts := v.ListPages("")
		source := vaultSourceLayer(v)
		for i := range facts {
			facts[i].SourceLayer = source
		}
		return facts
	}
	return nil
}

// VaultFact reads a single fact from any connected vault.
func (k *KnowledgeAPI) VaultFact(slug string) (*Fact, error) {
	return k.VaultFactInScope("", slug)
}

// VaultFactInScope reads the first matching vault fact in the given scope.
// An empty scope searches all vaults.
func (k *KnowledgeAPI) VaultFactInScope(layer LayerType, slug string) (*Fact, error) {
	for _, v := range k.FileStores() {
		fact, err := v.ReadPage(slug)
		if err == nil && (layer == "" || fact.Layer == layer) {
			fact.SourceLayer = vaultSourceLayer(v)
			return fact, nil
		}

	}
	return nil, fmt.Errorf("fact not found in any vault: %s", slug)
}

// FullFact resolves a previously listed/searched fact to its full body when the
// backing store supports exact reads. List/search APIs may return snippets.
// The slug can exist in more than one store, so the lifecycle fields of the
// result are those of the page that was read, not of the listing.
func (k *KnowledgeAPI) FullFact(ctx context.Context, fact Fact) Fact {
	if strings.TrimSpace(fact.Slug) == "" {
		return fact
	}
	for _, v := range k.vaults {
		// A same-slug page from another layer must not supply the body.
		if full, err := v.ReadPage(fact.Slug); err == nil && (fact.Layer == "" || full.Layer == fact.Layer) {
			mergeFullFact(&fact, full)
			if fact.Layer == "" {
				fact.Layer = full.Layer
			}
			return fact
		}
	}
	k.mu.RLock()
	sources := append([]*GitSource(nil), k.gitSources...)
	layers := append([]layerClient(nil), k.layers...)
	k.mu.RUnlock()
	for _, gs := range sources {
		if !gs.Ready() || gs.Config().Layer != fact.Layer {
			continue
		}
		if store := gs.Store(); store != nil {
			if full, err := store.ReadPage(fact.Slug); err == nil {
				mergeFullFact(&fact, full)
				return fact
			}
		}
	}
	for _, lc := range layers {
		if lc.layerType != fact.Layer {
			continue
		}
		if page, err := lc.client.ReadPage(ctx, fact.Slug); err == nil {
			fact.Title = page.Title
			fact.Body = page.Body
			fact.Type = FactType(page.Type)
			fact.Confidence = page.Confidence
			fact.Status = page.Status
			fact.Tags = page.Tags
			// A wiki page has no lifecycle fields: its state follows its status.
			fact.State, fact.Supersedes, fact.SupersededBy = "", "", ""
			return fact
		}
	}
	return fact
}

func mergeFullFact(dst *Fact, src *Fact) {
	if src == nil {
		return
	}
	dst.Title = src.Title
	dst.Body = src.Body
	dst.Type = src.Type
	dst.Confidence = src.Confidence
	dst.Status = src.Status
	dst.Tags = src.Tags
	dst.Related = src.Related
	dst.State = src.State
	dst.Supersedes = src.Supersedes
	dst.SupersededBy = src.SupersededBy
}

// Layers returns the configured layer types for the frontend.
func (k *KnowledgeAPI) Layers() []LayerType {
	seen := make(map[LayerType]bool)
	var result []LayerType
	for _, lc := range k.wikiLayers() {
		if !seen[lc.layerType] {
			seen[lc.layerType] = true
			result = append(result, lc.layerType)
		}
	}
	return result
}

// ConnectGitSource adds a remote git repo as a knowledge source. It clones the
// repo (sparse if subpath is set), indexes the markdown files, and starts a
// periodic sync loop. Any layer level can have git sources.
func (k *KnowledgeAPI) ConnectGitSource(ctx context.Context, config GitSourceConfig) error {
	config.URL = strings.TrimSpace(config.URL)
	if err := ValidateGitSourceURLContext(ctx, config.URL); err != nil {
		return fmt.Errorf("invalid git source url: %w", err)
	}

	k.mu.RLock()
	for _, gs := range k.gitSources {
		if gs.Config().URL == config.URL && gs.Config().Subpath == config.Subpath {
			k.mu.RUnlock()
			return fmt.Errorf("git source already connected: %s (subpath: %s)", config.URL, config.Subpath)
		}
	}
	k.mu.RUnlock()

	if strings.TrimSpace(config.Branch) == "" {
		branch, err := ResolveGitSourceDefaultBranch(ctx, config.URL)
		if err != nil {
			return fmt.Errorf("git source %s: resolving default branch: %w", config.Name, err)
		}
		config.Branch = branch
	}

	gs := newGitSourceForConnect(config, knowledgeBaseDir, k.logger)
	if err := initGitSourceForConnect(gs, ctx); err != nil {
		return err
	}

	k.mu.Lock()
	k.gitSources = append(k.gitSources, gs)
	k.mu.Unlock()

	startGitSourceSync(gs, ctx)

	return nil
}

var (
	newGitSourceForConnect           = NewGitSource
	initGitSourceForConnect          = (*GitSource).Init
	startGitSourceSyncLoopForConnect = (*GitSource).StartSyncLoop
)

// startGitSourceSync runs gs's sync loop on a per-source context derived from
// ctx, so DisconnectGitSource and ReplaceGitSource can stop it without
// waiting for server shutdown. The cancel func is bound before the goroutine
// starts, so a swap that races the loop start still stops it. The loop hook
// is read on the caller's goroutine, not inside the new one, so a test that
// restores it right after ConnectGitSource returns does not race the read.
func startGitSourceSync(gs *GitSource, ctx context.Context) {
	loopCtx, done := gs.bindSyncContext(ctx)
	loop := startGitSourceSyncLoopForConnect
	go func() {
		defer close(done)
		loop(gs, loopCtx)
	}()
}

func (k *KnowledgeAPI) gitSourceSnapshot() []*GitSource {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.gitSources
}

func gitSourceID(gs *GitSource) string {
	cfg := gs.Config()
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(cfg.URL+"\x00"+cfg.Subpath)))
}

func gitSourceLayers(sources []*GitSource) map[*GitSource]LayerType {
	counts := make(map[string]int, len(sources))
	for _, gs := range sources {
		counts[gs.Config().Name]++
	}
	layers := make(map[*GitSource]LayerType, len(sources))
	for _, gs := range sources {
		name := gs.Config().Name
		if counts[name] > 1 || strings.HasPrefix(name, "sha256:") {
			name = gitSourceID(gs)
		}
		layers[gs] = LayerType("git_source:" + name)
	}
	return layers
}

func gitSourceForRead(sources []*GitSource, selector string) *GitSource {
	if selector == "" {
		return nil
	}
	if strings.HasPrefix(selector, "sha256:") {
		for _, gs := range sources {
			if gitSourceID(gs) == selector {
				if gs.Ready() {
					return gs
				}
				return nil
			}
		}
	}
	for _, gs := range sources {
		if gs.Config().Name == selector && gs.Ready() {
			return gs
		}
	}
	return nil
}

// GetGitSourceStore returns the underlying FileStore for a Git source name or ID.
func (k *KnowledgeAPI) GetGitSourceStore(selector string) *FileStore {
	if gs := gitSourceForRead(k.gitSourceSnapshot(), selector); gs != nil {
		return gs.Store()
	}
	return nil
}

// GitSourceFacts lists facts from the Git source addressed by selector.
func (k *KnowledgeAPI) GitSourceFacts(selector, typeFilter string) []Fact {
	sources := k.gitSourceSnapshot()
	gs := gitSourceForRead(sources, selector)
	if gs == nil {
		return nil
	}
	facts := gs.Store().ListPages(typeFilter)
	source := gitSourceLayers(sources)[gs]
	layer := LayerType("git_source:" + gs.Config().Name)
	for i := range facts {
		facts[i].Layer = layer
		facts[i].SourceLayer = source
	}
	return facts
}

func (k *KnowledgeAPI) readGitSourceFact(selector, slug string) (*Fact, error) {
	gs := gitSourceForRead(k.gitSourceSnapshot(), selector)
	if gs == nil {
		return nil, nil
	}
	f, err := gs.Store().ReadPage(slug)
	if err == nil {
		f.Layer = LayerType("git_source:" + gs.Config().Name)
		f.SourceLayer = LayerType("git_source:" + selector)
	}
	return f, err
}

// DisconnectGitSource removes a git source by URL and subpath.
func (k *KnowledgeAPI) DisconnectGitSource(url, subpath string) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	var removed *GitSource
	newSources := make([]*GitSource, 0, len(k.gitSources))
	for _, gs := range k.gitSources {
		if gs.Config().URL == url && gs.Config().Subpath == subpath {
			removed = gs
			continue
		}
		newSources = append(newSources, gs)
	}
	if removed == nil {
		return fmt.Errorf("%w: %s (subpath: %s)", ErrGitSourceNotFound, url, subpath)
	}
	k.gitSources = newSources
	removed.StopSyncLoop()
	k.logger.Info("git source disconnected", "url", url, "subpath", subpath)
	return nil
}

// ErrGitSourceNotFound reports that no connected git source matches the
// requested url+subpath identity.
var ErrGitSourceNotFound = errors.New("git source not found")

// ErrGitSourceConflict reports that a different connected git source already
// owns the requested url+subpath identity.
var ErrGitSourceConflict = errors.New("git source already connected")

// UpdateGitSourceMetadata changes the display name and layer of the git source
// identified by url+subpath in place. The clone, index and sync loop are kept
// (the replacement inherits the loop's cancel func), so correcting a name or
// layer never re-clones.
func (k *KnowledgeAPI) UpdateGitSourceMetadata(url, subpath, name string, layer LayerType) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	for i, gs := range k.gitSources {
		cfg := gs.Config()
		if cfg.URL != url || cfg.Subpath != subpath {
			continue
		}
		cfg.Name = name
		cfg.Layer = layer
		k.gitSources[i] = gs.withConfig(cfg)
		k.logger.Info("git source metadata updated", "url", url, "subpath", subpath, "name", name, "layer", layer)
		return nil
	}
	return fmt.Errorf("%w: %s (subpath: %s)", ErrGitSourceNotFound, url, subpath)
}

// ReplaceGitSource swaps the git source identified by oldURL+oldSubpath for a
// freshly cloned and indexed source described by config. The old source keeps
// serving, and its clone directory is left untouched, until the new one is
// ready, so a failed clone leaves it exactly in place. When the two resolve
// to the same clone directory (only the branch moved, or the URL changed by
// scheme or a `.git` suffix that the slug strips) the new branch is cloned
// into a sibling staging directory and renamed over the old clone only after
// it has been indexed; reusing the old checkout would silently keep its
// branch. The old source's sync loop is
// stopped once it is swapped out, so nothing keeps pulling the old remote. If
// the old source was disconnected while the clone ran, the new source is not
// published: the operator's Remove wins and ErrGitSourceNotFound is returned.
func (k *KnowledgeAPI) ReplaceGitSource(ctx context.Context, oldURL, oldSubpath string, config GitSourceConfig) error {
	config.URL = strings.TrimSpace(config.URL)
	if err := ValidateGitSourceURLContext(ctx, config.URL); err != nil {
		return fmt.Errorf("invalid git source url: %w", err)
	}

	var old *GitSource
	k.mu.RLock()
	for _, gs := range k.gitSources {
		cfg := gs.Config()
		if cfg.URL == oldURL && cfg.Subpath == oldSubpath {
			old = gs
		} else if cfg.URL == config.URL && cfg.Subpath == config.Subpath {
			k.mu.RUnlock()
			return fmt.Errorf("%w: %s (subpath: %s)", ErrGitSourceConflict, config.URL, config.Subpath)
		}
	}
	k.mu.RUnlock()
	if old == nil {
		return fmt.Errorf("%w: %s (subpath: %s)", ErrGitSourceNotFound, oldURL, oldSubpath)
	}

	if strings.TrimSpace(config.Branch) == "" {
		branch, err := ResolveGitSourceDefaultBranch(ctx, config.URL)
		if err != nil {
			return fmt.Errorf("git source %s: resolving default branch: %w", config.Name, err)
		}
		config.Branch = branch
	}

	gs := newGitSourceForConnect(config, knowledgeBaseDir, k.logger)
	finalDir := gs.CloneDir()
	// Compare clone directories, not URL+subpath: the slug strips the scheme
	// and a ".git" suffix, so a URL edit can still land on the old checkout.
	sameCloneDir := finalDir == old.CloneDir()
	var staging string
	if sameCloneDir {
		dir, err := gitSourceStagingDir(finalDir)
		if err != nil {
			return fmt.Errorf("git source %s: preparing staging clone: %w", config.Name, err)
		}
		staging = dir
		gs.relocate(staging)
		// Whether the clone fails or is promoted, nothing must be left behind.
		defer os.RemoveAll(staging)
	}
	if err := initGitSourceForConnect(gs, ctx); err != nil {
		return err
	}
	var promote func() error
	if sameCloneDir {
		promote = func() error {
			if err := promoteStagedClone(staging, finalDir); err != nil {
				return fmt.Errorf("git source %s: promoting staged clone: %w", config.Name, err)
			}
			gs.relocate(finalDir)
			return nil
		}
	}

	if err := k.swapGitSource(ctx, oldURL, oldSubpath, gs, promote); err != nil {
		return err
	}
	startGitSourceSync(gs, ctx)
	k.logger.Info("git source replaced",
		"old_url", oldURL, "old_subpath", oldSubpath,
		"url", config.URL, "subpath", config.Subpath, "branch", gs.Config().Branch)
	return nil
}

// gitSourceStagingDir returns a fresh, empty sibling of finalDir for a
// replacement clone to land in. git clone accepts an existing empty directory.
func gitSourceStagingDir(finalDir string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(finalDir), 0o755); err != nil {
		return "", err
	}
	return os.MkdirTemp(filepath.Dir(finalDir), filepath.Base(finalDir)+".staging-")
}

// promoteStagedClone moves the indexed staging clone into finalDir. The old
// clone is renamed aside first (an atomic step that never leaves finalDir
// half-removed) and deleted only after the new clone is in place. If the final
// rename fails the old clone is put back so the still-serving source keeps
// its files.
func promoteStagedClone(staging, finalDir string) error {
	trash := finalDir + ".replaced-" + filepath.Base(staging)
	hadOld := true
	if err := os.Rename(finalDir, trash); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("moving old clone aside: %w", err)
		}
		hadOld = false
	}
	if err := os.Rename(staging, finalDir); err != nil {
		if hadOld {
			_ = os.Rename(trash, finalDir)
		}
		return fmt.Errorf("moving staged clone into place: %w", err)
	}
	if hadOld {
		_ = os.RemoveAll(trash)
	}
	return nil
}

// swapGitSource publishes gs under url+subpath in place of the source that
// held that identity, stopping the replaced source's sync loop so it no longer
// pulls its remote or re-indexes its detached store. The identity is matched
// under the lock, so a source disconnected while the replacement clone ran is
// not resurrected: swapGitSource returns ErrGitSourceNotFound and gs is never
// published. promote, when non-nil, runs under the same lock just before gs is
// published; it moves a staged clone into place. The old loop is stopped (and
// has returned) before promote runs, so no `git pull` is writing into the
// clone while it is renamed aside; if promote fails the swap is aborted, the
// old source stays published and its sync loop is restarted on ctx.
func (k *KnowledgeAPI) swapGitSource(ctx context.Context, url, subpath string, gs *GitSource, promote func() error) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	for i, cur := range k.gitSources {
		if cur.Config().URL != url || cur.Config().Subpath != subpath {
			continue
		}
		cur.StopSyncLoop()
		if promote != nil {
			if err := promote(); err != nil {
				startGitSourceSync(cur, ctx)
				return err
			}
		}
		k.gitSources[i] = gs
		return nil
	}
	return fmt.Errorf("%w: %s (subpath: %s)", ErrGitSourceNotFound, url, subpath)
}

// GitSources returns info about all connected git sources.
func (k *KnowledgeAPI) GitSources() []GitSourceInfo {
	k.mu.RLock()
	defer k.mu.RUnlock()
	infos := make([]GitSourceInfo, len(k.gitSources))
	for i, gs := range k.gitSources {
		infos[i] = gs.Info()
	}
	return infos
}

// ImportDocument fetches/reads an external document, extracts facts into the
// vault, and registers graph relationships.
func (k *KnowledgeAPI) ImportDocument(ctx context.Context, config DocSourceConfig) (*DocMetadata, error) {
	k.mu.Lock()
	for _, ds := range k.docSources {
		if ds.slug == slugify(config.Name) {
			k.mu.Unlock()
			return nil, fmt.Errorf("document %q already imported", config.Name)
		}
	}
	k.mu.Unlock()

	vaultDir := k.docVaultDir()
	ds := NewDocumentSource(config, knowledgeBaseDir, vaultDir, k.graphStore, k.logger, k.context7APIKey)
	meta, err := ds.Import(ctx)
	if err != nil {
		return nil, err
	}

	k.mu.Lock()
	k.docSources = append(k.docSources, ds)
	k.mu.Unlock()

	k.triggerVaultReindex(vaultDir)
	return meta, nil
}

// DocumentSlug returns the slug a document named name is stored under, the
// same key GetDocument and DeleteDocument take.
func DocumentSlug(name string) string { return slugify(name) }

// EnsureDocument imports config unless a document with the same slug is
// already loaded (typically reloaded from its on-disk metadata at startup).
// imported reports whether a fresh import ran. It is the boot path for
// knowledge.documents: a configured document whose on-disk state was lost is
// re-imported instead of silently disappearing (#18058).
func (k *KnowledgeAPI) EnsureDocument(ctx context.Context, config DocSourceConfig) (meta *DocMetadata, imported bool, err error) {
	if existing, getErr := k.GetDocument(DocumentSlug(config.Name)); getErr == nil {
		return existing, false, nil
	}
	meta, err = k.ImportDocument(ctx, config)
	if err != nil {
		return nil, false, err
	}
	return meta, true, nil
}

// ListDocuments returns metadata for all imported documents.
func (k *KnowledgeAPI) ListDocuments() []DocMetadata {
	k.mu.RLock()
	defer k.mu.RUnlock()

	metas := make([]DocMetadata, len(k.docSources))
	for i, ds := range k.docSources {
		metas[i] = ds.Metadata()
	}
	return metas
}

// GetDocument returns metadata for a specific imported document.
func (k *KnowledgeAPI) GetDocument(slug string) (*DocMetadata, error) {
	k.mu.RLock()
	defer k.mu.RUnlock()

	for _, ds := range k.docSources {
		if ds.slug == slug {
			meta := ds.Metadata()
			return &meta, nil
		}
	}
	return nil, fmt.Errorf("document %q not found", slug)
}

// DeleteDocument removes an imported document and its extracted facts.
func (k *KnowledgeAPI) DeleteDocument(slug string) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	for i, ds := range k.docSources {
		if ds.slug == slug {
			if err := ds.Delete(); err != nil {
				return err
			}
			k.docSources = append(k.docSources[:i], k.docSources[i+1:]...)
			k.triggerVaultReindex(k.docVaultDir())
			return nil
		}
	}
	return fmt.Errorf("document %q not found", slug)
}

// ReimportDocument re-fetches a document and replaces its extracted facts.
func (k *KnowledgeAPI) ReimportDocument(ctx context.Context, slug string) (*DocMetadata, error) {
	k.mu.RLock()
	var target *DocumentSource
	for _, ds := range k.docSources {
		if ds.slug == slug {
			target = ds
			break
		}
	}
	k.mu.RUnlock()

	if target == nil {
		return nil, fmt.Errorf("document %q not found", slug)
	}

	meta, err := target.Reimport(ctx)
	if err != nil {
		return nil, err
	}

	k.triggerVaultReindex(k.docVaultDir())
	return meta, nil
}

// SearchContext7Libraries searches Context7 for libraries matching the query.
func (k *KnowledgeAPI) SearchContext7Libraries(ctx context.Context, query string) ([]Context7SearchResult, error) {
	return SearchContext7(ctx, query, k.context7APIKey)
}

// reloadDocuments scans the documents directory for previously imported
// documents and restores them into memory from their metadata.json files.
func (k *KnowledgeAPI) reloadDocuments() {
	docsDir := filepath.Join(knowledgeBaseDir, docStorageDir)
	entries, err := os.ReadDir(docsDir)
	if err != nil {
		return
	}

	vaultDir := k.docVaultDir()
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(docsDir, entry.Name())
		ds, err := LoadDocumentSource(dir, vaultDir, k.graphStore, k.logger, k.context7APIKey)
		if err != nil {
			k.logger.Warn("failed to reload document", "dir", entry.Name(), "error", err)
			continue
		}
		k.docSources = append(k.docSources, ds)
		k.logger.Info("reloaded document from disk", "slug", ds.slug, "facts", ds.metadata.FactCount)
	}
}

// autoImportContext7 imports any Context7 libraries from config that aren't
// already present as document sources. Runs at startup after reloadDocuments.
func (k *KnowledgeAPI) autoImportContext7() {
	if k.context7APIKey == "" {
		return
	}
	for _, item := range k.config.Context7.AutoImport {
		if item.ID == "" {
			continue
		}
		name := strings.TrimLeft(item.ID, "/")
		name = strings.ReplaceAll(name, "/", "-")
		slug := slugify(name)

		alreadyImported := false
		k.mu.RLock()
		for _, ds := range k.docSources {
			if ds.slug == slug {
				alreadyImported = true
				break
			}
		}
		k.mu.RUnlock()

		if alreadyImported {
			k.logger.Info("context7 auto-import: already present", "id", item.ID, "slug", slug)
			continue
		}

		config := DocSourceConfig{
			Name:       name,
			Context7ID: item.ID,
			Layer:      LayerCommunity,
		}
		ctx, cancel := context.WithTimeout(context.Background(), context7Timeout)
		meta, err := k.ImportDocument(ctx, config)
		cancel()
		if err != nil {
			k.logger.Warn("context7 auto-import failed", "id", item.ID, "error", err)
			continue
		}
		k.logger.Info("context7 auto-imported", "id", item.ID, "facts", meta.FactCount)
	}
}

// CleanupOrphanedDocFacts scans vault directories for doc-import fact files
// that are not claimed by any active document source and removes them.
func (k *KnowledgeAPI) CleanupOrphanedDocFacts() (int, error) {
	k.mu.RLock()
	owned := make(map[string]bool)
	for _, ds := range k.docSources {
		for _, slug := range ds.metadata.FactSlugs {
			owned[slug] = true
		}
	}
	k.mu.RUnlock()

	vaultDir := k.docVaultDir()
	entries, err := os.ReadDir(vaultDir)
	if err != nil {
		return 0, fmt.Errorf("reading vault dir: %w", err)
	}

	const docFactPrefix = "doc-"
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		slug := strings.TrimSuffix(name, ".md")
		if slug == name {
			continue
		}
		if !strings.HasPrefix(slug, docFactPrefix) {
			continue
		}
		if owned[slug] {
			continue
		}
		path := filepath.Join(vaultDir, name)
		if err := os.Remove(path); err != nil {
			k.logger.Warn("failed to remove orphaned doc fact", "path", path, "error", err)
			continue
		}
		removed++
	}

	if removed > 0 {
		k.triggerVaultReindex(vaultDir)
		k.logger.Info("cleaned up orphaned doc facts", "removed", removed)
	}
	return removed, nil
}

func (k *KnowledgeAPI) docVaultDir() string {
	for _, v := range k.vaults {
		if v.rootDir != "" {
			return v.rootDir
		}
	}
	return filepath.Join(knowledgeBaseDir, "documents-vault")
}

// ObsidianSyncRequest is the payload from the Obsidian Post Webhook plugin.
// The plugin flattens frontmatter into the top level alongside content/filename.
type ObsidianSyncRequest struct {
	Filename    string                 `json:"filename"`
	Filepath    string                 `json:"filepath"`
	Content     string                 `json:"content"`
	Frontmatter map[string]interface{} `json:"frontmatter"`
	Timestamp   json.Number            `json:"timestamp,omitempty"`
	CreatedAt   json.Number            `json:"createdAt,omitempty"`
	ModifiedAt  json.Number            `json:"modifiedAt,omitempty"`
	Overflow    map[string]interface{} `json:"-"`
}

// UnmarshalJSON captures the flat frontmatter fields the plugin sends at top level.
func (r *ObsidianSyncRequest) UnmarshalJSON(data []byte) error {
	type plain ObsidianSyncRequest
	if err := json.Unmarshal(data, (*plain)(r)); err != nil {
		return err
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	known := map[string]bool{
		"filename": true, "filepath": true, "content": true,
		"frontmatter": true, "timestamp": true, "createdAt": true,
		"modifiedAt": true, "attachments": true, "renderedHtml": true,
		"path": true, "vault": true, "modified": true,
	}
	if r.Frontmatter == nil {
		r.Frontmatter = make(map[string]interface{})
	}
	for k, v := range raw {
		if !known[k] {
			r.Frontmatter[k] = v
		}
	}
	if v, ok := raw["vault"]; ok {
		if s, ok := v.(string); ok {
			r.Overflow = map[string]interface{}{"vault": s}
		}
	}
	if v, ok := raw["path"]; ok {
		if s, ok := v.(string); ok && r.Filepath == "" {
			r.Filepath = s
		}
	}
	return nil
}

// Vault returns the vault name from either the explicit vault field or overflow.
func (r *ObsidianSyncRequest) Vault() string {
	if r.Overflow != nil {
		if v, ok := r.Overflow["vault"]; ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}

// ObsidianSyncResult describes the outcome of an Obsidian sync operation.
type ObsidianSyncResult struct {
	Slug   string `json:"slug"`
	Action string `json:"action"` // "created" or "updated"
	Fact   Fact   `json:"fact"`
}

// defaultObsidianConfidence is used when frontmatter omits a confidence value.
const defaultObsidianConfidence = 0.7

// ObsidianSync accepts a Post Webhook payload and upserts it as a knowledge fact.
func (k *KnowledgeAPI) ObsidianSync(ctx context.Context, req ObsidianSyncRequest) (*ObsidianSyncResult, error) {
	slug := strings.TrimSuffix(req.Filename, ".md")
	slug = strings.TrimSuffix(slug, ".markdown")
	slug = strings.ReplaceAll(slug, "\\", "/")
	if strings.Contains(slug, "..") {
		return nil, fmt.Errorf("filename must not contain path traversal sequences")
	}

	// Extract metadata from frontmatter with defaults
	title := extractFrontmatterString(req.Frontmatter, "title", "")
	if title == "" {
		title = extractTitleFromContent(req.Content, slug)
	}

	tags := extractFrontmatterStringSlice(req.Frontmatter, "tags")
	factType := extractFrontmatterString(req.Frontmatter, "type", "pattern")
	layer := extractFrontmatterString(req.Frontmatter, "layer", "project")
	layer = filepath.Base(layer)
	if layer == "" || layer == "." || layer == ".." {
		layer = "project"
	}
	confidence := extractFrontmatterFloat(req.Frontmatter, "confidence", defaultObsidianConfidence)

	layerType := LayerType(layer)
	client := k.clientForLayer(layerType)

	var action string
	if client != nil {
		_, readErr := client.ReadPage(ctx, slug)
		action = "created"

		if readErr == nil {
			action = "updated"
			update := pageUpdateRequest{
				Title:      title,
				Body:       req.Content,
				Type:       factType,
				Confidence: confidence,
				Tags:       tags,
			}
			if err := client.UpdatePage(ctx, slug, update); err != nil {
				return nil, fmt.Errorf("updating fact %s: %w", slug, err)
			}
		} else {
			fact := ExtractedFact{
				Title:      title,
				Body:       req.Content,
				Type:       FactType(factType),
				Confidence: confidence,
				Tags:       tags,
				SourcePR:   "obsidian:" + req.Vault(),
				SourceDate: time.Now(),
			}
			if err := client.IngestFacts(ctx, []ExtractedFact{fact}); err != nil {
				return nil, fmt.Errorf("creating fact %s: %w", slug, err)
			}
		}
	} else {
		action = k.obsidianSyncToFile(slug, title, factType, layer, confidence, tags, req)
	}

	resultFact := Fact{
		Slug:       slug,
		Title:      title,
		Type:       FactType(factType),
		Body:       req.Content,
		Confidence: confidence,
		Tags:       tags,
		Layer:      layerType,
	}

	k.logger.Info("obsidian sync", "slug", slug, "action", action, "vault", req.Vault(), "layer", layer)

	return &ObsidianSyncResult{
		Slug:   slug,
		Action: action,
		Fact:   resultFact,
	}, nil
}

func (k *KnowledgeAPI) obsidianSyncToFile(slug, title, factType, layer string, confidence float64, tags []string, req ObsidianSyncRequest) string {
	dir := filepath.Join(knowledgeBaseDir, layer)
	_ = os.MkdirAll(dir, 0o755)

	filename := slug + ".md"
	filename = strings.ReplaceAll(filename, "/", "_")
	path := filepath.Join(dir, filename)

	var buf strings.Builder
	buf.WriteString("---\n")
	fmt.Fprintf(&buf, "title: %s\n", sanitizeFrontmatterValue(title))
	fmt.Fprintf(&buf, "type: %s\n", sanitizeFrontmatterValue(factType))
	fmt.Fprintf(&buf, "layer: %s\n", sanitizeFrontmatterValue(layer))
	fmt.Fprintf(&buf, "confidence: %.2f\n", confidence)
	if len(tags) > 0 {
		fmt.Fprintf(&buf, "tags: [%s]\n", sanitizeFrontmatterList(tags))
	}
	fmt.Fprintf(&buf, "source: obsidian:%s\n", sanitizeFrontmatterValue(req.Vault()))
	fmt.Fprintf(&buf, "synced: %s\n", time.Now().UTC().Format(time.RFC3339))
	buf.WriteString("---\n\n")
	buf.WriteString(req.Content)

	_, err := os.Stat(path)
	action := "created"
	if err == nil {
		action = "updated"
	}

	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(buf.String()), 0o644); err != nil {
		k.logger.Warn("obsidian file sync failed", "path", path, "error", err)
	} else if err := os.Rename(tmpPath, path); err != nil {
		k.logger.Warn("obsidian file rename failed", "path", path, "error", err)
	}

	k.triggerVaultReindex(dir)
	return action
}

func (k *KnowledgeAPI) triggerVaultReindex(dir string) {
	for _, v := range k.vaults {
		if v.RootDir() == dir {
			v.reindex()
			return
		}
	}
	store, err := NewFileStore(dir, filepath.Base(dir), k.logger)
	if err == nil {
		k.vaults = append(k.vaults, store)
	}
}

// extractTitleFromContent extracts a title from the first # heading in markdown
// content, or falls back to the slug basename.
func extractTitleFromContent(content string, fallbackSlug string) string {
	lines := strings.SplitN(content, "\n", 10)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			return strings.TrimSpace(trimmed[2:])
		}
	}
	// Use the last path component of the slug as fallback
	parts := strings.Split(fallbackSlug, "/")
	return parts[len(parts)-1]
}

// extractFrontmatterString reads a string value from frontmatter, returning
// the default if missing or wrong type.
func extractFrontmatterString(fm map[string]interface{}, key string, defaultVal string) string {
	if fm == nil {
		return defaultVal
	}
	v, ok := fm[key]
	if !ok {
		return defaultVal
	}
	s, ok := v.(string)
	if !ok {
		return defaultVal
	}
	return s
}

// extractFrontmatterStringSlice reads a []string from frontmatter. Accepts
// both []interface{} (JSON arrays) and []string.
func extractFrontmatterStringSlice(fm map[string]interface{}, key string) []string {
	if fm == nil {
		return nil
	}
	v, ok := fm[key]
	if !ok {
		return nil
	}
	switch typed := v.(type) {
	case []interface{}:
		result := make([]string, 0, len(typed))
		for _, item := range typed {
			if s, ok := item.(string); ok {
				result = append(result, s)
			}
		}
		return result
	case []string:
		return typed
	default:
		return nil
	}
}

// extractFrontmatterFloat reads a float64 from frontmatter, returning the
// default if missing or wrong type.
func extractFrontmatterFloat(fm map[string]interface{}, key string, defaultVal float64) float64 {
	if fm == nil {
		return defaultVal
	}
	v, ok := fm[key]
	if !ok {
		return defaultVal
	}
	switch typed := v.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	case json.Number:
		f, err := typed.Float64()
		if err != nil {
			return defaultVal
		}
		return f
	default:
		return defaultVal
	}
}

const wikiSourcePrefix = "wiki:"

func (lc layerClient) wikiSourceLayer() LayerType {
	key := string(lc.layerType) + "\x00" + lc.client.baseURL
	return LayerType(fmt.Sprintf("%ssha256:%x", wikiSourcePrefix, sha256.Sum256([]byte(key))))
}

func (lc layerClient) matchesWikiLayer(layer LayerType) bool {
	if strings.HasPrefix(string(layer), wikiSourcePrefix) {
		return lc.wikiSourceLayer() == layer
	}
	return lc.layerType == layer
}

func (k *KnowledgeAPI) wikiLayers() []layerClient {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.layers
}

func (k *KnowledgeAPI) wikiLayerFor(layer LayerType) layerClient {
	for _, lc := range k.wikiLayers() {
		if lc.matchesWikiLayer(layer) {
			return lc
		}
	}
	return layerClient{}
}

func (k *KnowledgeAPI) clientForLayer(layer LayerType) *Client {
	return k.wikiLayerFor(layer).client
}

func parseJSONFacts(content string, facts *[]ExtractedFact) error {
	return json.Unmarshal([]byte(content), facts)
}

// CreateIdeationFact validates that the type is an ideation type and ingests
// it into the project KB layer.
func (k *KnowledgeAPI) CreateIdeationFact(ctx context.Context, req CreateFactRequest) error {
	ft := FactType(req.Type)
	if !ft.IsIdeation() {
		return fmt.Errorf("fact type %q is not an ideation type", req.Type)
	}
	if req.Layer == "" {
		req.Layer = string(LayerProject)
	}
	return k.CreateFact(ctx, req)
}

// ListIdeationFacts returns all facts from the project layer whose type is an
// ideation type (idea, vision, constitution, requirement, constraint,
// stakeholder, acceptance).
func (k *KnowledgeAPI) ListIdeationFacts(ctx context.Context) []Fact {
	all := k.LayerFacts(ctx, LayerProject, "")
	var ideation []Fact
	for _, f := range all {
		if f.Type.IsIdeation() {
			ideation = append(ideation, f)
		}
	}
	return ideation
}

// GetConstitution returns the single constitution fact from the project layer,
// or nil if none exists.
func (k *KnowledgeAPI) GetConstitution(ctx context.Context) *Fact {
	all := k.LayerFacts(ctx, LayerProject, string(FactConstitution))
	if len(all) > 0 {
		return &all[0]
	}
	return nil
}

func parseMarkdownFacts(content string) []ExtractedFact {
	var facts []ExtractedFact
	lines := strings.Split(content, "\n")

	var current *ExtractedFact
	var bodyLines []string

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		if strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "## ") {
			if current != nil && current.Title != "" {
				current.Body = strings.TrimSpace(strings.Join(bodyLines, "\n"))
				facts = append(facts, *current)
			}
			title := strings.TrimLeft(trimmed, "# ")
			current = &ExtractedFact{
				Title:      title,
				Type:       FactPattern,
				Confidence: 0.6,
				SourcePR:   "import",
				SourceDate: time.Now(),
			}
			bodyLines = nil
			continue
		}

		if strings.HasPrefix(trimmed, "- **") && strings.Contains(trimmed, "**") {
			if current != nil && current.Title != "" {
				current.Body = strings.TrimSpace(strings.Join(bodyLines, "\n"))
				facts = append(facts, *current)
			}
			title := trimmed[4:]
			if idx := strings.Index(title, "**"); idx > 0 {
				body := strings.TrimSpace(title[idx+2:])
				title = title[:idx]
				current = &ExtractedFact{
					Title:      title,
					Type:       FactPattern,
					Confidence: 0.6,
					SourcePR:   "import",
					SourceDate: time.Now(),
				}
				bodyLines = []string{body}
			}
			continue
		}

		if current != nil && trimmed != "" {
			bodyLines = append(bodyLines, trimmed)
		}
	}

	if current != nil && current.Title != "" {
		current.Body = strings.TrimSpace(strings.Join(bodyLines, "\n"))
		facts = append(facts, *current)
	}

	return facts
}
