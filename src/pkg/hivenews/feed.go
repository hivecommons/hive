package hivenews

import (
	"cmp"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The Feed (hivecommons/hive#28914) is the same news as one list of cards,
// newest first, across all days. It is cut from the stored editions and, on
// top of the newest one, from what the hive recorded since. A story is one
// card. The items of a "the rest" story and a story about one item are cards
// of their own.
//
// The list is a chain of blocks: what came after the newest edition, that
// edition, the one before it, and so on. A card's place depends only on its
// own block and the ones next to it, so a page is read from a few files and
// the rest of the list never has to be known.

// Card kinds.
const (
	CardStory = "story"
	CardItem  = "item"
)

// ErrBadCursor is returned for a cursor this package did not write.
var ErrBadCursor = errors.New("not a place in the feed")

// Card is one entry of the feed.
type Card struct {
	// Key names the card. It stays the same when the feed is read again.
	Key        string    `json:"key"`
	Kind       string    `json:"kind"`
	At         time.Time `json:"at"`
	Theme      string    `json:"theme"`
	ThemeTitle string    `json:"theme_title"`
	Headline   string    `json:"headline"`
	Summary    string    `json:"summary"`
	Why        string    `json:"why"`
	Repos      []string  `json:"repos"`
	Private    bool      `json:"private,omitempty"`
	// WrittenBy is "model" when the story's words were written by the
	// hive's model, as Story.WrittenBy: the card carries the same mark as
	// the Newspaper view.
	WrittenBy string `json:"written_by,omitempty"`
	Counts    Counts `json:"counts"`
	Items     []Item `json:"items"`
	// Picture is the drawn SVG and Source the "How we know" line, as in Art.
	Picture string `json:"picture"`
	Source  string `json:"source,omitempty"`
	// Photo is the real picture of the story the card tells, or of the one
	// item the card is about; Photo.Day names the edition holding the copy.
	Photo *Photo `json:"photo,omitempty"`

	comparison *Comparison
}

// FeedPage is one page of cards. Next asks for the page after it; empty
// means the oldest card is on this page.
type FeedPage struct {
	Cards []Card `json:"cards"`
	Next  string `json:"next,omitempty"`
}

// Feed reads the pages.
type Feed struct {
	Store *Store
	// Since returns what the hive recorded from start on, for the cards that
	// come after the newest edition. A nil Since leaves them out.
	Since func(start time.Time) Collected
	Now   func() time.Time
	// Fallback is how far back Since goes while there is no edition yet.
	Fallback time.Duration
}

// cursor is a place in the feed: the last card read, and the newest edition
// of the reading. An edition that comes out while someone reads would move
// the cards above it, so a reading stays on the editions it began with.
type cursor struct {
	newest string // date of the newest edition, "" when there was none
	block  string // date of the edition the card is in, "" for the time since
	at     time.Time
	key    string
}

const cursorSep = "~"

func (c cursor) String() string {
	return strings.Join([]string{c.newest, c.block, strconv.FormatInt(c.at.UnixNano(), 10), c.key}, cursorSep)
}

func parseCursor(s string) (cursor, error) {
	part := strings.SplitN(s, cursorSep, 4)
	if len(part) != 4 || part[3] == "" {
		return cursor{}, ErrBadCursor
	}
	nano, err := strconv.ParseInt(part[2], 10, 64)
	if err != nil {
		return cursor{}, ErrBadCursor
	}
	for _, date := range part[:2] {
		if _, err := time.Parse(DateLayout, date); date != "" && err != nil {
			return cursor{}, ErrBadCursor
		}
	}
	return cursor{newest: part[0], block: part[1], at: time.Unix(0, nano).UTC(), key: part[3]}, nil
}

// Page reads up to limit cards after the cursor, or the newest ones when the
// cursor is empty.
func (f *Feed) Page(after string, limit int) (FeedPage, error) {
	page := FeedPage{Cards: []Card{}}
	var from cursor
	if after != "" {
		var err error
		if from, err = parseCursor(after); err != nil {
			return page, err
		}
	}
	editions, err := f.dates()
	if err != nil {
		return page, err
	}
	if after != "" {
		editions = slices.DeleteFunc(editions, func(d string) bool { return d > from.newest })
	}
	r := &feedReader{feed: f, dates: editions, read: map[int]*Edition{}}
	newest := ""
	if len(editions) > 0 {
		newest = editions[0]
	}
	// Block -1 is the time since the newest edition.
	first := -1
	if from.block != "" {
		if first = slices.Index(editions, from.block); first < 0 {
			// The file of that day is gone: go on with the day before it.
			first = len(editions)
			if i := slices.IndexFunc(editions, func(d string) bool { return d < from.block }); i >= 0 {
				first = i
			}
			from.key = ""
		}
	}
	for i := first; i < len(editions); i++ {
		date := ""
		if i >= 0 {
			date = editions[i]
		}
		for _, c := range r.cards(i) {
			if i == first && from.key != "" && !later(from, c) {
				continue
			}
			if len(page.Cards) == limit {
				last := page.Cards[limit-1]
				page.Next = cursor{newest: newest, block: r.lastBlock, at: last.At, key: last.Key}.String()
				page.draw()
				return page, nil
			}
			page.Cards = append(page.Cards, c)
			r.lastBlock = date
		}
	}
	page.draw()
	return page, nil
}

// draw makes the pictures of the cards that are sent, and of no others.
func (p *FeedPage) draw() {
	for i := range p.Cards {
		c := &p.Cards[i]
		c.Picture = picture(Story{ID: c.Key, Theme: c.Theme, Headline: c.Headline, Repos: c.Repos, Private: c.Private, Counts: c.Counts, Items: c.Items, Comparison: c.comparison})
		if c.comparison.complete() {
			c.Source = c.comparison.howWeKnow()
		}
	}
}

// later reports whether c comes after the cursor in its block.
func later(from cursor, c Card) bool {
	return cmp.Or(from.at.Compare(c.At), strings.Compare(c.Key, from.key)) > 0
}

func (f *Feed) dates() ([]string, error) {
	archive, err := f.Store.Archive()
	if err != nil {
		return nil, err
	}
	out := make([]string, len(archive))
	for i, line := range archive {
		out[i] = line.Date
	}
	return out, nil
}

// feedReader reads each edition once for a page.
type feedReader struct {
	feed      *Feed
	dates     []string
	read      map[int]*Edition
	since     []buildItem
	sinceRead bool
	names     map[string]string
	lastBlock string
}

// edition is nil past either end of the list and for a damaged file.
func (r *feedReader) edition(i int) *Edition {
	if i < 0 || i >= len(r.dates) {
		return nil
	}
	e, ok := r.read[i]
	if !ok {
		if got, err := r.feed.Store.Get(r.dates[i]); err == nil {
			e = &got
		}
		r.read[i] = e
	}
	return e
}

// recent is what was finished or reported after the newest edition. Open
// work has no moment of its own; it comes with the next edition.
func (r *feedReader) recent() []buildItem {
	if r.sinceRead || r.feed.Since == nil {
		return r.since
	}
	r.sinceRead = true
	start := r.feed.Now().Add(-r.feed.Fallback)
	for i := range r.dates {
		if e := r.edition(i); e != nil {
			start = e.End
			break
		}
	}
	got := r.feed.Since(start)
	repos, private := repoList(Input{Repos: got.Repos, Items: got.Items})
	r.names = shortNames(repos)
	for _, it := range prepare(got.Items, private) {
		if it.State != StateOpen && !it.At.Before(start) {
			r.since = append(r.since, it)
		}
	}
	return r.since
}

// itemKey names an issue or pull request. It says which of the two it is:
// some code hosts number them apart, so both can have the same number.
func itemKey(it Item) string {
	kind := "pr"
	if it.State == StateReported {
		kind = "issue"
	}
	return kind + ":" + strings.ToLower(it.Repo) + "#" + strconv.Itoa(it.Number)
}

// cards are the cards of one block, newest first.
func (r *feedReader) cards(i int) []Card {
	var out []Card
	if i < 0 {
		for _, it := range r.recent() {
			out = append(out, itemCard(it.Item, it.theme, it.private, r.names))
		}
		return sortCards(out)
	}
	e := r.edition(i)
	if e == nil {
		return nil
	}
	var repos []Repo
	for _, rs := range e.Repos {
		repos = append(repos, Repo{Name: rs.Repo, Private: rs.Private})
	}
	names := shortNames(repos)
	// An item is told once in the stretch a reader sees: not as a card of
	// its own when the block above has it, and not when the edition below
	// tells the very same thing about it in a story.
	above := map[string]bool{}
	if newer := r.edition(i - 1); newer != nil {
		for _, s := range newer.Stories {
			for _, it := range s.Items {
				above[itemKey(it)] = true
			}
		}
	} else if i == 0 {
		for _, it := range r.recent() {
			above[itemKey(it.Item)] = true
		}
	}
	below := map[string]string{}
	if older := r.edition(i + 1); older != nil {
		for _, s := range older.Stories {
			if !alone(*older, s) {
				for _, it := range s.Items {
					below[itemKey(it)] = it.State
				}
			}
		}
	}
	for _, s := range e.Stories {
		if !alone(*e, s) {
			out = append(out, storyCard(*e, s))
			continue
		}
		for _, it := range s.Items {
			if key := itemKey(it); !above[key] && below[key] != it.State {
				c := itemCard(it, s.Theme, s.Private, names)
				c.At = notAfter(c.At, e.End)
				if s.Photo != nil && s.Photo.Number == it.Number && strings.EqualFold(s.Photo.Repo, it.Repo) {
					c.Photo = dayPhoto(*e, s.Photo)
				}
				if len(s.Items) == 1 {
					c.comparison = s.Comparison
				}
				out = append(out, c)
			}
		}
	}
	return sortCards(out)
}

// alone reports whether a story's items are better told one by one: it has
// one item, or it is what was left over after the named stories of the same
// project and kind of work.
func alone(e Edition, s Story) bool {
	if len(s.Items) == 1 {
		return true
	}
	return len(s.Repos) == 1 && slices.ContainsFunc(e.Stories, func(o Story) bool {
		return o.Theme == s.Theme && len(o.Repos) == 1 && o.Repos[0] == s.Repos[0] && strings.HasPrefix(o.ID, s.ID+"-")
	})
}

// notAfter keeps a card inside its edition: an open pull request can carry a
// later time than the edition's end (Publisher.lateAfter).
func notAfter(at, end time.Time) time.Time {
	if at.After(end) {
		return end
	}
	return at
}

func sortCards(cards []Card) []Card {
	slices.SortFunc(cards, func(a, b Card) int { return cmp.Or(b.At.Compare(a.At), strings.Compare(a.Key, b.Key)) })
	return cards
}

func storyCard(e Edition, s Story) Card {
	c := Card{
		Key: "story:" + e.Date + ":" + s.ID, Kind: CardStory, Theme: s.Theme, ThemeTitle: themeOf(s.Theme).title,
		Headline: s.Headline, Summary: s.Summary, Why: s.Why, Repos: s.Repos, Private: s.Private, WrittenBy: s.WrittenBy, Counts: s.Counts, Items: s.Items, comparison: s.Comparison,
	}
	for _, it := range s.Items {
		if it.At.After(c.At) {
			c.At = it.At
		}
	}
	c.At = notAfter(c.At, e.End)
	c.Photo = dayPhoto(e, s.Photo)
	return c
}

// dayPhoto is a copy of a story's photo that says which edition holds it.
func dayPhoto(e Edition, p *Photo) *Photo {
	if p == nil || !ImageFileName.MatchString(p.File) {
		return nil
	}
	c := *p
	if c.Day == "" {
		c.Day = e.Date
	}
	return &c
}

func itemCard(it Item, theme string, private bool, names map[string]string) Card {
	w := themeOf(theme)
	short := names[strings.ToLower(it.Repo)]
	if short == "" {
		short = it.Repo
	}
	c := Card{
		Key: itemKey(it) + ":" + it.State, Kind: CardItem, At: it.At, Theme: w.theme, ThemeTitle: w.title,
		Headline: it.Title, Repos: []string{it.Repo}, Private: private, Items: []Item{it},
	}
	c.Counts.add(it.State)
	c.Summary = progress(c.Counts, false)
	c.Why = why(w, c.Counts, short)
	return c
}
