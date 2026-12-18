package knowledge

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const accessCountsFile = "access_counts.json"

const (
	maxFileSizeBytes     = 512 * 1024 // skip files larger than 512KB
	indexRefreshInterval = 30 * time.Second
)

// FileStore reads markdown files from a local directory (e.g. an Obsidian vault)
// and exposes them as knowledge facts. It supports search, read, list, and stats
// operations compatible with the wiki Client interface.
//
// Search uses Fisher-Rao geodesic distance on diagonal Gaussian embeddings for
// ranking, graduated by per-fact access count. Cold facts fall back to cosine
// similarity; established facts get the richer geometric distance.
type FileStore struct {
	rootDir       string
	name          string
	mu            sync.RWMutex
	pages         map[string]filePage
	derivedPages  map[string]filePage
	lastIndexed   time.Time
	logger        *slog.Logger
	prevPageCount int
	embedCache    *EmbeddingCache
	accessCounts  map[string]int

	// commitTimes, when set, supplies each page's freshness time (keyed by
	// slash-separated path relative to rootDir) in place of the file mtime.
	// A git source sets it; a nil map or missing entry means unknown.
	commitTimes func() map[string]time.Time

	// retired is the store's retirement index (#23961): the union of every
	// page's `retires:` list, rebuilt on reindex. The primer withholds these
	// ids from kicks; the entries themselves stay in pages, searchable.
	retired map[string]bool
}

type filePage struct {
	Slug       string
	Title      string
	Type       FactType
	Body       string
	Tags       []string
	Related    []string
	Confidence float64
	Layer      LayerType
	Status     string
	Source     string
	SourceURL  string
	SourceDate time.Time
	Path       string
	ModTime    time.Time
	Embedding  []float64
	Scope      *FactScope

	// Lifecycle frontmatter (#11102); see resolveLifecycleState for defaults.
	State        LifecycleState
	Supersedes   string
	SupersededBy string
	Author       string

	// Retires lists entry ids this page retires from kick injection (#23961);
	// reindex folds every page's list into the store's retirement index.
	Retires []string
}

// NewFileStore creates a store that indexes markdown files under rootDir.
func NewFileStore(rootDir string, name string, logger *slog.Logger) (*FileStore, error) {
	return newFileStore(rootDir, name, logger, nil)
}

// newFileStore is NewFileStore with an optional per-file commit-time source.
func newFileStore(rootDir string, name string, logger *slog.Logger, commitTimes func() map[string]time.Time) (*FileStore, error) {
	info, err := os.Stat(rootDir)
	if err != nil {
		return nil, fmt.Errorf("vault directory %s: %w", rootDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("vault path %s is not a directory", rootDir)
	}

	embedder := NewEmbeddingCache(NewTFEmbedder(EmbeddingDim))
	s := &FileStore{
		rootDir:      rootDir,
		name:         name,
		pages:        make(map[string]filePage),
		derivedPages: make(map[string]filePage),
		logger:       logger,
		embedCache:   embedder,
		accessCounts: make(map[string]int),
		commitTimes:  commitTimes,
	}

	s.loadAccessCounts()
	s.reindex()
	return s, nil
}

// Name returns the display name of this vault.
func (s *FileStore) Name() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.name
}

// SetName changes the display name of this vault (vanity rename).
// The underlying directory path is unchanged. It takes the store lock because
// a git source's sync loop may be reindexing concurrently.
func (s *FileStore) SetName(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.name = name
}

// RootDir returns the filesystem path.
func (s *FileStore) RootDir() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rootDir
}

