package consolediag

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Header leads a dashboard download: which hive, which selection, which
// filters, and whether the result is complete.
type Header struct {
	Type         string        `json:"type"`
	Untrusted    string        `json:"untrusted_content"`
	Hive         string        `json:"hive"`
	Source       string        `json:"source"`
	Selectors    Selectors     `json:"selectors"`
	Window       Window        `json:"window"`
	Filters      Filters       `json:"filters"`
	Status       string        `json:"status"`
	Reason       string        `json:"reason,omitempty"`
	Complete     bool          `json:"complete"`
	Gaps         int           `json:"gap_records"`
	RetentionGap bool          `json:"retention_gap,omitempty"`
	ByteCapped   bool          `json:"byte_capped,omitempty"`
	CutLines     int           `json:"cut_lines,omitempty"`
	HasMore      bool          `json:"has_more"`
	NextCursor   string        `json:"next_cursor,omitempty"`
	ClientStates []ClientState `json:"client_states"`
	Redactions   []Redaction   `json:"redactions"`
	HiveNow      string        `json:"hive_now"`
}

// Filters echoes the non-selector filters of a read.
type Filters struct {
	Lines    int      `json:"lines"`
	MinLevel string   `json:"min_level,omitempty"`
	Include  string   `json:"include,omitempty"`
	Exclude  []string `json:"exclude,omitempty"`
	Cursor   string   `json:"cursor,omitempty"`
}

// HeaderOf builds the download header of one result.
func HeaderOf(hive string, q Query, res *Result) Header {
	return Header{
		Type: "contributor_console_download", Untrusted: res.Untrusted, Hive: hive, Source: res.Source,
		Selectors: res.Selectors, Window: res.Window,
		Filters: Filters{Lines: res.LinesApplied, MinLevel: res.MinLevel, Include: strings.TrimSpace(q.Include), Exclude: q.Exclude, Cursor: strings.TrimSpace(q.Cursor)},
		Status:  res.Status, Reason: res.Reason, Complete: res.Complete(), Gaps: res.GapCount,
		RetentionGap: res.RetentionGap || res.WindowBeforeOldestRetained, ByteCapped: res.ByteCapped, CutLines: res.CutLines,
		HasMore: res.HasMore, NextCursor: res.NextCursor, ClientStates: res.ClientStates, Redactions: res.Redactions,
		HiveNow: res.HiveNow,
	}
}

// WriteJSONL writes the header object, then one JSON object per line with
// its metadata, oldest first.
func WriteJSONL(w io.Writer, h Header, res *Result) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(h); err != nil {
		return err
	}
	for _, l := range res.Lines {
		if err := enc.Encode(l); err != nil {
			return err
		}
	}
	return nil
}

// WriteText writes a commented header, then one readable line per record,
// oldest first. Gap records read as a marker line.
func WriteText(w io.Writer, h Header, res *Result) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", h.Untrusted)
	fmt.Fprintf(&b, "# hive: %s\n", orNone(h.Hive))
	fmt.Fprintf(&b, "# source: %s\n", h.Source)
	fmt.Fprintf(&b, "# contributor: %s\n", orAll(h.Selectors.Contributor))
	fmt.Fprintf(&b, "# instance: %s  session: %s\n", orAll(h.Selectors.Instance), orAll(h.Selectors.Session))
	fmt.Fprintf(&b, "# task: %s\n", orAll(h.Selectors.Task))
	fmt.Fprintf(&b, "# window: %s .. %s\n", orNone(h.Window.Since), orNone(h.Window.Until))
	fmt.Fprintf(&b, "# filters: lines=%d min_level=%s include=%q exclude=%q cursor=%s\n", h.Filters.Lines, orNone(h.Filters.MinLevel), h.Filters.Include, h.Filters.Exclude, orNone(h.Filters.Cursor))
	fmt.Fprintf(&b, "# status: %s  complete: %t  gap_records: %d  retention_gap: %t  byte_capped: %t  cut_lines: %d  has_more: %t\n",
		h.Status, h.Complete, h.Gaps, h.RetentionGap, h.ByteCapped, h.CutLines, h.HasMore)
	if h.Reason != "" {
		fmt.Fprintf(&b, "# reason: %s\n", h.Reason)
	}
	if h.NextCursor != "" {
		fmt.Fprintf(&b, "# next_cursor: %s\n", h.NextCursor)
	}
	for _, c := range h.ClientStates {
		fmt.Fprintf(&b, "# client: %s instance=%s sharing=%s since=%s\n", c.Contributor, orNone(c.Instance), c.Sharing, c.Since.Format("2006-01-02T15:04:05Z07:00"))
	}
	for _, r := range h.Redactions {
		fmt.Fprintf(&b, "# redacted: %s x%d\n", r.Kind, r.Count)
	}
	fmt.Fprintf(&b, "# generated: %s\n", h.HiveNow)
	for _, l := range res.Lines {
		meta := fmt.Sprintf("%s %s inst=%s sess=%s task=%s %s/%s", l.Time, l.Contributor, orNone(l.Instance), orNone(l.Session), orNone(l.Task), orNone(l.Origin), orNone(l.Stream))
		if l.Kind == KindGap {
			fmt.Fprintf(&b, "%s [gap: %s, %d line(s) missing]\n", meta, l.GapReason, l.GapCount)
			continue
		}
		cut := ""
		if l.Cut {
			cut = fmt.Sprintf(" [cut from %d bytes]", l.FullBytes)
		}
		fmt.Fprintf(&b, "%s | %s%s\n", meta, l.Text, cut)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func orNone(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func orAll(s string) string {
	if s == "" {
		return "(all)"
	}
	return s
}
