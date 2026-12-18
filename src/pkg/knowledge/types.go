package knowledge

import (
	"strings"
	"time"
)

// LayerType identifies the scope and privacy of a knowledge wiki layer.
type LayerType string

const (
	LayerPersonal  LayerType = "personal"
	LayerProject   LayerType = "project"
	LayerOrg       LayerType = "org"
	LayerCommunity LayerType = "community"
)

// Precedence returns the merge priority (lower = higher priority).
// Personal overrides everything; community is the fallback.
func (l LayerType) Precedence() int {
	switch l {
	case LayerPersonal:
		return 1
	case LayerProject:
		return 2
	case LayerOrg:
		return 3
	case LayerCommunity:
		return 4
	default:
		return 99
	}
}

// LayerConfig describes a single wiki layer in hive.yaml.
type LayerConfig struct {
	Type   LayerType `yaml:"type"   json:"type"`
	Path   string    `yaml:"path"   json:"path,omitempty"`
	URL    string    `yaml:"url"    json:"url,omitempty"`
	Shared bool      `yaml:"shared" json:"shared"`
}

// Endpoint returns the HTTP URL for this layer. Local layers use path-based
// access; remote layers use their configured URL.
func (l LayerConfig) Endpoint() string {
	if l.URL != "" {
		return l.URL
	}
	return ""
}

// DocSourceConfig describes an external document (PDF, URL, text file, or
// Context7 library) to import as knowledge facts.
type DocSourceConfig struct {
	Name       string    `yaml:"name"        json:"name"`
	URL        string    `yaml:"url"         json:"url,omitempty"`
	FilePath   string    `yaml:"file_path"   json:"file_path,omitempty"`
	Context7ID string    `yaml:"context7_id" json:"context7_id,omitempty"`
	Layer      LayerType `yaml:"layer"       json:"layer"`
}

// Context7AutoImport describes a library to auto-import from Context7 at startup.
type Context7AutoImport struct {
	ID    string `yaml:"id"    json:"id"`
	Query string `yaml:"query" json:"query,omitempty"`
}

// Context7Config configures automatic Context7 library documentation imports.
type Context7Config struct {
	AutoImport []Context7AutoImport `yaml:"auto_import" json:"auto_import,omitempty"`
}

// KnowledgeConfig is the top-level knowledge section of hive.yaml.
type KnowledgeConfig struct {
	Enabled         bool                  `yaml:"enabled"          json:"enabled"`
	Engine          string                `yaml:"engine"           json:"engine"`
	Layers          []LayerConfig         `yaml:"layers"           json:"layers"`
	GitSources      []GitSourceConfig     `yaml:"git_sources"      json:"git_sources,omitempty"`
	Documents       []DocSourceConfig     `yaml:"documents"        json:"documents,omitempty"`
	Context7        Context7Config        `yaml:"context7"         json:"context7,omitempty"`
	Curator         CuratorConfig         `yaml:"curator"          json:"curator"`
	Primer          PrimerConfig          `yaml:"primer"           json:"primer"`
	BeadSynthesizer BeadSynthesizerConfig `yaml:"bead_synthesizer" json:"bead_synthesizer"`
}

// BeadSynthesizerConfig controls automatic synthesis of completed beads into wiki facts.
// Enabled defaults to true when knowledge is enabled; set to false to opt out.
type BeadSynthesizerConfig struct {
	Enabled          *bool            `yaml:"enabled,omitempty"    json:"enabled"`
	Schedule         string           `yaml:"schedule"             json:"schedule"`
	MinConfidence    float64          `yaml:"min_confidence"       json:"min_confidence"`
	TargetLayer      string           `yaml:"target_layer"         json:"target_layer"`
	MaxFactsPerCycle int              `yaml:"max_facts_per_cycle"  json:"max_facts_per_cycle"`
	VaultPath        string           `yaml:"vault_path"           json:"vault_path"`
	Org              string           `yaml:"org"                  json:"org"`
	Repos            []string         `yaml:"repos"                json:"repos"`
	RetentionPolicy  *RetentionPolicy `yaml:"retention_policy"     json:"retention_policy,omitempty"`
	// MaxAPICallsPerCycle caps charged PR GETs per cycle; 0 uses the default.
	MaxAPICallsPerCycle int `yaml:"max_api_calls_per_cycle" json:"max_api_calls_per_cycle"`
}