// Relocate re-points the store at rootDir after the directory it indexed was
// renamed there. The index stays valid; only the recorded file paths move.
func (s *FileStore) Relocate(rootDir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.rootDir
	s.rootDir = rootDir
	for slug, p := range s.pages {
		rel, err := filepath.Rel(old, p.Path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		p.Path = filepath.Join(rootDir, rel)
		s.pages[slug] = p
	}
}

// WriteFacts persists facts into the vault as markdown files with YAML
// frontmatter, one file per fact. This is the local-write counterpart to the
// remote wiki Client.IngestFacts, and it is how user-imported facts land in a
// vault (issue #3581). It mirrors the bead synthesizer's on-disk format so a
// hand-imported fact and a synthesized one index identically. Files are written
// atomically (temp + rename); the caller triggers a reindex afterward.
func (s *FileStore) WriteFacts(facts []ExtractedFact) error {
	if err := os.MkdirAll(s.rootDir, 0o755); err != nil {
		return fmt.Errorf("creating vault dir: %w", err)
	}
	for _, f := range facts {
		if strings.TrimSpace(f.Title) == "" {
			// A titleless fact has no stable slug/filename; skip rather than
			// clobber a shared "untitled.md".
			continue
		}
		path := s.factPath(f.Title)

		var buf strings.Builder
		buf.WriteString("---\n")
		fmt.Fprintf(&buf, "title: %s\n", sanitizeFrontmatterValue(f.Title))
		if f.Type != "" {
			fmt.Fprintf(&buf, "type: %s\n", sanitizeFrontmatterValue(string(f.Type)))
		}
		if f.Confidence > 0 {
			fmt.Fprintf(&buf, "confidence: %.2f\n", f.Confidence)
		}
		if len(f.Tags) > 0 {
			fmt.Fprintf(&buf, "tags: [%s]\n", sanitizeFrontmatterList(f.Tags))
		}
		if f.State != "" {
			fmt.Fprintf(&buf, "state: %s\n", sanitizeFrontmatterValue(string(f.State)))
		}
		if len(f.Related) > 0 {
			fmt.Fprintf(&buf, "related: [%s]\n", sanitizeFrontmatterList(f.Related))
		}
		fmt.Fprintf(&buf, "imported: %s\n", time.Now().UTC().Format(time.RFC3339))
		// Every written entry carries a verifiable provenance timestamp
		// (#23961): the source's own date when the importer knows one, else
		// the import time. It parses into the same freshness signal the
		// confidence scoring reads, so the aging gate needs no second clock.
		verifiedAt := f.SourceDate
		if verifiedAt.IsZero() {
			verifiedAt = time.Now().UTC()
		}
		fmt.Fprintf(&buf, "verified_at: %s\n", verifiedAt.Format(time.RFC3339))
		buf.WriteString("---\n\n")
		buf.WriteString(f.Body)

		tmpPath := path + ".tmp"
		if err := os.WriteFile(tmpPath, []byte(buf.String()), 0o644); err != nil {
			return fmt.Errorf("writing vault file: %w", err)
		}
		if err := os.Rename(tmpPath, path); err != nil {
			return fmt.Errorf("renaming vault file: %w", err)
		}
	}
	return nil
}

// factPath is the file WriteFacts writes a fact with this title to.
func (s *FileStore) factPath(title string) string {
	return filepath.Join(s.rootDir, strings.ReplaceAll(slugify(title)+".md", "/", "_"))
}

func (s *FileStore) reindex() {
	pages := make(map[string]filePage)
	s.mu.RLock()
	rootDir := s.rootDir
	s.mu.RUnlock()

	// Read commit times before taking s.mu: the history pass runs git.
	var commitTimes map[string]time.Time
	if s.commitTimes != nil {
		commitTimes = s.commitTimes()
	}

	err := filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			// Nested dot folders (.obsidian, .git) are tool state, not
			// facts. The root itself is exempt, so a store or git source
			// pointed at a dot-named folder such as .knowledge/ is
			// indexed (#20128).
			base := filepath.Base(path)
			if path != s.rootDir && strings.HasPrefix(base, ".") {
				return fs.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".md" && ext != ".markdown" {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > maxFileSizeBytes {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}

		rel, _ := filepath.Rel(rootDir, path)
		slug := strings.TrimSuffix(rel, ext)
		slug = strings.ReplaceAll(slug, string(filepath.Separator), "/")

		parsed := parseObsidianFileDetailed(string(data), filepath.Base(slug))

		modTime := info.ModTime()
		if s.commitTimes != nil {
			modTime = commitTimes[filepath.ToSlash(rel)]
		}

		embeddingText := parsed.title + " " + strings.Join(parsed.tags, " ") + " " + parsed.body
		embedding := s.embedCache.Embed(embeddingText)

		page := filePage{
			Slug:       slug,
			Title:      parsed.title,
			Type:       parsed.factType,
			Body:       parsed.body,
			Tags:       parsed.tags,
			Related:    parsed.related,
			Confidence: parsed.confidence,
			Layer:      parsed.layer,
			Status:     parsed.status,
			Source:     parsed.source,
			SourceURL:  parsed.sourceURL,
			SourceDate: parsed.sourceDate,
			Path:       path,
			ModTime:    modTime,
			Embedding:  embedding,
		}
		page.State = parsed.state
		page.Supersedes = parsed.supersedes
		page.SupersededBy = parsed.supersededBy
		if !parsed.scope.IsZero() {
			page.Scope = parsed.scope
		}
		page.Author = parsed.author
		page.Retires = parsed.retires
		pages[slug] = page

		return nil
	})

	if err != nil {
		s.logger.Warn("vault reindex error", "dir", rootDir, "error", err)
	}

	s.embedCache.Clear()
	s.mu.Lock()
	prevCount := s.prevPageCount
	name := s.name
	for slug, page := range s.derivedPages {
		pages[slug] = page
	}
	s.pages = pages
	// Fold every page's `retires:` list into the retirement index (#23961).
	// A registry page in a repository knowledge folder is how an operator
	// retires documented-stale entries the state API cannot rewrite.
	retired := make(map[string]bool)
	for _, page := range pages {
		for _, id := range page.Retires {
			retired[id] = true
		}
	}
	s.retired = retired
	s.lastIndexed = time.Now()
	s.prevPageCount = len(pages)
	s.mu.Unlock()

	if len(pages) != prevCount {
		s.logger.Info("vault indexed",
			"name", name,
			"dir", rootDir,
			"pages", len(pages),
			"page_delta", len(pages)-prevCount,
		)
	}

	s.persistAccessCounts()
}

// InjectDerivedRepoConventions adds a cache-derived conventions fact to this
// store. It is used by git-source indexing to surface AGENTS.md/CODEOWNERS
// guidance without reading hive.yaml or calling the forge during MCP requests.
func (s *FileStore) InjectDerivedRepoConventions(repo, body string) {
	repo = strings.TrimSpace(repo)
	body = strings.TrimSpace(body)
	if repo == "" {
		return
	}
	slug := derivedRepoConventionsSlug(repo)
	if body == "" {
		s.mu.Lock()
		delete(s.derivedPages, slug)
		delete(s.pages, slug)
		s.mu.Unlock()
		return
	}
	page := filePage{
		Slug:       slug,
		Title:      "Repository conventions for " + repo,
		Body:       body,
		Tags:       []string{"kind:conventions", "repo:" + strings.ToLower(repo), "source:derived"},
		Confidence: defaultFactConfidence,
		ModTime:    time.Now().UTC(),
		Embedding:  s.embedCache.Embed("Repository conventions " + repo + " " + body),
	}
	s.mu.Lock()
	if s.derivedPages == nil {
		s.derivedPages = make(map[string]filePage)
	}
	s.derivedPages[slug] = page
	if s.pages == nil {
		s.pages = make(map[string]filePage)
	}
	s.pages[slug] = page
	s.mu.Unlock()
}

func derivedRepoConventionsSlug(repo string) string {
	return "derived/repo-conventions/" + strings.ToLower(strings.TrimSpace(repo))
}

func (s *FileStore) refreshIfStale() {
	s.mu.RLock()
	stale := time.Since(s.lastIndexed) > indexRefreshInterval
	s.mu.RUnlock()
	if stale {
		s.reindex()
	}
}

// defaultSigmaInitial is the initial per-dimension standard deviation for
// Gaussian embeddings. Shrinks as more access data accumulates.
const defaultSigmaInitial = 1.0

// Search finds pages matching the query using Fisher-Rao geodesic distance
// on diagonal Gaussian embeddings. Scoring graduates from cosine similarity
// (cold facts) to full Fisher-Rao (frequently accessed facts).
func (s *FileStore) Search(query string, limit int) []Fact {
	s.refreshIfStale()
	s.mu.RLock()
	defer s.mu.RUnlock()

	if limit <= 0 {
		limit = 20
	}

	terms := strings.Fields(strings.ToLower(query))
	if len(terms) == 0 {
		return nil
	}

	queryEmbedding := s.embedCache.Embed(query)
	queryGaussian := NewGaussianFromEmbedding(queryEmbedding, defaultSigmaInitial)

	type scored struct {
		page  filePage
		score float64
	}

	var matches []scored
	for _, p := range s.pages {
		accessCount := s.accessCounts[p.Slug]

		// Sigma narrows with usage — well-accessed facts have tighter distributions.
		sigma := defaultSigmaInitial / (1.0 + 0.1*float64(accessCount))
		factGaussian := GaussianParams{Mean: p.Embedding, Sigma: makeSigmaVec(len(p.Embedding), sigma)}

		score := GraduatedScore(queryGaussian, factGaussian, accessCount)

		// Exact term matches in title/tags get a bonus on top of the geometric score.
		bonus := termMatchBonus(p, terms)
		score = clampScore(score + bonus)

		const minScoreThreshold = 0.05
		if score > minScoreThreshold {
			matches = append(matches, scored{page: p, score: score})
		}
	}

	sort.Slice(matches, func(i, j int) bool {
		return matches[i].score > matches[j].score
	})

	if len(matches) > limit {
		matches = matches[:limit]
	}

	facts := make([]Fact, len(matches))
	for i, m := range matches {
		snippet := m.page.Body
		const maxSnippetRunes = 200
		if runes := []rune(snippet); len(runes) > maxSnippetRunes {
			snippet = string(runes[:maxSnippetRunes]) + "…"
		}
		facts[i] = applyConfidence(Fact{
			Slug:       m.page.Slug,
			Title:      m.page.Title,
			Type:       m.page.Type,
			Body:       snippet,
			Confidence: effectiveConfidence(m.page.Confidence),
			Status:     m.page.Status,
			Tags:       m.page.Tags,
			Related:    m.page.Related,
			Layer:      m.page.effectiveLayer(),
		}, m.page.confidenceInput(s.accessCounts[m.page.Slug]))
		m.page.applyLifecycle(&facts[i])
	}
	return facts
}

// RecordAccess increments the access counter for a fact, which shifts its
// scoring from cosine toward Fisher-Rao over time.
func (s *FileStore) RecordAccess(slug string) {
	s.mu.Lock()
	s.accessCounts[slug]++
	s.mu.Unlock()
}

// AccessCount returns how many times a fact has been accessed.
func (s *FileStore) AccessCount(slug string) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.accessCounts[slug]
}

