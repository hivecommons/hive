package hivenews

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// An RFC is a written proposal people discuss before any code is written. A
// reader can start one from one story or several (hivecommons/hive#28900).
// This file only names the stories and words the draft: nothing here files
// anything.

// ErrBadStoryRef is returned for a story reference this package cannot read.
var ErrBadStoryRef = errors.New("not a Hive News story")

const (
	storyRefSep = "|"
	// maxRFCTitleRunes keeps a drafted title inside what every code host and
	// the publish step accept, with room for a prefix.
	maxRFCTitleRunes = 150
)

// StoryRef names one story: the date of a stored edition, or the window of an
// edition a reader picked, and the story's id in it. Made is when that
// edition was made: an on-demand edition is built again to be read, and Made
// is the clock it was built with, so a later reading gets the same edition.
type StoryRef struct {
	Date       string
	Start, End time.Time
	Made       time.Time
	ID         string
}

// OnDemand reports whether the story is in an edition that is not stored.
func (r StoryRef) OnDemand() bool { return r.Date == "" }

// ParseStoryRef reads "2026-12-30|story-id", or "start|end|story-id" with
// RFC 3339 times for an on-demand edition, optionally followed by a third
// time: "start|end|made|story-id", the moment the reader's edition was made.
func ParseStoryRef(s string) (StoryRef, error) {
	part := strings.Split(s, storyRefSep)
	id := part[len(part)-1]
	if id == "" || slug(id) == "" {
		return StoryRef{}, ErrBadStoryRef
	}
	switch len(part) {
	case 2:
		if _, err := time.Parse(DateLayout, part[0]); err != nil {
			return StoryRef{}, ErrBadStoryRef
		}
		return StoryRef{Date: part[0], ID: id}, nil
	case 3:
		start, errStart := time.Parse(time.RFC3339Nano, part[0])
		end, errEnd := time.Parse(time.RFC3339Nano, part[1])
		if errStart != nil || errEnd != nil || !end.After(start) {
			return StoryRef{}, ErrBadStoryRef
		}
		return StoryRef{Start: start, End: end, ID: id}, nil
	case 4:
		start, errStart := time.Parse(time.RFC3339Nano, part[0])
		end, errEnd := time.Parse(time.RFC3339Nano, part[1])
		made, errMade := time.Parse(time.RFC3339Nano, part[2])
		if errStart != nil || errEnd != nil || errMade != nil || !end.After(start) {
			return StoryRef{}, ErrBadStoryRef
		}
		return StoryRef{Start: start, End: end, Made: made, ID: id}, nil
	}
	return StoryRef{}, ErrBadStoryRef
}

// RFCStory is a story with the edition it was read in.
type RFCStory struct {
	Edition Edition
	Story   Story
}

// Find returns the story of e with this id.
func (e Edition) Find(id string) (Story, bool) {
	i := slices.IndexFunc(e.Stories, func(s Story) bool { return s.ID == id })
	if i < 0 {
		return Story{}, false
	}
	return e.Stories[i], true
}

// RFCDraft is the text a person starts from.
type RFCDraft struct {
	Title string
	Body  string
}

// DraftRFC words a draft from the stories. It holds only what the stories
// say: the proposal itself is left for the person to write. The caller leaves
// out the stories the target repository must not show.
func DraftRFC(stories []RFCStory) RFCDraft {
	var d RFCDraft
	if len(stories) > 0 {
		d.Title = "RFC: " + rfcText(stories[0].Story.Headline)
		if n := len(stories) - 1; n > 0 {
			suffix := fmt.Sprintf(" (and %d more)", n)
			d.Title = cutRunes(d.Title, maxRFCTitleRunes-len(suffix)) + suffix
		}
		d.Title = cutRunes(d.Title, maxRFCTitleRunes)
	}
	var b strings.Builder
	b.WriteString("## The problem\n\n")
	if len(stories) == 0 {
		b.WriteString("Say what is wrong or missing, and for whom.\n\n")
	}
	for _, s := range stories {
		fmt.Fprintf(&b, "**%s**\n\n%s\n\nWhy it matters: %s\n\n", rfcText(s.Story.Headline), rfcText(s.Story.Summary), rfcText(s.Story.Why))
	}
	for _, part := range []struct {
		title string
		state []string
	}{
		{"What was already done", []string{StateMerged}},
		{"Still open", []string{StateOpen, StateReported}},
	} {
		if lines := rfcItems(stories, part.state); len(lines) > 0 {
			b.WriteString("## " + part.title + "\n\n" + strings.Join(lines, "\n") + "\n\n")
		}
	}
	b.WriteString("## Proposal\n\nNot written yet. Say what should change.\n\n")
	b.WriteString("## Open questions\n\nNot written yet. Say what people should decide.\n")
	if len(stories) > 0 {
		b.WriteString("\n## Where this comes from\n\nThis RFC was started from Hive News, the hive's daily summary of the work:\n\n")
		for _, s := range stories {
			fmt.Fprintf(&b, "- %s: %s\n", rfcEdition(s.Edition), rfcText(s.Story.Headline))
		}
	}
	d.Body = b.String()
	return d
}

func rfcEdition(e Edition) string {
	if !e.OnDemand {
		return "Edition of " + e.Date
	}
	const minute = "2006-01-02 15:04"
	return "Edition made for " + e.Start.UTC().Format(minute) + " to " + e.End.UTC().Format(minute) + " UTC"
}

// rfcItems lists each item in one of the states once, with its link.
func rfcItems(stories []RFCStory, states []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range stories {
		for _, it := range s.Story.Items {
			key := itemKey(it)
			if !slices.Contains(states, it.State) || seen[key] {
				continue
			}
			seen[key] = true
			ref := itemRef(it)
			if webLink(it.URL) {
				ref = "[" + ref + "](" + it.URL + ")"
			}
			out = append(out, "- "+ref+": "+rfcText(it.Title))
		}
	}
	return out
}

func webLink(u string) bool {
	return (strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")) && !strings.ContainsAny(u, " \t\r\n()<>")
}

// NamesItemOf reports whether text names an issue or pull request of the
// story, by its reference or its link.
func NamesItemOf(text string, s Story) bool {
	text = strings.ToLower(text)
	for _, it := range s.Items {
		if holdsWhole(text, strings.ToLower(itemRef(it))) || it.URL != "" && holdsWhole(text, strings.ToLower(it.URL)) {
			return true
		}
	}
	return false
}

// holdsWhole finds needle where no digit follows it: #1 is not in #12.
func holdsWhole(text, needle string) bool {
	for {
		i := strings.Index(text, needle)
		if i < 0 {
			return false
		}
		text = text[i+len(needle):]
		if text == "" || text[0] < '0' || text[0] > '9' {
			return true
		}
	}
}

// rfcText is text from the work as one line of Markdown prose. Titles are
// written by many people, so they cannot open a link or an HTML tag.
func rfcText(s string) string {
	return strings.NewReplacer("<", "&lt;", "[", `\[`).Replace(strings.Join(strings.Fields(s), " "))
}

func cutRunes(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return strings.TrimSpace(string(r[:limit-1])) + "…"
}
