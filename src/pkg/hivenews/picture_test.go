package hivenews

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"
	"time"
)

func wellFormed(t *testing.T, svg string) {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(svg))
	for {
		if _, err := d.Token(); err == io.EOF {
			return
		} else if err != nil {
			t.Fatalf("not well formed: %v\n%s", err, svg)
		}
	}
}

func pictureOf(t *testing.T, s Story) string {
	t.Helper()
	s.ID = "s"
	svg := Illustrate(Edition{Stories: []Story{s}}).Pictures["s"]
	wellFormed(t, svg)
	return svg
}

func TestPictureIsTheSameForTheSameStory(t *testing.T) {
	s := Story{Theme: ThemeFix, Repos: []string{"org/hive-docs"}, Counts: Counts{Merged: 3, Open: 1}}
	first := pictureOf(t, s)
	if again := pictureOf(t, s); again != first {
		t.Fatalf("two drawings differ:\n%s\n%s", first, again)
	}
	for _, want := range []string{`viewBox="0 0 320 120" width="320" height="120"`, `role="img"`, ">HD</text>", "3 finished · 1 being worked on"} {
		if !strings.Contains(first, want) {
			t.Errorf("missing %q in %s", want, first)
		}
	}
}

func TestEveryKindOfWorkHasItsOwnSign(t *testing.T) {
	var e Edition
	for _, th := range themes {
		e.Themes = append(e.Themes, ThemeSection{Theme: th.theme})
		e.Stories = append(e.Stories, Story{ID: th.theme, Theme: th.theme, Repos: []string{"org/app"}})
	}
	art := Illustrate(e)
	seen := map[string]string{}
	for _, th := range themes {
		sg, ok := signs[th.theme]
		if !ok {
			t.Fatalf("%s has no sign", th.theme)
		}
		if other := seen[sg.shapes]; other != "" {
			t.Errorf("%s and %s share a sign", other, th.theme)
		}
		seen[sg.shapes] = th.theme
		wellFormed(t, art.Signs[th.theme])
		wellFormed(t, art.Pictures[th.theme])
		if !strings.Contains(art.Signs[th.theme], sg.shapes) || !strings.Contains(art.Pictures[th.theme], sg.shapes) {
			t.Errorf("%s: heading and story do not use the same sign", th.theme)
		}
	}
}

func TestPictureAltTextSaysWhatItShows(t *testing.T) {
	got := pictureOf(t, Story{Theme: ThemeSecurity, Repos: []string{"org/app"}, Counts: Counts{Merged: 2, Open: 1, Reported: 1}})
	want := `aria-label="Safety: a shield and the initials of app (AP). A bar shows 2 finished, 1 being worked on and 1 reported."`
	if !strings.Contains(got, want) {
		t.Fatalf("alt text: want %s in %s", want, got)
	}
	if one := pictureOf(t, Story{Theme: ThemeDocs, Repos: []string{"org/app"}, Counts: Counts{Merged: 1}}); strings.Contains(one, "<rect") {
		t.Errorf("a single item has no numbers worth a chart: %s", one)
	}
}

func TestPictureOfAStoryFromSeveralProjects(t *testing.T) {
	got := pictureOf(t, Story{Theme: ThemeUpkeep, Repos: []string{"o/api", "o/web-ui", "o/cli", "o/docs", "o/ops"}, Counts: Counts{Merged: 5}})
	for _, want := range []string{">AP</text>", ">WU</text>", ">CL</text>", ">+2</text>", "api (AP), web-ui (WU), cli (CL) and 2 more."} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, ">DO</text>") {
		t.Errorf("only three badges are drawn: %s", got)
	}
}

func TestPictureEscapesNames(t *testing.T) {
	v := 1.0
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	got := pictureOf(t, Story{Theme: ThemeFix, Repos: []string{`o/"><script>x`}, Comparison: &Comparison{
		Measure: `<script>"`, Unit: "<s>", Before: &v, After: &v, From: day, To: day, Samples: 1, Source: "#1",
	}})
	if strings.Contains(got, "<script") || strings.Contains(got, "<s>") {
		t.Fatalf("text is not escaped: %s", got)
	}
}

func TestBeforeAndAfterNeedsBothValuesAndShowsItsSource(t *testing.T) {
	before, after := 40.0, 10.0
	c := Comparison{Measure: "Time to build", Unit: "minutes", Before: &before, After: &after,
		From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 1, 8, 0, 0, 0, 0, time.UTC), Samples: 12, Source: "the build check on #5"}
	s := Story{ID: "s", Theme: ThemeFix, Repos: []string{"o/app"}, Comparison: &c}
	art := Illustrate(Edition{Stories: []Story{s}})
	wellFormed(t, art.Pictures["s"])
	for _, want := range []string{">Before</text>", ">After</text>", `width="190"`, `width="48"`, "Bars compare Time to build: 40 minutes before and 10 minutes after."} {
		if !strings.Contains(art.Pictures["s"], want) {
			t.Errorf("missing %q in %s", want, art.Pictures["s"])
		}
	}
	want := "Time to build: 40 minutes before, 10 minutes after. From 2026-01-01 to 2026-01-08, 12 samples. Source: the build check on #5."
	if art.Sources["s"] != want {
		t.Errorf("source line = %q, want %q", art.Sources["s"], want)
	}
	c.Before = nil
	art = Illustrate(Edition{Stories: []Story{s}})
	if strings.Contains(art.Pictures["s"], "Before") || art.Sources["s"] != "" {
		t.Errorf("one value is not a comparison: %+v", art)
	}
}