// termMatchBonus adds a small score bonus for exact keyword matches in
// title and tags, so keyword relevance isn't lost in the geometric score.
func termMatchBonus(p filePage, terms []string) float64 {
	const (
		titleMatchWeight = 0.15
		tagMatchWeight   = 0.10
	)
	titleLower := strings.ToLower(p.Title)
	var bonus float64
	for _, term := range terms {
		if strings.Contains(titleLower, term) {
			bonus += titleMatchWeight
		}
		for _, tag := range p.Tags {
			if strings.Contains(strings.ToLower(tag), term) {
				bonus += tagMatchWeight
			}
		}
	}
	return bonus
}

func makeSigmaVec(dim int, sigma float64) []float64 {
	v := make([]float64, dim)
	for i := range v {
		v[i] = sigma
	}
	return v
}

// ReadPage returns a single page by slug.
func (s *FileStore) ReadPage(slug string) (*Fact, error) {
	s.refreshIfStale()
	s.mu.RLock()
	defer s.mu.RUnlock()

	p, ok := s.pages[slug]
	if !ok {
		return nil, fmt.Errorf("page not found: %s", slug)
	}
	f := applyConfidence(Fact{
		Slug:       p.Slug,
		Title:      p.Title,
		Type:       p.Type,
		Body:       p.Body,
		Confidence: effectiveConfidence(p.Confidence),
		Status:     p.Status,
		Tags:       p.Tags,
		Related:    p.Related,
		Layer:      p.effectiveLayer(),
	}, p.confidenceInput(s.accessCounts[p.Slug]))
	p.applyLifecycle(&f)
	return &f, nil
}

