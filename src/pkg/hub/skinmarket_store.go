package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/spoke"
)

// RFC #22969 S-33..S-37: the hub-side skin marketplace catalogue.
//
// Layout under hubSkinMarketplaceDir (a skins/ subtree of the workflow
// marketplace root, so both catalogues share one volume and one backup):
//
//	skins/<owner>/<slug>/<version>.hiveskin.json   immutable signed bundles
//	skins/<owner>/<slug>/meta.json                 tier, channels, moderation
//	skins/<owner>/<slug>/stats.json                downloads, installs, applies
//	skins/<owner>/<slug>/votes.json                one vote per account
//	skins/<owner>/<slug>/ratings/<login>.json      one rating per account
//	skins/<owner>/<slug>/reports/<id>.json         moderation reports
//	skins/skins-index.json                         derived, signed index (ETag)
//
// Entries are keyed owner/slug@version and never overwritten: a republish
// with the same key and digest is a no-op, a different digest is a 409.
// Every write takes the store mutex and lands through marketplaceWriteAtomic.

// Marketplace skin tiers, most to least trusted: featured (staff pick),
// curated (maintainer-reviewed), community (validated and auto-screened,
// live at once). built-in skins live in the binary and local skins on one
// spoke, so the hub catalogue never assigns either tier.
const (
	skinTierFeatured  = "featured"
	skinTierCurated   = "curated"
	skinTierCommunity = "community"
)

// Release channels a skin version may travel (RFC #22969 §12).
const (
	skinChannelEdge      = "edge"
	skinChannelCandidate = "candidate"
	skinChannelStable    = "stable"
)

// skinChannelRank orders channels for update decisions: a spoke on "stable"
// may be offered anything in stable or better.
var skinChannelRank = map[string]int{skinChannelStable: 0, skinChannelCandidate: 1, skinChannelEdge: 2}

const (
	// skinReportHideThreshold is the number of reports from distinct accounts
	// that hides a skin pending review (installs keep working with a warning).
	skinReportHideThreshold = 3
	// skinTrendingDays is the trending window.
	skinTrendingDays = 14
	// skinTrendingHalfLifeDays is the exponential age decay divisor.
	skinTrendingHalfLifeDays = 3
	// skinTrendingWeights are the per-event trending weights: vote, new
	// install, download (RFC #22969 §10).
	skinTrendingVoteWeight     = 1.0
	skinTrendingInstallWeight  = 0.5
	skinTrendingDownloadWeight = 0.1
	// skinBayesianPriorWeight is the weight of the prior mean in the
	// Bayesian rating (10 × m + Σ stars) / (10 + n).
	skinBayesianPriorWeight = 10.0
	// skinRatingMax is the highest star count a rating may carry.
	skinRatingMax = 5
	// skinReviewMaxRunes caps the optional review text.
	skinReviewMaxRunes = 280
	// skinStatsDayRetention is how many daily counter buckets stats.json and
	// the index keep (trending window plus slack, so day boundaries never
	// drop data the ranking still needs).
	skinStatsDayRetention = skinTrendingDays + 2
	// skinActiveWindowDays is how recently a hive must have reported using a
	// skin for it to count as an active install.
	skinActiveWindowDays = 30
	// skinSoakHours is how long a version must sit in candidate with no new
	// reports and no apply failures before the promotion job moves it to
	// stable (RFC #22969 §12).
	skinSoakHours = 72
	// skinReportIDLen is the byte length of a report id (hex).
	skinReportIDLen = 16
)

var (
	errSkinNotFound = errors.New("skin marketplace: skin not found")
	errSkinConflict = errors.New("skin marketplace: id@version already published with a different digest")
	errSkinBadKey   = errors.New("skin marketplace: invalid owner, slug or version")
	errSkinReserved = errors.New("skin marketplace: id prefix is reserved")

	skinSlugRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}$`)
	skinVersionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.-]{0,30}$`)
	// skinReservedPrefixes may never be published to the marketplace: hive/
	// is the binary's own namespace, me/ and local/ are spoke-local.
	skinReservedPrefixes = []string{"hive", "me", "local"}
)

// skinIndex is the derived, signed catalogue document.
type skinIndex struct {
	Entries     []skinIndexEntry `json:"entries"`
	GeneratedAt time.Time        `json:"generatedAt"`
	// Signature is the Ed25519 signature over the canonical JSON of this
	// document without the Signature field; spokes verify it before trusting
	// any entry, digest or update the index carries.
	Signature string `json:"signature,omitempty"`
	// PublicKey is the hex Ed25519 public key the signature verifies with.
	PublicKey string `json:"publicKey,omitempty"`
}