// RetentionPolicy controls intelligent bead lifecycle management.
type RetentionPolicy struct {
	MaxBeads               int  `yaml:"max_beads"                json:"max_beads"`
	ArchiveAfterSynthDays  int  `yaml:"archive_after_synth_days" json:"archive_after_synth_days"`
	HighPriorityRetainDays int  `yaml:"high_priority_retain_days" json:"high_priority_retain_days"`
	PreserveWithDeps       bool `yaml:"preserve_with_deps"       json:"preserve_with_deps"`
}

// IsEnabled returns whether bead synthesis is enabled (defaults to true).
func (b BeadSynthesizerConfig) IsEnabled() bool {
	if b.Enabled == nil {
		return true
	}
	return *b.Enabled
}

// CuratorConfig controls promotion of verified knowledge facts between layers.
type CuratorConfig struct {
	// Enabled gates the scheduled auto-promotion loop and defaults to FALSE
	// when absent — see config.KnowledgeCurator.Enabled for the reasoning.
	// Scheduled promotion writes into a higher layer without human review, so
	// it must be opted into explicitly; a bare `schedule` does not start it.
	Enabled              *bool    `yaml:"enabled,omitempty"       json:"enabled"`
	Schedule             string   `yaml:"schedule"                json:"schedule"`
	ExtractFrom          []string `yaml:"extract_from"            json:"extract_from"`
	AutoPromoteThreshold float64  `yaml:"auto_promote_threshold"  json:"auto_promote_threshold"`
	PromoteFrom          string   `yaml:"promote_from,omitempty"  json:"promote_from,omitempty"`
	PromoteTo            string   `yaml:"promote_to,omitempty"    json:"promote_to,omitempty"`
}

// IsEnabled reports whether scheduled auto-promotion is active. Absent (nil)
// means DISABLED. This is the single guard the promotion scheduler consults;
// removing it turns scheduled, unreviewed layer mutation on fleet-wide.
func (c CuratorConfig) IsEnabled() bool {
	return c.Enabled != nil && *c.Enabled
}