// PathScopedFacts returns the pages whose scope.paths match one of paths,
// whatever their search score (hivecommons/hive#24804). A path-scoped entry
// says where it applies; when a kick touches that file the entry is the most
// relevant one there is, so it must not depend on the file name sharing
// words with the entry. Bodies are snippets, as Search returns them.
func (s *FileStore) PathScopedFacts(paths []string) []Fact {
	if len(paths) == 0 {
		return nil
	}
	s.refreshIfStale()
	s.mu.RLock()
	defer s.mu.RUnlock()

	var facts []Fact
	for _, p := range s.pages {
		if p.Scope == nil || len(p.Scope.Paths) == 0 || !(&FactScope{Paths: p.Scope.Paths}).Admits(KickContext{Paths: paths}) {
			continue
		}
		snippet := p.Body
		const maxSnippetRunes = 200
		if runes := []rune(snippet); len(runes) > maxSnippetRunes {
			snippet = string(runes[:maxSnippetRunes]) + "…"
		}
		f := applyConfidence(Fact{
			Slug:       p.Slug,
			Title:      p.Title,
			Type:       p.Type,
			Body:       snippet,
			Confidence: effectiveConfidence(p.Confidence),
			Status:     p.Status,
			Tags:       p.Tags,
			Related:    p.Related,
			Layer:      p.effectiveLayer(),
		}, p.confidenceInput(s.accessCounts[p.Slug]))
		p.applyLifecycle(&f)
		facts = append(facts, f)
	}
	sort.Slice(facts, func(i, j int) bool { return facts[i].Slug < facts[j].Slug })
	return facts
}