// skinIndexEntry is one published skin version.
type skinIndexEntry struct {
	ID          string   `json:"id"`
	Owner       string   `json:"owner"`
	Slug        string   `json:"slug"`
	Version     string   `json:"version"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Author      string   `json:"author,omitempty"`
	License     string   `json:"license,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Surfaces    []string `json:"surfaces,omitempty"`
	Dark        bool     `json:"dark"`
	// FormFactors lists the layout form factors the skin addresses ("" when
	// it only has base layouts).
	FormFactors []string  `json:"formFactors,omitempty"`
	Tier        string    `json:"tier"`
	Channels    []string  `json:"channels"`
	Digest      string    `json:"digest"`
	RemixOf     string    `json:"remixOf,omitempty"`
	Signature   string    `json:"signature"`
	PublishedAt time.Time `json:"publishedAt"`
	PublishedBy string    `json:"publishedBy,omitempty"`
	Yanked      bool      `json:"yanked,omitempty"`
	Hidden      bool      `json:"hidden,omitempty"`
	Downloads   int64     `json:"downloads"`
	Installs    int64     `json:"installs"`
	Active      int64     `json:"active"`
	RatingsSum  int64     `json:"ratingsSum"`
	Ratings     int64     `json:"ratings"`
	Votes       int64     `json:"votes"`
	Reports     int64     `json:"reports"`
	// Days carries the trending window's daily counters (votes, installs,
	// downloads), pruned to skinStatsDayRetention on every write.
	Days map[string]skinDayCounters `json:"days,omitempty"`
}

// Key is owner/slug@version.
func (e skinIndexEntry) Key() string { return e.ID + "@" + e.Version }

// InChannel reports whether the version is published on channel.
func (e skinIndexEntry) InChannel(channel string) bool {
	for _, c := range e.Channels {
		if c == channel {
			return true
		}
	}
	return false
}

// skinDayCounters are one day's trending events.
type skinDayCounters struct {
	Votes     int `json:"votes,omitempty"`
	Installs  int `json:"installs,omitempty"`
	Downloads int `json:"downloads,omitempty"`
}

// skinVersionMeta is one version's mutable marketplace state.
type skinVersionMeta struct {
	Channels    []string  `json:"channels"`
	Digest      string    `json:"digest"`
	Signature   string    `json:"signature,omitempty"`
	Yanked      bool      `json:"yanked,omitempty"`
	Hidden      bool      `json:"hidden,omitempty"`
	PublishedAt time.Time `json:"publishedAt"`
	PublishedBy string    `json:"publishedBy,omitempty"`
	// CandidateSince is when the version entered the candidate channel: the
	// soak clock the promotion job reads.
	CandidateSince time.Time `json:"candidateSince,omitzero"`
}

// skinMeta is the per-skin marketplace state.
type skinMeta struct {
	Tier     string                     `json:"tier"`
	Flags    []string                   `json:"flags,omitempty"`
	Versions map[string]skinVersionMeta `json:"versions"`
}

// skinApplyTally is one version's spoke apply-failure signal.
type skinApplyTally struct {
	Failures      int       `json:"failures"`
	LastFailureAt time.Time `json:"lastFailureAt,omitzero"`
}

// skinStats is the per-skin usage state.
type skinStats struct {
	Downloads int64 `json:"downloads"`
	// Days maps YYYY-MM-DD (UTC) to that day's counters; the download bucket
	// is deduplicated per IP hash via DownloadIPs.
	Days map[string]skinDayCounters `json:"days,omitempty"`
	// DownloadIPs maps day → set of IP hashes that already downloaded.
	DownloadIPs map[string]map[string]bool `json:"downloadIPs,omitempty"`
	// InstallHives maps hive id → last time it reported using this skin.
	InstallHives map[string]time.Time `json:"installHives,omitempty"`
	// Applies maps version → apply-failure tallies from spoke heartbeats.
	Applies map[string]skinApplyTally `json:"applies,omitempty"`
}

// skinRating is one account's rating and optional review.
type skinRating struct {
	Stars  int       `json:"stars"`
	Review string    `json:"review,omitempty"`
	At     time.Time `json:"at"`
}

// skinVotes is the per-skin vote table: login → +1/-1.
type skinVotes struct {
	Votes map[string]int       `json:"votes"`
	At    map[string]time.Time `json:"at,omitempty"`
}

