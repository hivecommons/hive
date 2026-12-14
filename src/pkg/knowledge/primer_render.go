package knowledge

import (
	"fmt"
	"strings"
)

// Primer render caps. MaxFacts bounds how many facts a kick may receive; these
// bound how many bytes. The pattern is the code map's (CodeMapCaps): entries
// are dropped whole at a boundary, never clipped mid-body, and the render says
// so. Override with knowledge.primer.max_bytes.
const (
	// DefaultPrimerMaxBytes is the rendered-prompt cap when
	// PrimerConfig.MaxBytes is zero. The 2026-10 token-usage review (#12124)
	// set 4 KiB; on hive's own spoke that dropped 15 of 25 primed facts per
	// kick once the knowledge dir was indexed, so 8 KiB keeps most of the
	// max_facts budget while staying small next to the issue/PR lists.
	DefaultPrimerMaxBytes = 8192
	// primerMinBytes is the floor a configured cap is raised to, so a typo
	// cannot produce a primer that is nothing but its own marker.
	primerMinBytes = 512
	// primerFooterReserve keeps room for the final "omitted" marker so the
	// render never exceeds the cap.
	primerFooterReserve = 96

	primerHeader      = "# Relevant Knowledge\n\n"
	primerHintsHeader = "## Available Documentation\n\n"
	// primerAgedHeader introduces the entries the primer did not give as fact
	// because they are past knowledge.primer.max_age_days (#23961).
	primerAgedHeader = "## Due for re-verification\n\n" +
		"These entries matched but were last verified too long ago to be given as fact. " +
		"Confirm one against the current code before relying on it:\n\n"
)

// PrimerTruncatedMarker prefixes the line that reports facts dropped by the
// byte cap. It is the same marker the code map uses, so one grep finds every
// bounded primer in a kick.
const PrimerTruncatedMarker = CodeMapTruncatedMarker

// PrimerOmitted reports what a Render left out.
type PrimerOmitted struct {
	Facts int
	Hints int
	Bytes int
	// Collapsed counts near-duplicate facts the primer folded into a
	// higher-ranked representative before the render (#22340).
	Collapsed int
}

// Any reports whether the size cap dropped anything. A collapsed count alone
// is not a drop — it is reported in the same marker but does not mean bytes
// were lost.
func (o PrimerOmitted) Any() bool { return o.Facts > 0 || o.Hints > 0 }

// markerWorthy reports whether the render should emit the omission marker:
// a drop, a collapse, or both.
func (o PrimerOmitted) markerWorthy() bool { return o.Any() || o.Collapsed > 0 }