// ListPages returns all pages, optionally filtered by a tag.
func (s *FileStore) ListPages(tagFilter string) []Fact {
	s.refreshIfStale()
	s.mu.RLock()
	defer s.mu.RUnlock()

	facts := make([]Fact, 0, len(s.pages))
	for _, p := range s.pages {
		if tagFilter != "" {
			found := false
			for _, t := range p.Tags {
				if strings.EqualFold(t, tagFilter) {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		snippet := p.Body
		const maxSnippetRunes = 200
		if runes := []rune(snippet); len(runes) > maxSnippetRunes {
			snippet = string(runes[:maxSnippetRunes]) + "…"
		}
		f := applyConfidence(Fact{
			Slug:       p.Slug,
			Title:      p.Title,
			Type:       p.Type,
			Body:       snippet,
			Confidence: effectiveConfidence(p.Confidence),
			Status:     p.Status,
			Tags:       p.Tags,
			Related:    p.Related,
			Layer:      p.effectiveLayer(),
		}, p.confidenceInput(s.accessCounts[p.Slug]))
		p.applyLifecycle(&f)
		facts = append(facts, f)
	}

	sort.Slice(facts, func(i, j int) bool {
		return facts[i].Title < facts[j].Title
	})
	return facts
}

// Stats returns aggregate stats for this vault.
func (s *FileStore) Stats() FileStoreStats {
	s.refreshIfStale()
	s.mu.RLock()
	defer s.mu.RUnlock()

	stats := FileStoreStats{
		TotalPages:  len(s.pages),
		LastIndexed: s.lastIndexed,
		RootDir:     s.rootDir,
		Name:        s.name,
		TagCounts:   make(map[string]int),
	}
	for _, p := range s.pages {
		for _, t := range p.Tags {
			stats.TagCounts[t]++
		}
	}
	return stats
}

// FileStoreStats holds aggregate info about a vault.
type FileStoreStats struct {
	TotalPages  int            `json:"total_pages"`
	LastIndexed time.Time      `json:"last_indexed"`
	RootDir     string         `json:"root_dir"`
	Name        string         `json:"name"`
	TagCounts   map[string]int `json:"tag_counts"`
}

// Reindex forces a full re-scan of the vault directory.
func (s *FileStore) Reindex() {
	s.reindex()
}

// RetiredSlugs returns the ids this store's pages retire from kick injection
// (#23961): the union of every page's `retires:` list, rebuilt on reindex.
// The primer withholds these ids from kicks whatever their age or state; the
// entries themselves stay in the store, searchable.
func (s *FileStore) RetiredSlugs() map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]bool, len(s.retired))
	for id := range s.retired {
		out[id] = true
	}
	return out
}