// skinReport is one moderation report.
type skinReport struct {
	ID      string    `json:"id"`
	By      string    `json:"by"`
	Version string    `json:"version,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	At      time.Time `json:"at"`
}

// skinStore is the on-disk skin catalogue.
type skinStore struct {
	root string
	// seedHex is the hub's Ed25519 signing seed; "" disables signing (the
	// index and bundles are then served unsigned and spokes refuse installs).
	seedHex string
	mu      sync.RWMutex
	// idx is the cached index document; nil until first load.
	idx     *skinIndex
	idxRaw  []byte
	idxETag string
}

func newSkinStore(root, seedHex string) *skinStore {
	return &skinStore{root: root, seedHex: strings.TrimSpace(seedHex)}
}

func (st *skinStore) dir(owner, slug string) string { return filepath.Join(st.root, owner, slug) }
func (st *skinStore) indexPath() string             { return filepath.Join(st.root, "skins-index.json") }
func (st *skinStore) bundlePath(owner, slug, version string) string {
	return filepath.Join(st.dir(owner, slug), version+".hiveskin.json")
}
func (st *skinStore) metaPath(owner, slug string) string {
	return filepath.Join(st.dir(owner, slug), "meta.json")
}
func (st *skinStore) statsPath(owner, slug string) string {
	return filepath.Join(st.dir(owner, slug), "stats.json")
}
func (st *skinStore) votesPath(owner, slug string) string {
	return filepath.Join(st.dir(owner, slug), "votes.json")
}
func (st *skinStore) ratingsDir(owner, slug string) string {
	return filepath.Join(st.dir(owner, slug), "ratings")
}
func (st *skinStore) reportsDir(owner, slug string) string {
	return filepath.Join(st.dir(owner, slug), "reports")
}

// skinValidKey reports whether owner/slug@version is well-formed.
func skinValidKey(owner, slug, version string) bool {
	return skinSlugRe.MatchString(owner) && skinSlugRe.MatchString(slug) && skinVersionRe.MatchString(version)
}

// skinReservedPrefix reports whether the id's owner part is reserved.
func skinReservedPrefix(id string) bool {
	owner, _, ok := strings.Cut(id, "/")
	if !ok {
		return true
	}
	for _, p := range skinReservedPrefixes {
		if owner == p {
			return true
		}
	}
	return false
}

// splitSkinID returns the owner and slug of a skin id.
func splitSkinID(id string) (owner, slug string, err error) {
	owner, slug, ok := strings.Cut(strings.TrimSpace(id), "/")
	if !ok || !skinSlugRe.MatchString(owner) || !skinSlugRe.MatchString(slug) {
		return "", "", fmt.Errorf("%w: %q", errSkinBadKey, id)
	}
	return owner, slug, nil
}

// Publish validates and stores a skin bundle. The digest is (re)computed and
// set on the stored copy, so the published bytes always carry it. Same key +
// same digest is idempotent; same key + different digest is errSkinConflict.
// tier is the asserted marketplace tier ("" means community).
func (st *skinStore) Publish(sk *skin.Skin, by string, now time.Time, tier string) (skinIndexEntry, bool, error) {
	if sk == nil {
		return skinIndexEntry{}, false, errSkinNotFound
	}
	if tier == "" {
		tier = skinTierCommunity
	}
	if sk.Metadata.ID == "" || skinReservedPrefix(sk.Metadata.ID) {
		return skinIndexEntry{}, false, fmt.Errorf("%w: %s", errSkinReserved, sk.Metadata.ID)
	}
	digest, err := skin.Digest(sk)
	if err != nil {
		return skinIndexEntry{}, false, err
	}
	sk.Digest = digest
	if err := skin.Validate(sk); err != nil {
		return skinIndexEntry{}, false, err
	}
	owner, slug, err := splitSkinID(sk.Metadata.ID)
	if err != nil {
		return skinIndexEntry{}, false, err
	}
	version := sk.Metadata.Version
	if !skinValidKey(owner, slug, version) {
		return skinIndexEntry{}, false, fmt.Errorf("%w: %s@%s", errSkinBadKey, sk.Metadata.ID, version)
	}
	raw, err := skin.CanonicalBundle(sk)
	if err != nil {
		return skinIndexEntry{}, false, err
	}
	if n := len(raw); n > skin.MaxBundleBytes {
		return skinIndexEntry{}, false, fmt.Errorf("skin marketplace: bundle is %d bytes, limit %d", n, skin.MaxBundleBytes)
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	meta, err := st.loadMetaLocked(owner, slug)
	if err != nil {
		return skinIndexEntry{}, false, err
	}
	if vm, ok := meta.Versions[version]; ok {
		if vm.Digest != digest {
			return skinIndexEntry{}, false, fmt.Errorf("%w: %s@%s", errSkinConflict, sk.Metadata.ID, version)
		}
		entry, err := st.entryForLocked(owner, slug, version)
		if err != nil {
			return skinIndexEntry{}, false, err
		}
		return entry, false, nil
	}
	sig := spoke.SignSkinArtifact(st.seedHex, spoke.SkinSigBundleDomain, raw)
	if sig == "" && st.seedHex != "" {
		return skinIndexEntry{}, false, errors.New("skin marketplace: bundle signing failed")
	}
	if err := marketplaceWriteAtomic(st.bundlePath(owner, slug, version), raw); err != nil {
		return skinIndexEntry{}, false, err
	}
	if meta.Tier == "" {
		meta.Tier = tier
	}
	meta.Versions[version] = skinVersionMeta{
		Channels:    []string{skinChannelEdge},
		Digest:      digest,
		Signature:   sig,
		PublishedAt: now.UTC(),
		PublishedBy: by,
	}
	// Persist the meta BEFORE rebuilding: the index is derived from the
	// per-skin files, so an unsaved meta makes the just-published version
	// invisible to entryForLocked below.
	if err := st.saveMetaLocked(owner, slug, meta); err != nil {
		return skinIndexEntry{}, false, err
	}
	if err := st.saveStatsLocked(owner, slug, &skinStats{}); err != nil {
		return skinIndexEntry{}, false, err
	}
	if err := st.rebuildIndexLocked(now); err != nil {
		return skinIndexEntry{}, false, err
	}
	entry, err := st.entryForLocked(owner, slug, version)
	if err != nil {
		return skinIndexEntry{}, false, err
	}
	return entry, true, nil
}

// Get returns the stored canonical bundle bytes and index entry.
func (st *skinStore) Get(owner, slug, version string) ([]byte, skinIndexEntry, error) {
	if !skinValidKey(owner, slug, version) {
		return nil, skinIndexEntry{}, fmt.Errorf("%w: %s/%s@%s", errSkinBadKey, owner, slug, version)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	entry, err := st.entryForLocked(owner, slug, version)
	if err != nil {
		return nil, skinIndexEntry{}, err
	}
	raw, err := os.ReadFile(st.bundlePath(owner, slug, version))
	if errors.Is(err, os.ErrNotExist) {
		return nil, skinIndexEntry{}, errSkinNotFound
	}
	if err != nil {
		return nil, skinIndexEntry{}, err
	}
	return raw, entry, nil
}

// Index returns the signed catalogue index, its bytes and ETag.
func (st *skinStore) Index() (*skinIndex, []byte, string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, err := st.loadIndexLocked(); err != nil {
		return nil, nil, "", err
	}
	cp := *st.idx
	cp.Entries = append([]skinIndexEntry(nil), st.idx.Entries...)
	return &cp, st.idxRaw, st.idxETag, nil
}

// loadIndexLocked reads skins-index.json (rebuilding from the per-skin files
// when it is missing) into st.idx and returns it.
func (st *skinStore) loadIndexLocked() (*skinIndex, error) {
	if st.idx != nil {
		return st.idx, nil
	}
	data, err := os.ReadFile(st.indexPath())
	switch {
	case err == nil:
		var idx skinIndex
		if jerr := json.Unmarshal(data, &idx); jerr == nil && idx.Entries != nil {
			st.setIndexLocked(&idx, data)
			return st.idx, nil
		}
		// Corrupt index: fall through and rebuild.
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	if err := st.rebuildIndexLocked(time.Now().UTC()); err != nil {
		return nil, err
	}
	return st.idx, nil
}

// rebuildIndexLocked derives the index from the per-skin files, signs and
// persists it.
func (st *skinStore) rebuildIndexLocked(now time.Time) error {
	idx := &skinIndex{Entries: []skinIndexEntry{}}
	owners, err := os.ReadDir(st.root)
	if errors.Is(err, os.ErrNotExist) {
		// No catalogue yet: still write (and sign) an empty index so a spoke
		// can verify the shape from the first fetch.
	} else if err != nil {
		return err
	}
	for _, o := range owners {
		if !o.IsDir() || !skinSlugRe.MatchString(o.Name()) {
			continue
		}
		slugs, err := os.ReadDir(filepath.Join(st.root, o.Name()))
		if err != nil {
			return err
		}
		for _, s := range slugs {
			if !s.IsDir() || !skinSlugRe.MatchString(s.Name()) {
				continue
			}
			entries, err := st.entriesForLocked(o.Name(), s.Name())
			if err != nil {
				return err
			}
			idx.Entries = append(idx.Entries, entries...)
		}
	}
	sort.SliceStable(idx.Entries, func(i, j int) bool {
		a, b := idx.Entries[i], idx.Entries[j]
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if !a.PublishedAt.Equal(b.PublishedAt) {
			return a.PublishedAt.Before(b.PublishedAt)
		}
		return a.Version < b.Version
	})
	idx.GeneratedAt = now.UTC()
	if st.seedHex != "" {
		unsigned := *idx
		unsigned.Signature = ""
		unsigned.PublicKey = ""
		raw, err := json.Marshal(&unsigned)
		if err != nil {
			return err
		}
		idx.PublicKey = ssoPublicKeyFromSeed(st.seedHex)
		idx.Signature = spoke.SignSkinArtifact(st.seedHex, spoke.SkinSigIndexDomain, raw)
	}
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	if err := marketplaceWriteAtomic(st.indexPath(), data); err != nil {
		return err
	}
	st.setIndexLocked(idx, data)
	return nil
}

func (st *skinStore) setIndexLocked(idx *skinIndex, raw []byte) {
	if idx.Entries == nil {
		idx.Entries = []skinIndexEntry{}
	}
	st.idx = idx
	st.idxRaw = raw
	sum := sha256.Sum256(raw)
	st.idxETag = `"` + hex.EncodeToString(sum[:]) + `"`
}

// loadMetaLocked reads (or initialises) a skin's meta.json.
func (st *skinStore) loadMetaLocked(owner, slug string) (*skinMeta, error) {
	data, err := os.ReadFile(st.metaPath(owner, slug))
	switch {
	case err == nil:
		var meta skinMeta
		if jerr := json.Unmarshal(data, &meta); jerr == nil && meta.Versions != nil {
			return &meta, nil
		}
		// Corrupt meta: fall through to a fresh one; the immutable bundle
		// files remain the source of truth for what exists.
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	return &skinMeta{Versions: map[string]skinVersionMeta{}}, nil
}

func (st *skinStore) saveMetaLocked(owner, slug string, meta *skinMeta) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return marketplaceWriteAtomic(st.metaPath(owner, slug), data)
}

// loadStatsLocked reads (or initialises) a skin's stats.json.
func (st *skinStore) loadStatsLocked(owner, slug string) (*skinStats, error) {
	data, err := os.ReadFile(st.statsPath(owner, slug))
	switch {
	case err == nil:
		var stats skinStats
		if jerr := json.Unmarshal(data, &stats); jerr == nil {
			return &stats, nil
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	return &skinStats{}, nil
}

func (st *skinStore) saveStatsLocked(owner, slug string, stats *skinStats) error {
	pruneSkinDays(stats.Days)
	pruneSkinIPs(stats.DownloadIPs)
	data, err := json.MarshalIndent(stats, "", "  ")
	if err != nil {
		return err
	}
	return marketplaceWriteAtomic(st.statsPath(owner, slug), data)
}

// pruneSkinDays keeps only the newest skinStatsDayRetention day buckets.
func pruneSkinDays(days map[string]skinDayCounters) {
	if len(days) <= skinStatsDayRetention {
		return
	}
	keys := make([]string, 0, len(days))
	for k := range days {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys[:len(keys)-skinStatsDayRetention] {
		delete(days, k)
	}
}

// pruneSkinIPs drops whole days of download-IP sets, matching the counters.
func pruneSkinIPs(ips map[string]map[string]bool) {
	if len(ips) <= skinStatsDayRetention {
		return
	}
	keys := make([]string, 0, len(ips))
	for k := range ips {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys[:len(keys)-skinStatsDayRetention] {
		delete(ips, k)
	}
}

// entriesForLocked derives every version's index entry for one skin.
func (st *skinStore) entriesForLocked(owner, slug string) ([]skinIndexEntry, error) {
	meta, err := st.loadMetaLocked(owner, slug)
	if err != nil {
		return nil, err
	}
	if len(meta.Versions) == 0 {
		return nil, nil
	}
	stats, err := st.loadStatsLocked(owner, slug)
	if err != nil {
		return nil, err
	}
	votes, err := st.loadVotesLocked(owner, slug)
	if err != nil {
		return nil, err
	}
	ratings, err := st.loadRatingsLocked(owner, slug)
	if err != nil {
		return nil, err
	}
	reports := st.countReportsLocked(owner, slug)
	takenDown := skinMetaHasFlag(meta, "taken-down")
	out := make([]skinIndexEntry, 0, len(meta.Versions))
	for version, vm := range meta.Versions {
		raw, err := os.ReadFile(st.bundlePath(owner, slug, version))
		if err != nil {
			continue
		}
		var sk skin.Skin
		if json.Unmarshal(raw, &sk) != nil {
			continue
		}
		e := skinIndexEntry{
			ID: sk.Metadata.ID, Owner: owner, Slug: slug, Version: version,
			Name: sk.Metadata.Name, Description: sk.Metadata.Description,
			Author: sk.Metadata.Author, License: sk.Metadata.License,
			Tags: sk.Metadata.Tags, Surfaces: sk.Metadata.Surfaces,
			Dark: sk.Spec.Theme.Dark, FormFactors: skinFormFactors(&sk),
			Tier: meta.Tier, Channels: vm.Channels, Digest: vm.Digest,
			RemixOf: sk.Metadata.RemixOf, Signature: vm.Signature,
			PublishedAt: vm.PublishedAt, PublishedBy: vm.PublishedBy,
			Yanked: vm.Yanked, Hidden: vm.Hidden || takenDown,
			Downloads: stats.Downloads, Installs: int64(len(stats.InstallHives)),
			Votes: int64(skinVoteTotal(votes)), Reports: reports,
			Days: stats.Days,
		}
		e.Active = skinActiveCount(stats, vm.PublishedAt)
		for _, r := range ratings {
			e.RatingsSum += int64(r.Stars)
			e.Ratings++
		}
		out = append(out, e)
	}
	return out, nil
}

// entryForLocked derives one version's index entry.
func (st *skinStore) entryForLocked(owner, slug, version string) (skinIndexEntry, error) {
	entries, err := st.entriesForLocked(owner, slug)
	if err != nil {
		return skinIndexEntry{}, err
	}
	for _, e := range entries {
		if e.Version == version {
			return e, nil
		}
	}
	return skinIndexEntry{}, errSkinNotFound
}

// skinFormFactors lists the form factors a skin's layouts address.
func skinFormFactors(sk *skin.Skin) []string {
	seen := map[string]bool{}
	for _, ff := range sk.Spec.Layouts {
		for name := range ff {
			seen[name] = true
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// skinActiveCount counts hives that reported using this skin within
// skinActiveWindowDays of the version's publish time (stats.InstallHives
// carries last-seen stamps; a version published before a hive's last report
// counts, one published after does not — the hive cannot have applied it yet).
func skinActiveCount(stats *skinStats, publishedAt time.Time) int64 {
	var n int64
	for _, last := range stats.InstallHives {
		if last.After(publishedAt) && last.After(publishedAt.Add(-skinActiveWindowDays*24*time.Hour)) {
			n++
		}
	}
	return n
}

func skinVoteTotal(votes *skinVotes) int {
	total := 0
	for _, v := range votes.Votes {
		total += v
	}
	return total
}

func skinMetaHasFlag(meta *skinMeta, flag string) bool {
	for _, f := range meta.Flags {
		if f == flag {
			return true
		}
	}
	return false
}

// loadVotesLocked reads (or initialises) the vote table.
func (st *skinStore) loadVotesLocked(owner, slug string) (*skinVotes, error) {
	data, err := os.ReadFile(st.votesPath(owner, slug))
	switch {
	case err == nil:
		var v skinVotes
		if jerr := json.Unmarshal(data, &v); jerr == nil && v.Votes != nil {
			return &v, nil
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	return &skinVotes{Votes: map[string]int{}}, nil
}

func (st *skinStore) saveVotesLocked(owner, slug string, votes *skinVotes) error {
	if votes.At == nil {
		votes.At = map[string]time.Time{}
	}
	data, err := json.MarshalIndent(votes, "", "  ")
	if err != nil {
		return err
	}
	return marketplaceWriteAtomic(st.votesPath(owner, slug), data)
}

// loadRatingsLocked reads every account's rating file.
func (st *skinStore) loadRatingsLocked(owner, slug string) (map[string]skinRating, error) {
	files, err := os.ReadDir(st.ratingsDir(owner, slug))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]skinRating{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]skinRating{}
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(st.ratingsDir(owner, slug), f.Name()))
		if err != nil {
			continue
		}
		var r skinRating
		if json.Unmarshal(data, &r) == nil {
			out[strings.TrimSuffix(f.Name(), ".json")] = r
		}
	}
	return out, nil
}

func (st *skinStore) countReportsLocked(owner, slug string) int64 {
	files, err := os.ReadDir(st.reportsDir(owner, slug))
	if err != nil {
		return 0
	}
	var n int64
	for _, f := range files {
		if !f.IsDir() && strings.HasSuffix(f.Name(), ".json") {
			n++
		}
	}
	return n
}

// mutate is the store's write wrapper: load the skin's files, apply fn, then
// rebuild the index so every read sees the change.
func (st *skinStore) mutate(owner, slug string, now time.Time, fn func(meta *skinMeta, stats *skinStats) error) error {
	if !skinSlugRe.MatchString(owner) || !skinSlugRe.MatchString(slug) {
		return fmt.Errorf("%w: %s/%s", errSkinBadKey, owner, slug)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	meta, err := st.loadMetaLocked(owner, slug)
	if err != nil {
		return err
	}
	if len(meta.Versions) == 0 {
		return errSkinNotFound
	}
	stats, err := st.loadStatsLocked(owner, slug)
	if err != nil {
		return err
	}
	if err := fn(meta, stats); err != nil {
		return err
	}
	if err := st.saveMetaLocked(owner, slug, meta); err != nil {
		return err
	}
	if err := st.saveStatsLocked(owner, slug, stats); err != nil {
		return err
	}
	return st.rebuildIndexLocked(now)
}

// bumpDay increments one day counter.
func bumpDay(stats *skinStats, now time.Time, field func(*skinDayCounters)) {
	if stats.Days == nil {
		stats.Days = map[string]skinDayCounters{}
	}
	day := now.UTC().Format("2006-01-02")
	d := stats.Days[day]
	field(&d)
	stats.Days[day] = d
}

// RecordDownload counts one bundle download, deduplicated per IP hash per
// day, and reports whether this call was the first today (the counter only
// moves then).
func (st *skinStore) RecordDownload(owner, slug, version, ipHash string, now time.Time) (bool, error) {
	first := false
	err := st.mutate(owner, slug, now, func(meta *skinMeta, stats *skinStats) error {
		if _, ok := meta.Versions[version]; !ok {
			return errSkinNotFound
		}
		day := now.UTC().Format("2006-01-02")
		if stats.DownloadIPs == nil {
			stats.DownloadIPs = map[string]map[string]bool{}
		}
		if stats.DownloadIPs[day] == nil {
			stats.DownloadIPs[day] = map[string]bool{}
		}
		if stats.DownloadIPs[day][ipHash] {
			return nil
		}
		stats.DownloadIPs[day][ipHash] = true
		stats.Downloads++
		bumpDay(stats, now, func(d *skinDayCounters) { d.Downloads++ })
		first = true
		return nil
	})
	return first, err
}

// Rate stores one account's rating (and optional review) for a skin. One
// rating per account; a later rating replaces the earlier one.
func (st *skinStore) Rate(owner, slug, login string, stars int, review string, now time.Time) error {
	if stars < 1 || stars > skinRatingMax {
		return fmt.Errorf("%w: stars must be 1 to %d", errSkinBadKey, skinRatingMax)
	}
	review = strings.TrimSpace(review)
	if len([]rune(review)) > skinReviewMaxRunes {
		return fmt.Errorf("%w: review longer than %d characters", errSkinBadKey, skinReviewMaxRunes)
	}
	return st.mutate(owner, slug, now, func(meta *skinMeta, stats *skinStats) error {
		data, err := json.MarshalIndent(skinRating{Stars: stars, Review: review, At: now.UTC()}, "", "  ")
		if err != nil {
			return err
		}
		return marketplaceWriteAtomic(filepath.Join(st.ratingsDir(owner, slug), login+".json"), data)
	})
}

// voteOf returns one account's vote for a skin (+1, -1 or 0).
func (st *skinStore) voteOf(owner, slug, login string) (int, bool) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	votes, err := st.loadVotesLocked(owner, slug)
	if err != nil {
		return 0, false
	}
	v, ok := votes.Votes[login]
	return v, ok
}

// ratingOf returns one account's star rating for a skin.
func (st *skinStore) ratingOf(owner, slug, login string) (int, bool) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	ratings, err := st.loadRatingsLocked(owner, slug)
	if err != nil {
		return 0, false
	}
	r, ok := ratings[login]
	return r.Stars, ok
}

// Reviews lists every rating, oldest first.
func (st *skinStore) Reviews(owner, slug string) ([]skinRating, error) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	ratings, err := st.loadRatingsLocked(owner, slug)
	if err != nil {
		return nil, err
	}
	out := make([]skinRating, 0, len(ratings))
	for _, r := range ratings {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, nil
}

// Vote records (up=true) or removes one account's vote. No self-votes: the
// voter's login may not equal the skin's author.
func (st *skinStore) Vote(owner, slug, login string, up bool, now time.Time) error {
	return st.mutate(owner, slug, now, func(meta *skinMeta, stats *skinStats) error {
		votes, err := st.loadVotesLocked(owner, slug)
		if err != nil {
			return err
		}
		if up {
			for _, vm := range meta.Versions {
				if strings.EqualFold(vm.PublishedBy, login) {
					return fmt.Errorf("skin marketplace: the author may not vote for their own skin")
				}
			}
			if votes.Votes[login] == 1 {
				return nil
			}
			votes.Votes[login] = 1
			if votes.At == nil {
				votes.At = map[string]time.Time{}
			}
			votes.At[login] = now.UTC()
			bumpDay(stats, now, func(d *skinDayCounters) { d.Votes++ })
		} else {
			if votes.Votes[login] == 0 {
				return nil
			}
			delete(votes.Votes, login)
			if votes.At != nil {
				delete(votes.At, login)
			}
		}
		return st.saveVotesLocked(owner, slug, votes)
	})
}

// Report files one moderation report; skinReportHideThreshold reports from
// distinct accounts hide the skin pending review.
func (st *skinStore) Report(owner, slug, login, version, reason string, now time.Time) (skinReport, bool, error) {
	report := skinReport{}
	hidden := false
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s", owner, slug, login, now.UTC().Format(time.RFC3339Nano))))
	report.ID = hex.EncodeToString(sum[:])[:skinReportIDLen]
	report.By, report.Version, report.Reason, report.At = login, version, strings.TrimSpace(reason), now.UTC()
	err := st.mutate(owner, slug, now, func(meta *skinMeta, stats *skinStats) error {
		if _, ok := meta.Versions[report.Version]; report.Version != "" && !ok {
			return errSkinNotFound
		}
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		if err := marketplaceWriteAtomic(filepath.Join(st.reportsDir(owner, slug), report.ID+".json"), data); err != nil {
			return err
		}
		distinct := map[string]bool{}
		for _, r := range st.listReportsLocked(owner, slug) {
			distinct[r.By] = true
		}
		if len(distinct) >= skinReportHideThreshold && !skinMetaHasFlag(meta, "reviewed") {
			for v := range meta.Versions {
				vm := meta.Versions[v]
				vm.Hidden = true
				meta.Versions[v] = vm
			}
			hidden = true
		}
		return nil
	})
	return report, hidden, err
}

// listReportsLocked reads every report, oldest first.
func (st *skinStore) listReportsLocked(owner, slug string) []skinReport {
	files, err := os.ReadDir(st.reportsDir(owner, slug))
	if err != nil {
		return nil
	}
	var out []skinReport
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(st.reportsDir(owner, slug), f.Name()))
		if err != nil {
			continue
		}
		var r skinReport
		if json.Unmarshal(data, &r) == nil {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// skinInstallReport is one skin a spoke reports installed or active.
type skinInstallReport struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

// skinApplyReport is one apply result a spoke reports on the next heartbeat.
type skinApplyReport struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	OK      bool   `json:"ok"`
	Reason  string `json:"reason,omitempty"`
}

// RecordInstalls folds one spoke's batched install, active-usage and apply
// reports into the catalogue.
func (st *skinStore) RecordInstalls(hiveID string, installs, active []skinInstallReport, applies []skinApplyReport, now time.Time) error {
	bySkin := map[string][]skinInstallReport{}
	for _, r := range installs {
		bySkin[r.ID] = append(bySkin[r.ID], r)
	}
	for _, r := range active {
		bySkin[r.ID] = append(bySkin[r.ID], r)
	}
	byApply := map[string][]skinApplyReport{}
	for _, r := range applies {
		byApply[r.ID] = append(byApply[r.ID], r)
	}
	ids := make([]string, 0, len(bySkin)+len(byApply))
	for id := range bySkin {
		ids = append(ids, id)
	}
	for id := range byApply {
		if _, ok := bySkin[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		owner, slug, err := splitSkinID(id)
		if err != nil {
			continue
		}
		reports := byApply[id]
		err = st.mutate(owner, slug, now, func(meta *skinMeta, stats *skinStats) error {
			known := false
			for _, r := range bySkin[id] {
				if _, ok := meta.Versions[r.Version]; ok {
					known = true
					if stats.InstallHives == nil {
						stats.InstallHives = map[string]time.Time{}
					}
					if _, seen := stats.InstallHives[hiveID]; !seen {
						bumpDay(stats, now, func(d *skinDayCounters) { d.Installs++ })
					}
					stats.InstallHives[hiveID] = now.UTC()
				}
			}
			for _, r := range reports {
				if _, ok := meta.Versions[r.Version]; !ok || r.OK {
					continue
				}
				known = true
				if stats.Applies == nil {
					stats.Applies = map[string]skinApplyTally{}
				}
				t := stats.Applies[r.Version]
				t.Failures++
				t.LastFailureAt = now.UTC()
				stats.Applies[r.Version] = t
			}
			if !known {
				return errSkinNotFound
			}
			return nil
		})
		if err != nil && !errors.Is(err, errSkinNotFound) {
			return err
		}
	}
	return nil
}

// Moderate applies one moderation action to a skin version (or the whole skin
// for takedown). Actions: approve, feature, unlist, restore, yank.
func (st *skinStore) Moderate(owner, slug, version, action, by string, now time.Time) error {
	return st.mutate(owner, slug, now, func(meta *skinMeta, stats *skinStats) error {
		vm, ok := meta.Versions[version]
		if !ok {
			return errSkinNotFound
		}
		switch action {
		case "approve":
			vm.Hidden = false
			if meta.Tier == skinTierCommunity {
				meta.Tier = skinTierCurated
			}
			meta.Flags = append(meta.Flags, "reviewed")
		case "feature":
			meta.Tier = skinTierFeatured
			vm.Hidden = false
		case "unlist":
			vm.Hidden = true
		case "restore":
			vm.Hidden = false
			vm.Yanked = false
			meta.Flags = nil
		case "yank":
			vm.Yanked = true
		default:
			return fmt.Errorf("%w: unknown moderation action %q", errSkinBadKey, action)
		}
		meta.Versions[version] = vm
		return nil
	})
}

// TakeDown hides every version of a skin (installs keep working with a
// warning; the store's removal is a manual operator action).
func (st *skinStore) TakeDown(owner, slug, by string, now time.Time) error {
	return st.mutate(owner, slug, now, func(meta *skinMeta, stats *skinStats) error {
		meta.Flags = append(meta.Flags, "taken-down")
		return nil
	})
}

// Promote moves a version one channel up (edge → candidate). Stable is only
// ever reached by the soak promotion job.
func (st *skinStore) Promote(owner, slug, version, by string, now time.Time) error {
	return st.mutate(owner, slug, now, func(meta *skinMeta, stats *skinStats) error {
		vm, ok := meta.Versions[version]
		if !ok {
			return errSkinNotFound
		}
		if vm.Yanked || vm.Hidden {
			return fmt.Errorf("skin marketplace: %s@%s is yanked or hidden", owner+"/"+slug, version)
		}
		if vm.InChannel(skinChannelStable) {
			return nil
		}
		if vm.InChannel(skinChannelCandidate) {
			vm.Channels = append(vm.Channels, skinChannelStable)
		} else {
			vm.Channels = append(vm.Channels, skinChannelCandidate)
			vm.CandidateSince = now.UTC()
		}
		meta.Versions[version] = vm
		return nil
	})
}

// InChannel is the meta counterpart of skinIndexEntry.InChannel.
func (vm skinVersionMeta) InChannel(channel string) bool {
	for _, c := range vm.Channels {
		if c == channel {
			return true
		}
	}
	return false
}

// skinPromotion is one soak promotion the job made.
type skinPromotion struct {
	Key        string    `json:"key"`
	PromotedAt time.Time `json:"promotedAt"`
}

// SoakPromotions moves every candidate version that has soaked for
// skinSoakHours with no new reports and no apply failures into stable, and
// lists what it promoted.
func (st *skinStore) SoakPromotions(now time.Time) ([]skinPromotion, error) {
	owners, err := os.ReadDir(st.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var promoted []skinPromotion
	for _, o := range owners {
		if !o.IsDir() || !skinSlugRe.MatchString(o.Name()) {
			continue
		}
		slugs, err := os.ReadDir(filepath.Join(st.root, o.Name()))
		if err != nil {
			return nil, err
		}
		for _, s := range slugs {
			if !s.IsDir() || !skinSlugRe.MatchString(s.Name()) {
				continue
			}
			owner, slug := o.Name(), s.Name()
			err := st.mutate(owner, slug, now, func(meta *skinMeta, stats *skinStats) error {
				for version, vm := range meta.Versions {
					if !vm.InChannel(skinChannelCandidate) || vm.InChannel(skinChannelStable) ||
						vm.Yanked || vm.Hidden || vm.CandidateSince.IsZero() ||
						now.Sub(vm.CandidateSince) < skinSoakHours*time.Hour {
						continue
					}
					if st.sinceCandidateBlocked(owner, slug, version, stats, vm) {
						continue
					}
					vm.Channels = append(vm.Channels, skinChannelStable)
					meta.Versions[version] = vm
					promoted = append(promoted, skinPromotion{Key: owner + "/" + slug + "@" + version, PromotedAt: now.UTC()})
				}
				return nil
			})
			if err != nil && !errors.Is(err, errSkinNotFound) {
				return promoted, err
			}
		}
	}
	return promoted, nil
}

// sinceCandidateBlocked reports whether anything happened since the version
// entered candidate that blocks promotion: a new report on the skin, or a
// spoke apply failure on this version (RFC #22969 §12).
func (st *skinStore) sinceCandidateBlocked(owner, slug, version string, stats *skinStats, vm skinVersionMeta) bool {
	for _, r := range st.listReportsLocked(owner, slug) {
		if r.At.After(vm.CandidateSince) {
			return true
		}
	}
	if tally := stats.Applies[version]; tally.Failures > 0 && tally.LastFailureAt.After(vm.CandidateSince) {
		return true
	}
	return false
}