func primerTruncLine(o PrimerOmitted) string {
	var what []string
	if o.Facts > 0 {
		what = append(what, fmt.Sprintf("%d facts", o.Facts))
	}
	if o.Hints > 0 {
		what = append(what, fmt.Sprintf("%d hints", o.Hints))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n_%s %s", PrimerTruncatedMarker, strings.Join(what, ", "))
	if len(what) > 0 {
		fmt.Fprintf(&b, " / %d bytes omitted (size cap)", o.Bytes)
		if o.Collapsed > 0 {
			b.WriteString("; ")
		}
	}
	if o.Collapsed > 0 {
		fmt.Fprintf(&b, "%d near-duplicates collapsed", o.Collapsed)
	}
	b.WriteString("._\n")
	return b.String()
}

func primerMaxBytes(n int) int {
	if n <= 0 {
		n = DefaultPrimerMaxBytes
	}
	if n < primerMinBytes {
		n = primerMinBytes
	}
	return n
}

// Render is FormatForPrompt with the truncation report. Facts are visited in
// the order the primer ranked them (type priority, then confidence), grouped
// under a heading per type, and each is kept only if its whole rendered entry
// fits the remaining budget; one that does not fit is dropped whole and later,
// smaller facts are still considered, so a single long fact cannot suppress
// everything ranked after it. Hints follow the same rule. When anything was
// dropped the output ends with a one-line marker naming the counts, so a
// reader of the kick knows the primer was bounded rather than exhaustive.
func (pk *PrimedKnowledge) Render() (string, PrimerOmitted) {
	omitted := PrimerOmitted{Collapsed: pk.Collapsed}
	pk.rendered = nil
	if len(pk.Facts) == 0 && len(pk.Aged) == 0 {
		return "", omitted
	}

	remaining := primerMaxBytes(pk.MaxBytes) - len(primerHeader) - primerFooterReserve

	typeOrder := []string{}
	typeSections := map[string][]Fact{}
	for _, f := range pk.Facts {
		key := string(f.Type)
		if _, exists := typeSections[key]; !exists {
			typeOrder = append(typeOrder, key)
		}
		typeSections[key] = append(typeSections[key], f)
	}

	var b strings.Builder
	b.WriteString(primerHeader)
	for _, typ := range typeOrder {
		heading := "## " + typ + "\n\n"
		headingWritten := false
		for _, f := range typeSections[typ] {
			entry := renderPrimerFact(f)
			need := len(entry)
			if !headingWritten {
				need += len(heading)
			}
			if need > remaining {
				omitted.Facts++
				omitted.Bytes += len(entry)
				continue
			}
			if !headingWritten {
				b.WriteString(heading)
				headingWritten = true
			}
			b.WriteString(entry)
			pk.rendered = append(pk.rendered, f.Slug)
			remaining -= need
		}
	}

	remaining = renderAgedFacts(&b, pk.Aged, remaining)

	if len(pk.Hints) > 0 {
		headingWritten := false
		for _, hint := range pk.Hints {
			line := "- " + hint + "\n"
			need := len(line)
			if !headingWritten {
				need += len(primerHintsHeader) + 1
			}
			if need > remaining {
				omitted.Hints++
				omitted.Bytes += len(line)
				continue
			}
			if !headingWritten {
				b.WriteString(primerHintsHeader)
				headingWritten = true
			}
			b.WriteString(line)
			remaining -= need
		}
		if headingWritten {
			b.WriteString("\n")
		}
	}

	if omitted.markerWorthy() {
		b.WriteString(primerTruncLine(omitted))
	}
	return b.String(), omitted
}

// renderAgedFacts lists aged facts by id, title and last-verified date under
// primerAgedHeader. A line that does not fit the remaining budget is skipped;
// the list is a pointer for re-verification, not knowledge, so it never
// displays a fact's body. It returns the budget left.
func renderAgedFacts(b *strings.Builder, aged []Fact, remaining int) int {
	headingWritten := false
	for _, f := range aged {
		line := "- `" + f.Slug + "`: " + f.Title
		if at := FreshAt(f); !at.IsZero() {
			line += " (last verified " + at.UTC().Format("2006-01-02") + ")"
		}
		line += "\n"
		need := len(line)
		if !headingWritten {
			need += len(primerAgedHeader) + 1
		}
		if need > remaining {
			continue
		}
		if !headingWritten {
			b.WriteString(primerAgedHeader)
			headingWritten = true
		}
		b.WriteString(line)
		remaining -= need
	}
	if headingWritten {
		b.WriteString("\n")
	}
	return remaining
}

// renderPrimerFact renders one fact as a list entry: title, a "(draft)"
// marker for uncurated facts (#17076), optional confidence and source, then
// the body indented beneath it.
func renderPrimerFact(f Fact) string {
	var b strings.Builder
	b.WriteString("- **" + f.Title + "**")
	if f.EffectiveState() == StateDraft {
		b.WriteString(" (draft)")
	}
	if f.ConfidenceScored && f.Confidence < 1.0 {
		b.WriteString(" (confidence: " + formatConfidence(f.Confidence) + ")")
	}
	if docURL := factDocURL(f); docURL != "" {
		b.WriteString(" (source: " + docURL + ")")
	}
	b.WriteString("\n  " + f.Body + "\n\n")
	return b.String()
}