// AgedCount returns how many pages are older than the given cut-off by the
// freshness signal the confidence scoring uses: the frontmatter provenance
// date (`verified_at:`, `synthesized:`, `imported:`, `synced:`), else the
// page's update time (file mtime or, for a git source, the last commit that
// touched it). Pages with no freshness signal do not count as aged (#23961).
func (s *FileStore) AgedCount(olderThan time.Time) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, p := range s.pages {
		when := p.SourceDate
		if when.IsZero() {
			when = p.ModTime
		}
		if !when.IsZero() && when.Before(olderThan) {
			n++
		}
	}
	return n
}

const defaultFactConfidence = 0.8

type parsedObsidianFile struct {
	title      string
	body       string
	tags       []string
	confidence float64
	related    []string
	factType   FactType
	layer      LayerType
	status     string
	source     string
	sourceURL  string
	sourceDate time.Time
	retires    []string

	state        LifecycleState
	supersedes   string
	supersededBy string
	scope        *FactScope
	author       string
}

var wikilinkRe = regexp.MustCompile(`\[\[([^\]|]+)(?:\|[^\]]+)?\]\]`)

func effectiveConfidence(parsed float64) float64 {
	if parsed < 0 {
		return defaultFactConfidence
	}
	return parsed
}

// parseObsidianFile extracts title, body, tags, confidence, and related slugs
// from an Obsidian-style markdown file. Supports YAML frontmatter and inline
// #tags and [[wikilinks]].
func parseObsidianFile(content string, fallbackTitle string) (title string, body string, tags []string, confidence float64, related []string) {
	parsed := parseObsidianFileDetailed(content, fallbackTitle)
	return parsed.title, parsed.body, parsed.tags, parsed.confidence, parsed.related
}

