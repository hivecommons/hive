package hivenews

import (
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The pictures of Hive News (hivecommons/hive#28912) are drawn from an
// edition's own facts: no picture is fetched, nothing leaves the hive and no
// model is asked. They are drawn when an edition is served, so editions that
// are already published get them and the stored file is not changed. The same
// story always gives the same picture.
//
// Every shape is painted in currentColor and the parts of a chart differ by
// their fill and outline, never by colour alone, so a picture reads the same
// in dark, light and forced-colours mode.

// Comparison is a measurement taken before and after. A chart of it is drawn,
// and "How we know" is written, only when every part is recorded.
type Comparison struct {
	Measure string    `json:"measure"`
	Unit    string    `json:"unit,omitempty"`
	Before  *float64  `json:"before,omitempty"`
	After   *float64  `json:"after,omitempty"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Samples int       `json:"samples"`
	// Source names the items and the check or measurement the values are from.
	Source string `json:"source"`
}

func (c *Comparison) complete() bool {
	measured := func(v *float64) bool { return v != nil && *v >= 0 && !math.IsInf(*v, 0) }
	return c != nil && c.Measure != "" && c.Source != "" && c.Samples > 0 &&
		!c.From.IsZero() && !c.To.Before(c.From) && measured(c.Before) && measured(c.After)
}

func (c *Comparison) value(v float64) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if c.Unit != "" {
		s += " " + c.Unit
	}
	return s
}

// howWeKnow is the source line under a story with a comparison.
func (c *Comparison) howWeKnow() string {
	return fmt.Sprintf("%s: %s before, %s after. From %s to %s, %d %s. Source: %s.",
		c.Measure, c.value(*c.Before), c.value(*c.After), c.From.UTC().Format(DateLayout), c.To.UTC().Format(DateLayout),
		c.Samples, plural(c.Samples, "sample", "samples"), strings.TrimSuffix(c.Source, "."))
}

// Art is the pictures of one edition. The markup is safe to put in a page:
// every piece of text in it is escaped here.
type Art struct {
	// Pictures is each story's picture, by story id.
	Pictures map[string]string `json:"pictures"`
	// Signs is the sign beside each section heading, by theme.
	Signs map[string]string `json:"signs"`
	// Sources is the "How we know" line of each story that compares, by story id.
	Sources map[string]string `json:"sources,omitempty"`
}

// Illustrated is a copy of the edition with its pictures, ready to serve.
func (e Edition) Illustrated() *Edition {
	e.Art = Illustrate(e)
	return &e
}

// Illustrate draws the edition's pictures.
func Illustrate(e Edition) *Art {
	art := &Art{Pictures: map[string]string{}, Signs: map[string]string{}, Sources: map[string]string{}}
	for _, s := range e.Stories {
		art.Pictures[s.ID] = picture(s)
		if s.Comparison.complete() {
			art.Sources[s.ID] = s.Comparison.howWeKnow()
		}
	}
	for _, t := range e.Themes {
		art.Signs[t.Theme] = `<svg class="news-sign" viewBox="0 0 24 24" width="20" height="20" aria-hidden="true" focusable="false">` +
			strokes(signOf(t.Theme).shapes) + `</svg>`
	}
	return art
}

// sign is the drawing for one kind of work, on a 24 by 24 field.
type sign struct{ name, shapes string }

var signs = map[string]sign{
	ThemeBreaking: {"a warning triangle", `<path d="M12 3 22 20H2Z"/><path d="M12 10v4M12 17v.5"/>`},
	ThemeSecurity: {"a shield", `<path d="M12 3 20 6v6c0 5-3.5 8-8 9-4.5-1-8-4-8-9V6Z"/>`},
	ThemeFeature:  {"a star", `<path d="m12 3 2.6 5.6 6.1.7-4.5 4.2 1.2 6-5.4-3-5.4 3 1.2-6-4.5-4.2 6.1-.7Z"/>`},
	ThemeFix:      {"a wrench", `<path d="M15 4a5 5 0 0 0-5 6.5L4 16.5 7.5 20l6-6A5 5 0 0 0 20 9l-3 3-4-1-1-4 3-3Z"/>`},
	ThemeDocs:     {"an open book", `<path d="M12 6C9 4 6 4 3 5v14c3-1 6-1 9 1 3-2 6-2 9-1V5c-3-1-6-1-9 1Zv14"/>`},
	ThemeChecks:   {"a ticked box", `<path d="M4 4h16v16H4Z"/><path d="m8 12 3 3 5-6"/>`},
	ThemeUpkeep:   {"two turning arrows", `<path d="M19 9a8 8 0 0 0-14-2M5 3v4h4M5 15a8 8 0 0 0 14 2M19 21v-4h-4"/>`},
	ThemeRelease:  {"a parcel", `<path d="m12 3 9 5v8l-9 5-9-5V8Z"/><path d="m3 8 9 5 9-5M12 13v8"/>`},
	ThemeOther:    {"three dots", `<path d="M5 12h.5M12 12h.5M19 12h.5"/>`},
}

func signOf(theme string) sign {
	if s, ok := signs[theme]; ok {
		return s
	}
	return signs[ThemeOther]
}

func strokes(shapes string) string {
	return `<g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">` + shapes + `</g>`
}

const (
	// The picture's box. Its shape is the same for every story.
	pictureWidth, pictureHeight = 320, 120
	// maxBadges is how many projects get their initials drawn; the rest are
	// counted.
	maxBadges = 3
	// badgeStep is the distance between two badges' centres.
	badgeStep = 52
	// chartLeft and chartWidth place the bar of finished and open work.
	chartLeft, chartWidth = 8, 304
	// minSegment keeps a small part of a bar visible.
	minSegment = 6
	// compareWidth is the longest before or after bar.
	compareWidth = 190
)

// initials are up to two letters that stand for a project.
func initials(repo string) string {
	name := repo[strings.LastIndex(repo, "/")+1:]
	parts := strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	var out []rune
	switch {
	case len(parts) > 1:
		out = []rune{[]rune(parts[0])[0], []rune(parts[1])[0]}
	case len(parts) == 1:
		out = []rune(parts[0])
		out = out[:min(2, len(out))]
	default:
		return "?"
	}
	return strings.ToUpper(string(out))
}

func picture(s Story) string {
	var body strings.Builder
	var projects []string
	for i, repo := range s.Repos {
		if i == maxBadges {
			fmt.Fprintf(&body, `<text x="%d" y="42" font-size="16" fill="currentColor">+%d</text>`, 8+maxBadges*badgeStep, len(s.Repos)-maxBadges)
			projects = append(projects, fmt.Sprintf("%d more", len(s.Repos)-maxBadges))
			break
		}
		x, mark := 32+i*badgeStep, initials(repo)
		fmt.Fprintf(&body, `<circle cx="%d" cy="36" r="23" fill="none" stroke="currentColor" stroke-width="2"/>`+
			`<text x="%d" y="42" text-anchor="middle" font-size="17" font-weight="700" fill="currentColor">%s</text>`, x, x, html.EscapeString(mark))
		projects = append(projects, fmt.Sprintf("%s (%s)", repo[strings.LastIndex(repo, "/")+1:], mark))
	}
	drawn := signOf(s.Theme)
	fmt.Fprintf(&body, `<g transform="translate(250 6) scale(2.5)">%s</g>`, strokes(drawn.shapes))

	alt := themeOf(s.Theme).title + ": " + drawn.name + " and the initials of " + joinWords(projects) + "."
	switch c := s.Comparison; {
	case c.complete():
		compareChart(&body, c)
		alt += " Bars compare " + c.Measure + ": " + c.value(*c.Before) + " before and " + c.value(*c.After) + " after."
	case s.Counts.Total() > 1:
		alt += " A bar shows " + progressChart(&body, s.Counts) + "."
	}
	return fmt.Sprintf(`<svg class="news-picture" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="%s" focusable="false">%s</svg>`,
		pictureWidth, pictureHeight, pictureWidth, pictureHeight, html.EscapeString(alt), body.String())
}

// progressChart draws one bar split into finished (solid), open (outlined)
// and reported (dashed) work, writes the numbers under it and returns them.
func progressChart(b *strings.Builder, c Counts) string {
	type part struct {
		n           int
		words, look string
	}
	var parts []part
	for _, p := range []part{
		{c.Merged, "finished", `fill="currentColor"`},
		{c.Open, "being worked on", `fill="none"`},
		{c.Reported, "reported", `fill="none" stroke-dasharray="3 3"`},
	} {
		if p.n > 0 {
			parts = append(parts, p)
		}
	}
	var said []string
	x, left, total := chartLeft, chartWidth, c.Total()
	for i, p := range parts {
		w := left
		if rest := len(parts) - 1 - i; rest > 0 {
			w = min(max(chartWidth*p.n/total, minSegment), left-rest*minSegment)
		}
		fmt.Fprintf(b, `<rect x="%d" y="72" width="%d" height="16" stroke="currentColor" stroke-width="1.5" %s/>`, x, w, p.look)
		x, left = x+w, left-w
		said = append(said, strconv.Itoa(p.n)+" "+p.words)
	}
	fmt.Fprintf(b, `<text x="%d" y="108" font-size="14" fill="currentColor">%s</text>`, chartLeft, strings.Join(said, " · "))
	return joinWords(said)
}

// compareChart draws the value before (outlined) and after (solid).
func compareChart(b *strings.Builder, c *Comparison) {
	top := max(*c.Before, *c.After)
	for i, v := range []float64{*c.Before, *c.After} {
		label, look, w := "Before", "none", 0
		if i == 1 {
			label, look = "After", "currentColor"
		}
		if top > 0 {
			w = int(math.Round(compareWidth * (v / top)))
		}
		y := 70 + i*26
		fmt.Fprintf(b, `<text x="%d" y="%d" font-size="13" fill="currentColor">%s</text>`+
			`<rect x="62" y="%d" width="%d" height="16" fill="%s" stroke="currentColor" stroke-width="1.5"/>`+
			`<text x="%d" y="%d" font-size="13" fill="currentColor">%s</text>`,
			chartLeft, y+13, label, y, w, look, 68+w, y+13, html.EscapeString(c.value(v)))
	}
}
