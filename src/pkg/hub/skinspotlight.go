package hub

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// Skin of the Week and the Skin Jam banner (RFC #22969 S-50), the two
// spotlight surfaces the hub's My Hives page shows over the marketplace
// catalogue:
//
//	GET /api/skins/week  the Skin of the Week (like Hive of the Week)
//	GET /api/skins/jam   the Skin Jam banner state
//
// Both are public and presentation only — names, swatches, counts, links,
// never data or permissions. The Skin of the Week is normally derived from
// the catalogue (the Bayesian rating the list sorts by, installs as the
// tie-break); an admin can pin it by writing skin-of-week.json into the
// catalogue root, and the pin expires after a week so a forgotten file
// cannot freeze the slot. The Jam banner is entirely admin-set
// (skin-jam.json): a title, tagline, categories, link and the window it is
// active in, so the two-week launch jam needs no hub release to run or
// retire.

const (
	// skinOfWeekDuration is how long an admin pin is honored; the name is
	// the contract. A pin older than this falls back to the derived pick.
	skinOfWeekDuration = 7 * 24 * time.Hour
	// skinOfWeekFile and skinJamFile are the admin-set curation files,
	// siblings of skins-index.json in the catalogue root.
	skinOfWeekFile = "skin-of-week.json"
	skinJamFile    = "skin-jam.json"
	// skinJamDefaultTitle and skinJamDefaultTagline backfill a jam file
	// that names no title of its own, so the file can stay minimal.
	skinJamDefaultTitle   = "Skin Jam"
	skinJamDefaultTagline = "Best retro, best phone layout, best TV wall, best beginner skin."
)

func (s *HubServer) registerSkinSpotlightRoutes() {
	s.mux.HandleFunc("GET /api/skins/week", s.handleSkinOfWeek)
	s.mux.HandleFunc("GET /api/skins/jam", s.handleSkinJam)
}

// skinOfWeekFileShape is the admin-set pin: id is owner/slug, version
// optionally pins the exact version (else the newest listed one).
type skinOfWeekFileShape struct {
	ID      string    `json:"id"`
	Version string    `json:"version,omitempty"`
	SetBy   string    `json:"setBy,omitempty"`
	SetAt   time.Time `json:"setAt"`
}

// skinJamFileShape is the admin-set banner. StartsAt and EndsAt bound the
// window; a zero StartsAt means "already started" and a zero EndsAt means
// "no scheduled end" (an explicit retirement of the file turns it off).
type skinJamFileShape struct {
	Title      string    `json:"title"`
	Tagline    string    `json:"tagline"`
	Categories []string  `json:"categories,omitempty"`
	URL        string    `json:"url,omitempty"`
	StartsAt   time.Time `json:"startsAt"`
	EndsAt     time.Time `json:"endsAt"`
}