// ExtractedFact is a fact candidate ready to ingest into a knowledge layer.
type ExtractedFact struct {
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	Type       FactType  `json:"type"`
	Confidence float64   `json:"confidence"`
	Tags       []string  `json:"tags"`
	Related    []string  `json:"related,omitempty"`
	SourcePR   string    `json:"source_pr"`
	SourceDate time.Time `json:"source_date"`
	// Sensitive marks a fact that must stay inside the hive; repository
	// publishing skips it (see IsSensitiveFact).
	Sensitive bool `json:"sensitive,omitempty"`
	// State is the lifecycle state recorded when the fact is written to a
	// local vault. Empty writes no `state:` key, which loads as approved.
	State LifecycleState `json:"state,omitempty"`
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func extractTags(comment string) []string {
	lower := strings.ToLower(comment)
	var tags []string
	tagKeywords := map[string]string{
		"typescript": "typescript",
		"react":      "react",
		"go ":        "go",
		"golang":     "go",
		"test":       "testing",
		"ci":         "ci",
		"docker":     "docker",
		"kubernetes": "kubernetes",
		"k8s":        "kubernetes",
		"helm":       "helm",
		"security":   "security",
		"auth":       "auth",
	}
	seen := make(map[string]bool)
	for keyword, tag := range tagKeywords {
		if strings.Contains(lower, keyword) && !seen[tag] {
			tags = append(tags, tag)
			seen[tag] = true
		}
	}
	return tags
}

// PrimerConfig controls how facts are selected and injected into agent kicks.
type PrimerConfig struct {
	MaxFacts      int      `yaml:"max_facts"       json:"max_facts"`
	Priority      []string `yaml:"priority"        json:"priority"`
	MergeStrategy string   `yaml:"merge_strategy"  json:"merge_strategy"`
	// MaxAgeDays is the knowledge-aging threshold (#23961): an approved entry
	// whose provenance (verified_at, a source date, or the page's update time)
	// is older than this many days is no longer injected into a kick as plain
	// fact. It stays in the store, stays searchable, and is rendered marked
	// stale with its date, ranked after fresh entries. Zero takes
	// DefaultPrimerMaxAgeDays; the HIVE_KNOWLEDGE_PRIMER_MAX_AGE_DAYS
	// environment variable overrides both.
	MaxAgeDays int `yaml:"max_age_days" json:"max_age_days,omitempty"`
	// IncludeStates admits non-approved lifecycle states (draft, deprecated,
	// superseded) into primed knowledge. Empty means approved facts only.
	IncludeStates []LifecycleState `yaml:"include_states" json:"include_states,omitempty"`
	// MaxBytes caps the rendered primer text injected into a kick. MaxFacts
	// bounds the count; this bounds the bytes. Facts that do not fit are
	// dropped whole, in priority order, and the render ends with a visible
	// "omitted" marker. Zero means DefaultPrimerMaxBytes.
	MaxBytes int `yaml:"max_bytes" json:"max_bytes,omitempty"`
	// MMRLambda is λ in the maximal-marginal-relevance selection that picks
	// the primed facts (#22340): 1 is pure relevance, 0 is pure diversity.
	// Values outside (0, 1] fall back to DefaultPrimerMMRLambda.
	MMRLambda float64 `yaml:"mmr_lambda" json:"mmr_lambda,omitempty"`
}

// FactType categorizes knowledge entries.
type FactType string

const (
	// Operational fact types (L2+ — post-project)
	FactPattern     FactType = "pattern"
	FactGotcha      FactType = "gotcha"
	FactDecision    FactType = "decision"
	FactRegression  FactType = "regression"
	FactTestScaff   FactType = "test_scaffold"
	FactIntegration FactType = "integration"
	FactCoverage    FactType = "coverage_rule"
	FactReference   FactType = "reference"
	FactConventions FactType = "conventions"

	// Ideation fact types (L1 — project inception)
	FactIdea         FactType = "idea"
	FactVision       FactType = "vision"
	FactConstitution FactType = "constitution"
	FactRequirement  FactType = "requirement"
	FactConstraint   FactType = "constraint"
	FactStakeholder  FactType = "stakeholder"
	FactAcceptance   FactType = "acceptance"
)

// FactPhase groups fact types by lifecycle stage.
type FactPhase string

const (
	PhaseIdeation    FactPhase = "ideation"
	PhaseDevelopment FactPhase = "development"
	PhaseOperational FactPhase = "operational"
)

// Phase returns the lifecycle phase of a fact type.
func (ft FactType) Phase() FactPhase {
	switch ft {
	case FactIdea, FactVision, FactConstitution, FactRequirement,
		FactConstraint, FactStakeholder, FactAcceptance:
		return PhaseIdeation
	default:
		return PhaseOperational
	}
}

// IsIdeation returns true for fact types produced during L1 inception.
func (ft FactType) IsIdeation() bool {
	return ft.Phase() == PhaseIdeation
}

// Fact is a single knowledge entry returned by the wiki.
type Fact struct {
	Slug       string   `json:"slug"`
	Title      string   `json:"title"`
	Type       FactType `json:"type"`
	Body       string   `json:"body"`
	Confidence float64  `json:"confidence"`
	// ConfidenceScored is false when confidence is only a legacy/default value
	// and should be shown as unscored rather than as a precise percentage.
	ConfidenceScored bool      `json:"confidence_scored"`
	ConfidenceReason string    `json:"confidence_reason,omitempty"`
	Status           string    `json:"status"`
	Tags             []string  `json:"tags"`
	Layer            LayerType `json:"layer"`
	// SourceLayer identifies the concrete source when Layer describes scope.
	SourceLayer LayerType `json:"source_layer,omitempty"`
	Sources     []Source  `json:"sources,omitempty"`
	Related     []string  `json:"related,omitempty"`
	// Author is the entry's `author:` (or `owner:`) frontmatter: the agent or
	// person who wrote it. The kick primer uses it to let a draft reach the
	// agent that owns it (#17076); empty for sources that record no author.
	Author     string    `json:"author,omitempty"`
	UsageCount int       `json:"usage_count"`
	LastUsed   time.Time `json:"last_used,omitempty"`

	// State is the lifecycle state (draft, approved, deprecated, superseded).
	// Empty means the fact predates lifecycle states; see EffectiveState.
	State LifecycleState `json:"state,omitempty"`

	// Supersedes links to the fact this one replaced — either during L1→L2
	// evolution (e.g., acceptance → test_scaffold) or an explicit
	// supersession. SupersededBy is the reverse link on the replaced fact.
	Supersedes   string    `json:"supersedes,omitempty"`
	SupersededBy string    `json:"superseded_by,omitempty"`
	Phase        FactPhase `json:"phase,omitempty"`

	// Scope says where the fact applies (the entry's `scope:` block,
	// #17045). Nil means everywhere; see FactScope.Admits.
	Scope *FactScope `json:"scope,omitempty"`

	// Updated, BodySize and Origin feed the table of contents (#11103). They
	// are populated by file-backed stores only and never serialized, so
	// existing fact payloads are unchanged.
	Updated  time.Time `json:"-"`
	BodySize int       `json:"-"`
	Origin   string    `json:"-"`

	// VerifiedAt is the entry's verifiable provenance timestamp (#23961): the
	// `verified_at:` frontmatter value, or the legacy `synthesized:` /
	// `imported:` / `synced:` date the freshness scoring already reads. It is
	// the same clock confidenceTime scores, exposed so the primer's aging gate
	// and the dashboard can age entries without a second time source. Zero
	// means the entry records no provenance date.
	VerifiedAt time.Time `json:"verified_at,omitempty"`
	// Stale marks an entry the primer's aging gate found older than the
	// configured threshold (#23961). It is set on the facts a kick carries so
	// the render can mark them, and never persisted.
	Stale bool `json:"stale,omitempty"`
	// Retires lists entry ids this entry retires from kick injection (#23961):
	// a registry page in a repository knowledge folder names documented-stale
	// entries that live in non-writable layers, and the primer withholds
	// whatever it lists, whatever their age or state. The retired entries stay
	// in the store and searchable.
	Retires []string `json:"retires,omitempty"`
}

// FreshnessTime is when the entry was last verified or proven: the frontmatter
// provenance date, else the first recorded source date, else the page's update
// time (file mtime or, for git sources, the last commit that touched the
// page). The precedence mirrors confidenceTime in confidence.go, so the aging
// gate ages on the same signal the search layer scores. Zero means unknown,
// and an entry with unknown freshness is never aged out.
func (f Fact) FreshnessTime() time.Time {
	if !f.VerifiedAt.IsZero() {
		return f.VerifiedAt
	}
	for _, s := range f.Sources {
		if !s.Date.IsZero() {
			return s.Date
		}
	}
	return f.Updated
}

// Source tracks where a fact was extracted from.
type Source struct {
	PR      string    `json:"pr,omitempty"`
	Comment string    `json:"comment,omitempty"`
	Author  string    `json:"author,omitempty"`
	Date    time.Time `json:"date"`
	DocURL  string    `json:"doc_url,omitempty"`
	DocSlug string    `json:"doc_slug,omitempty"`
	Ref     string    `json:"ref,omitempty"`
}

// PrimedKnowledge is the result of priming — ready to inject into an agent kick.
type PrimedKnowledge struct {
	Facts     []Fact   `json:"facts"`
	Hints     []string `json:"hints,omitempty"`
	QueryTime int64    `json:"query_time_ms"`
	// MaxBytes bounds the rendered prompt text (PrimerConfig.MaxBytes). Zero
	// means DefaultPrimerMaxBytes.
	MaxBytes int `json:"-"`
	// rendered is the slugs Render kept, in render order, for the mid-task
	// advisor's "never repeat what the kick carried" rule (#17052).
	rendered []string
	// ScopedOut counts relevant facts the kick context excluded because their
	// scope (paths, labels, lanes) did not match (#17045).
	ScopedOut int `json:"-"`
	// Collapsed counts near-duplicate facts the primer folded into a
	// higher-ranked representative before spending the budget (#22340). Render
	// reports it in the omission marker.
	Collapsed int `json:"collapsed,omitempty"`
	// Stale counts facts the aging gate marked older than the configured
	// threshold (#23961). They are still carried, marked stale with their
	// provenance date and ranked after every fresh fact, so the max_facts cap
	// spends its budget on fresh knowledge first.
	Stale int `json:"stale,omitempty"`
	// Retired counts facts withheld from the kick because a registry page in
	// a knowledge folder lists their id under `retires:` (#23961). Retired
	// entries stay in the store and searchable; they just never prime a kick.
	Retired int `json:"retired,omitempty"`
}

// RenderedSlugs returns the slugs of the facts the last Render kept — the
// entries the kick actually carried, excluding those the byte cap dropped.
func (pk *PrimedKnowledge) RenderedSlugs() []string {
	return append([]string(nil), pk.rendered...)
}

// FormatForPrompt renders primed facts as markdown for injection into an agent's
// kick prompt. This runs once during kick preparation; the agent never queries
// the wiki directly. The output is bounded by pk.MaxBytes (DefaultPrimerMaxBytes
// when zero); see Render for the truncation contract.
func (pk *PrimedKnowledge) FormatForPrompt() string {
	out, _ := pk.Render()
	return out
}

func factDocURL(f Fact) string {
	for _, s := range f.Sources {
		if s.DocURL != "" {
			return s.DocURL
		}
	}
	return ""
}

// InceptionMode distinguishes greenfield (new project) from brownfield (existing repo).
type InceptionMode string

const (
	InceptionGreenfield InceptionMode = "greenfield"
	InceptionBrownfield InceptionMode = "brownfield"
)

// InceptionPhase tracks progression through the inception workflow.
type InceptionPhase string

const (
	PhaseCapture   InceptionPhase = "capture"
	PhaseClarify   InceptionPhase = "clarify"
	PhaseStructure InceptionPhase = "structure"
	PhaseScaffold  InceptionPhase = "scaffold"
	PhaseComplete  InceptionPhase = "complete"
)

// Question is a clarification question generated by the guide agent during inception.
type Question struct {
	ID       string `json:"id"`
	Text     string `json:"text"`
	Default  string `json:"default,omitempty"`
	Category string `json:"category"` // "language", "users", "features", "constraints", "testing"
}

// InceptionState tracks the progress of a Level 1 ideation workflow.
type InceptionState struct {
	Phase             InceptionPhase       `json:"phase"`
	Mode              InceptionMode        `json:"mode"`
	IdeaText          string               `json:"idea_text"`
	IdeaSlug          string               `json:"idea_slug"`
	RepoURL           string               `json:"repo_url,omitempty"`
	Questions         []Question           `json:"questions"`
	Answers           map[string]string    `json:"answers"`
	FactSlugs         []string             `json:"fact_slugs"`
	Transcripts       []TranscriptDocument `json:"transcripts,omitempty"`
	StartedAt         time.Time            `json:"started_at"`
	PhaseChangedAt    *time.Time           `json:"phase_changed_at,omitempty"`
	WikiName          string               `json:"wiki_name,omitempty"`
	AutoFactCount     int                  `json:"auto_fact_count,omitempty"`
	AutoQuestionCount int                  `json:"auto_question_count,omitempty"`
	// KickError is set when the background brainstorm kick failed after the
	// run started, so the run cannot progress until it is reset.
	KickError string `json:"kick_error,omitempty"`
	// AdmittedRunKey is the Spektacular run admitted when the inception was
	// approved, if any.
	AdmittedRunKey string `json:"admitted_run_key,omitempty"`
}

// TranscriptDocument tracks a scrubbed raw transcript stored in the inception wiki vault.
type TranscriptDocument struct {
	Path  string `json:"path"`
	Lines int    `json:"lines"`
}

// ScaffoldFile is a single generated file in the scaffold output.
type ScaffoldFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Purpose string `json:"purpose"` // "readme", "claude_md", "test_stub", "ci", "contributing"
	IsNew   bool   `json:"is_new"`  // false for brownfield amendments to existing files
}

// ScaffoldResult holds all generated files from inception.
type ScaffoldResult struct {
	Files []ScaffoldFile `json:"files"`
}

// EvolutionRule maps an ideation fact type to its operational successor.
type EvolutionRule struct {
	From    FactType
	To      FactType
	Trigger string // human-readable description of what triggers evolution
}

// EvolutionRules defines how ideation facts evolve into operational facts at L2+.
var EvolutionRules = []EvolutionRule{
	{FactAcceptance, FactTestScaff, "test stubs filled with real assertions"},
	{FactConstraint, FactGotcha, "constraint validated by a real failure"},
	{FactConstitution, FactDecision, "principles become project decisions with provenance"},
}

func formatConfidence(c float64) string {
	pct := int(c * 100)
	switch {
	case pct >= 90:
		return "high"
	case pct >= 70:
		return "medium"
	default:
		return "low"
	}
}
