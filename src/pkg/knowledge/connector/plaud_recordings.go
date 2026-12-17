package connector

import (
	"context"
	"sort"
	"strings"
	"time"
)

// PlaudRecording is one recording as the Plaud MCP server lists it. ID is
// the Plaud file id, the same value written to the `plaud_file_id` fact attr.
type PlaudRecording struct {
	ID         string
	Title      string
	RecordedAt time.Time
	DurationMS int64
	Tags       []string
}

// PlaudContent is the rendered note and transcript of one recording.
type PlaudContent struct {
	Summary    string
	Transcript string
	// Highlights lists the moments flagged on the device, one "- mm:ss" line
	// each; empty when the button was never pressed.
	Highlights string
	// Pending is true when Plaud has produced neither a summary nor a
	// transcript yet (the recording was never transcribed in the app).
	Pending bool
}

// PlaudReader reads recordings straight from Plaud without going through
// the facts a sync writes. The plaud connector implements it.
type PlaudReader interface {
	// ListRecordings lists recent recordings, newest first.
	ListRecordings(ctx context.Context) ([]PlaudRecording, error)
	// ReadRecording returns the note and transcript of one recording.
	ReadRecording(ctx context.Context, id string) (PlaudContent, error)
}

var _ PlaudReader = (*plaudConnector)(nil)

// ListRecordings lists recordings within the connector's since_days window,
// capped at max_files, newest first.
func (c *plaudConnector) ListRecordings(ctx context.Context) ([]PlaudRecording, error) {
	client, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	since := c.now().Add(-time.Duration(c.scopeInt("since_days", plaudDefaultSinceDays)) * 24 * time.Hour)
	files, err := c.listFiles(ctx, client, since, c.scopeInt("max_files", plaudDefaultMaxFiles))
	if err != nil {
		return nil, err
	}
	var tags []string
	for _, t := range strings.Split(c.cfg.ScopeValue("tags"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}
	out := make([]PlaudRecording, 0, len(files))
	for _, f := range files {
		rec := PlaudRecording{ID: f.ID, Title: strings.TrimSpace(f.Name), RecordedAt: f.StartAt.UTC(), DurationMS: f.DurationMS, Tags: tags}
		// A recording with no start time (a just-recorded note the MCP has
		// not stamped yet) falls back to the file's real created time, then
		// its modified time. Never the sync time: that would fabricate
		// freshness; a recording with no real timestamp at all is dated
		// zero and the Inbox lists it as undated, last.
		if f.StartAt.IsZero() {
			rec.RecordedAt = f.CreatedAt.UTC()
		}
		if rec.RecordedAt.IsZero() {
			rec.RecordedAt = f.ModifiedAt.UTC()
		}
		if rec.Title == "" {
			rec.Title = "Plaud recording " + f.ID
		}
		out = append(out, rec)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].RecordedAt.After(out[j].RecordedAt) })
	return out, nil
}

// ReadRecording fetches the note, transcript and highlights of one
// recording. A recording without text is not an error: Pending is set.
func (c *plaudConnector) ReadRecording(ctx context.Context, id string) (PlaudContent, error) {
	client, err := c.dial(ctx)
	if err != nil {
		return PlaudContent{}, err
	}
	defer func() { _ = client.Close() }()
	content, err := c.fetchContent(ctx, client, id)
	if err != nil {
		return PlaudContent{}, err
	}
	return PlaudContent{
		Summary:    strings.TrimSpace(content.Summary),
		Transcript: strings.TrimSpace(content.Transcript),
		Highlights: strings.TrimSpace(content.Highlights),
		Pending:    content.Pending(),
	}, nil
}