func parseObsidianFileDetailed(content string, fallbackTitle string) parsedObsidianFile {
	// A file saved with CRLF line endings or a byte order mark parses exactly
	// like its LF twin, body included.
	content = normalizeFactText(content)
	parsed := parsedObsidianFile{title: fallbackTitle, body: content, factType: FactPattern, layer: LayerPersonal}
	const noConfidenceSentinel = -1.0
	parsed.confidence = noConfidenceSentinel

	if strings.HasPrefix(content, "---\n") {
		endIdx := strings.Index(content[4:], "\n---")
		if endIdx > 0 {
			frontmatter := content[4 : 4+endIdx]
			parsed.body = strings.TrimSpace(content[4+endIdx+4:])

			// The parser is line-oriented and trims indentation, so a nested
			// `scope:` block is recognised by state: once "scope:" is seen, the
			// keys paths/labels/lanes belong to it until the next unrelated key.
			inScope := false
			for _, line := range strings.Split(frontmatter, "\n") {
				line = strings.TrimSpace(line)
				if line == "scope:" {
					inScope = true
					if parsed.scope == nil {
						parsed.scope = &FactScope{}
					}
					continue
				}
				if inScope {
					if consumed := parsed.scope.setFromLine(line); consumed {
						continue
					}
					if strings.HasPrefix(line, "- ") || line == "" {
						// Block-list items are not supported inside scope:
						// (documented); skip them rather than let them leak
						// into tags.
						continue
					}
					if strings.Contains(line, ":") {
						inScope = false
					}
				}
				if strings.HasPrefix(line, "title:") {
					parsed.title = strings.TrimSpace(strings.TrimPrefix(line, "title:"))
					parsed.title = strings.Trim(parsed.title, "\"'")
				}
				if strings.HasPrefix(line, "type:") {
					parsed.factType = FactType(strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "type:")), "\"'"))
				}
				if strings.HasPrefix(line, "layer:") {
					parsed.layer = LayerType(strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "layer:")), "\"'"))
				}
				if strings.HasPrefix(line, "status:") {
					parsed.status = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "status:")), "\"'")
				}
				if strings.HasPrefix(line, "state:") {
					parsed.state = LifecycleState(strings.ToLower(strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "state:")), "\"'")))
				}
				if strings.HasPrefix(line, "supersedes:") {
					parsed.supersedes = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "supersedes:")), "\"'")
				}
				if strings.HasPrefix(line, "superseded_by:") {
					parsed.supersededBy = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "superseded_by:")), "\"'")
				}
				if strings.HasPrefix(line, "author:") || strings.HasPrefix(line, "owner:") {
					_, value, _ := strings.Cut(line, ":")
					parsed.author = strings.Trim(strings.TrimSpace(value), "\"'")
				}
				if strings.HasPrefix(line, "source:") {
					parsed.source = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "source:")), "\"'")
				}
				if strings.HasPrefix(line, "source_url:") {
					parsed.sourceURL = strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "source_url:")), "\"'")
				}
				if strings.HasPrefix(line, "synthesized:") || strings.HasPrefix(line, "imported:") || strings.HasPrefix(line, "synced:") || strings.HasPrefix(line, "verified_at:") {
					_, value, _ := strings.Cut(line, ":")
					if ts, err := time.Parse(time.RFC3339, strings.Trim(strings.TrimSpace(value), "\"'")); err == nil {
						parsed.sourceDate = ts
					}
				}
				if strings.HasPrefix(line, "retires:") {
					relVal := strings.TrimSpace(strings.TrimPrefix(line, "retires:"))
					if strings.HasPrefix(relVal, "[") {
						relVal = strings.Trim(relVal, "[]")
						for _, r := range strings.Split(relVal, ",") {
							r = strings.TrimSpace(r)
							r = strings.Trim(r, "\"'")
							if r != "" {
								parsed.retires = append(parsed.retires, r)
							}
						}
					}
				}
				if strings.HasPrefix(line, "confidence:") {
					confStr := strings.TrimSpace(strings.TrimPrefix(line, "confidence:"))
					if v, err := strconv.ParseFloat(confStr, 64); err == nil {
						parsed.confidence = v
					}
				}
				if strings.HasPrefix(line, "related:") {
					relVal := strings.TrimSpace(strings.TrimPrefix(line, "related:"))
					if strings.HasPrefix(relVal, "[") {
						relVal = strings.Trim(relVal, "[]")
						for _, r := range strings.Split(relVal, ",") {
							r = strings.TrimSpace(r)
							r = strings.Trim(r, "\"'")
							if r != "" {
								parsed.related = append(parsed.related, r)
							}
						}
					}
				}
				if strings.HasPrefix(line, "tags:") {
					tagVal := strings.TrimSpace(strings.TrimPrefix(line, "tags:"))
					if strings.HasPrefix(tagVal, "[") {
						tagVal = strings.Trim(tagVal, "[]")
						for _, t := range strings.Split(tagVal, ",") {
							t = strings.TrimSpace(t)
							t = strings.Trim(t, "\"'")
							if t != "" {
								parsed.tags = append(parsed.tags, t)
							}
						}
					}
				}
				if strings.HasPrefix(line, "- ") && len(parsed.tags) > 0 {
					t := strings.TrimSpace(strings.TrimPrefix(line, "- "))
					t = strings.Trim(t, "\"'")
					if t != "" {
						parsed.tags = append(parsed.tags, t)
					}
				}
			}
		}
	}

	if strings.HasPrefix(parsed.body, "# ") {
		nlIdx := strings.Index(parsed.body, "\n")
		if nlIdx > 0 {
			parsed.title = strings.TrimSpace(parsed.body[2:nlIdx])
			parsed.body = strings.TrimSpace(parsed.body[nlIdx+1:])
		}
	}

	// Extract inline Obsidian #tags
	for _, word := range strings.Fields(parsed.body) {
		if strings.HasPrefix(word, "#") && len(word) > 1 && !strings.HasPrefix(word, "##") {
			tag := strings.Trim(word, "#.,;:!?")
			if tag != "" && !containsTag(parsed.tags, tag) {
				parsed.tags = append(parsed.tags, tag)
			}
		}
	}

	// Extract [[wikilinks]] from body as related slugs
	for _, match := range wikilinkRe.FindAllStringSubmatch(parsed.body, -1) {
		slug := strings.TrimSpace(match[1])
		if slug != "" && !containsTag(parsed.related, slug) {
			parsed.related = append(parsed.related, slug)
		}
	}

	return parsed
}