// skinOfWeekView is the JSON entry the My Hives card renders.
type skinOfWeekView struct {
	ID          string   `json:"id"`
	Version     string   `json:"version"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Author      string   `json:"author,omitempty"`
	Dark        bool     `json:"dark"`
	Swatches    []string `json:"swatches"`
	Rating      float64  `json:"rating"`
	Installs    int64    `json:"installs"`
	Curated     bool     `json:"curated"`
	Preview     string   `json:"preview"`
	Detail      string   `json:"detail"`
}

// skinJamView is the JSON entry the banner renders; every field is empty
// when the jam is not active.
type skinJamView struct {
	Active     bool     `json:"active"`
	Title      string   `json:"title,omitempty"`
	Tagline    string   `json:"tagline,omitempty"`
	Categories []string `json:"categories,omitempty"`
	URL        string   `json:"url,omitempty"`
	EndsAt     string   `json:"endsAt,omitempty"`
}

// handleSkinOfWeek answers the Skin of the Week: the admin pin while it is
// fresh, else the catalogue's top-rated listed skin (installs, then id,
// break ties). An empty catalogue answers {"skin":null} so the card hides.
func (s *HubServer) handleSkinOfWeek(w http.ResponseWriter, r *http.Request) {
	now := skinMarketplaceNow()
	view := s.skinOfWeek(now)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	_ = json.NewEncoder(w).Encode(map[string]any{"skin": view})
}

// handleSkinJam answers the Skin Jam banner state.
func (s *HubServer) handleSkinJam(w http.ResponseWriter, r *http.Request) {
	now := skinMarketplaceNow()
	view := skinJamView{}
	if jam := readSkinJamFile(); jam != nil && skinJamActive(jam, now) {
		view = skinJamViewFromFile(jam)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	_ = json.NewEncoder(w).Encode(view)
}

// skinOfWeek resolves this week's skin, or nil when nothing can be shown.
func (s *HubServer) skinOfWeek(now time.Time) *skinOfWeekView {
	idx, _, _, err := s.skinMarketplace().Index()
	if err != nil {
		return nil
	}
	if pin := readSkinOfWeekFile(); pin != nil && now.Sub(pin.SetAt) <= skinOfWeekDuration {
		if entry := skinOfWeekPinnedEntry(idx.Entries, pin); entry != nil {
			if view := s.skinOfWeekViewFromEntry(entry, true); view != nil {
				return view
			}
		}
	}
	entry := skinOfWeekDerivedEntry(idx.Entries)
	if entry == nil {
		return nil
	}
	return s.skinOfWeekViewFromEntry(entry, false)
}

// skinOfWeekPinnedEntry resolves the admin's pin to a listed entry: the
// pinned version when the file names one, else the newest listed version
// of that skin. Yanked and hidden versions never answer a pin.
func skinOfWeekPinnedEntry(entries []skinIndexEntry, pin *skinOfWeekFileShape) *skinIndexEntry {
	owner, slug, err := splitSkinID(pin.ID)
	if err != nil {
		return nil
	}
	var best *skinIndexEntry
	for i := range entries {
		e := &entries[i]
		if e.Owner != owner || e.Slug != slug || e.Yanked || e.Hidden {
			continue
		}
		if pin.Version != "" {
			if e.Version == pin.Version {
				return e
			}
			continue
		}
		if best == nil || skin.CompareVersions(e.Version, best.Version) > 0 {
			best = e
		}
	}
	return best
}

// skinOfWeekDerivedEntry picks the catalogue's top skin: Bayesian rating
// first (the same prior the list sorts by), installs as the tie-break,
// then the id for determinism.
func skinOfWeekDerivedEntry(entries []skinIndexEntry) *skinIndexEntry {
	rows := make([]skinListEntry, 0, len(entries))
	for _, e := range entries {
		if e.Yanked || e.Hidden {
			continue
		}
		rows = append(rows, skinListEntry{skinIndexEntry: e})
	}
	if len(rows) == 0 {
		return nil
	}
	prior := skinRatingPrior(rows)
	var best *skinIndexEntry
	var bestRating float64
	for i := range rows {
		e := &rows[i]
		rating := skinBayesian(e.RatingsSum, e.Ratings, prior)
		if best == nil || rating > bestRating ||
			(rating == bestRating && e.Installs > best.Installs) ||
			(rating == bestRating && e.Installs == best.Installs && e.Key() < best.Key()) {
			best = &e.skinIndexEntry
			bestRating = rating
		}
	}
	return best
}

// skinOfWeekViewFromEntry fills the card's entry. The swatches need the
// bundle's theme tokens, so one bundle is read per answer; a bundle that
// no longer loads still answers from its index entry.
func (s *HubServer) skinOfWeekViewFromEntry(e *skinIndexEntry, curated bool) *skinOfWeekView {
	view := &skinOfWeekView{
		ID:          e.ID,
		Version:     e.Version,
		Name:        e.Name,
		Description: e.Description,
		Author:      e.Author,
		Dark:        e.Dark,
		Installs:    e.Installs,
		Curated:     curated,
		Swatches:    []string{},
	}
	rows := []skinListEntry{{skinIndexEntry: *e}}
	view.Rating = skinBayesian(e.RatingsSum, e.Ratings, skinRatingPrior(rows))
	view.Preview = skinPreviewURL(e.Owner, e.Slug, e.Version, skinOfWeekSurface(e))
	view.Detail = hubSkinsGalleryBase() + "/" + e.Owner + "/" + e.Slug
	if raw, _, err := s.skinMarketplace().Get(e.Owner, e.Slug, e.Version); err == nil {
		var sk skin.Skin
		if json.Unmarshal(raw, &sk) == nil {
			if th, err := skin.ResolvedTheme(sk); err == nil {
				view.Swatches = hubSkinSwatches(th)
				view.Dark = th.Dark
			}
		}
	}
	return view
}

// skinOfWeekSurface picks the surface the card's preview link shows: the
// skin's first declared one, else the spoke dashboard.
func skinOfWeekSurface(e *skinIndexEntry) string {
	if len(e.Surfaces) > 0 {
		return e.Surfaces[0]
	}
	return skinPreviewDefaultSurface
}

// skinPreviewURL builds the iframe URL the card's Preview link opens.
func skinPreviewURL(owner, slug, version, surface string) string {
	return "/skins/preview/" + owner + "/" + slug + "/" + version + "?surface=" + surface
}

// skinJamActive reports whether the jam window covers now. A zero StartsAt
// means already started; a zero EndsAt means no scheduled end.
func skinJamActive(jam *skinJamFileShape, now time.Time) bool {
	if !jam.StartsAt.IsZero() && now.Before(jam.StartsAt) {
		return false
	}
	if !jam.EndsAt.IsZero() && !now.Before(jam.EndsAt) {
		return false
	}
	return true
}

// skinJamViewFromFile maps the file to the JSON answer.
func skinJamViewFromFile(jam *skinJamFileShape) skinJamView {
	view := skinJamView{
		Active:     true,
		Title:      jam.Title,
		Tagline:    jam.Tagline,
		Categories: jam.Categories,
		URL:        jam.URL,
	}
	if view.Title == "" {
		view.Title = skinJamDefaultTitle
	}
	if view.Tagline == "" {
		view.Tagline = skinJamDefaultTagline
	}
	if view.URL == "" {
		view.URL = hubSkinsGalleryBase()
	}
	if !jam.EndsAt.IsZero() {
		view.EndsAt = jam.EndsAt.Format(time.RFC3339)
	}
	if view.Categories == nil {
		view.Categories = []string{}
	}
	return view
}

// readSkinOfWeekFile loads the admin pin; a missing or malformed file is
// not an error, it just means "derive it" (the pin is a seam, not a
// requirement).
func readSkinOfWeekFile() *skinOfWeekFileShape {
	return readSkinSpotlightFile[skinOfWeekFileShape](skinOfWeekFile)
}

// readSkinJamFile loads the jam banner state; missing or malformed means
// "no jam".
func readSkinJamFile() *skinJamFileShape {
	return readSkinSpotlightFile[skinJamFileShape](skinJamFile)
}

// readSkinSpotlightFile reads one curation file from the catalogue root
// and returns it when it parsed, else nil. Malformed files fail open: the
// derived Skin of the Week (or a hidden banner) is always a safe answer,
// and the hub logs nothing about files that were never written.
func readSkinSpotlightFile[T any](name string) *T {
	raw, err := os.ReadFile(filepath.Join(hubSkinMarketplaceDir(), name))
	if err != nil {
		return nil
	}
	var shape T
	if err := json.Unmarshal(raw, &shape); err != nil {
		return nil
	}
	return &shape
}