func (p filePage) effectiveLayer() LayerType {
	if p.Layer != "" {
		return p.Layer
	}
	return LayerPersonal
}

// applyLifecycle copies the page's lifecycle and TOC metadata onto f, defaulting
// legacy pages without a recorded state to approved.
func (p filePage) applyLifecycle(f *Fact) {
	f.Scope = p.Scope
	f.Supersedes = p.Supersedes
	f.SupersededBy = p.SupersededBy
	f.Author = p.Author
	f.State = resolveLifecycleState(p.State, p.Status, p.SupersededBy)
	f.Updated = p.ModTime
	f.VerifiedAt = p.SourceDate
	f.Retires = p.Retires
	f.BodySize = len(p.Body)
	f.Origin = p.SourceURL
	if f.Origin == "" {
		f.Origin = p.Source
	}
}

func (p filePage) confidenceInput(accesses int) confidenceInput {
	return confidenceInput{
		Raw:        p.Confidence,
		HasRaw:     p.Confidence >= 0,
		Type:       p.Type,
		Layer:      p.effectiveLayer(),
		Status:     p.Status,
		Tags:       p.Tags,
		Related:    p.Related,
		Source:     p.Source,
		SourceURL:  p.SourceURL,
		SourceDate: p.SourceDate,
		ModTime:    p.ModTime,
		Accesses:   accesses,
	}
}

func containsTag(tags []string, tag string) bool {
	for _, t := range tags {
		if strings.EqualFold(t, tag) {
			return true
		}
	}
	return false
}

// loadAccessCounts reads persisted access counts from disk.
func (s *FileStore) loadAccessCounts() {
	path := filepath.Join(s.rootDir, accessCountsFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}

	var counts map[string]int
	if err := json.Unmarshal(data, &counts); err != nil {
		s.logger.Warn("corrupted access counts file, resetting", "path", path, "error", err)
		return
	}

	s.mu.Lock()
	s.accessCounts = counts
	s.mu.Unlock()
}

// persistAccessCounts writes the current access counts to disk.
func (s *FileStore) persistAccessCounts() {
	s.mu.RLock()
	if len(s.accessCounts) == 0 {
		s.mu.RUnlock()
		return
	}
	data, err := json.Marshal(s.accessCounts)
	s.mu.RUnlock()

	if err != nil {
		s.logger.Warn("failed to marshal access counts", "error", err)
		return
	}

	path := filepath.Join(s.rootDir, accessCountsFile)
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0644); err != nil {
		s.logger.Warn("failed to write access counts", "path", path, "error", err)
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		s.logger.Warn("failed to rename access counts into place", "path", path, "error", err)
	}
}
