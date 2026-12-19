package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TypePlaud is the connector type for Plaud voice-note recordings, read
// through the official (free) Plaud MCP server over stdio.
const TypePlaud = "plaud"

const (
	// plaudMCPVersion pins the @plaud-ai/mcp release the default command runs.
	// A floating @latest let 0.3.14's reply envelope break every sync
	// unreviewed (#18212), so the pin moves by hand, like the CLI pins in
	// docs/cli-pins.md: read the release notes on npm, bump this constant and
	// the dashboard placeholder (static-src/js/config-tabs.js KC_SCOPE_FIELDS
	// 'plaud' command), run the plaud_test.go envelope cases against a reply
	// from the new release, and mention the bump in docs/knowledge-connectors.md.
	// A user-set scope.command is never rewritten.
	plaudMCPVersion = "0.3.14"
	// plaudDefaultCommand launches the official Plaud MCP server at the
	// pinned version.
	plaudDefaultCommand = "npx -y @plaud-ai/mcp@" + plaudMCPVersion
	// plaudDefaultSinceDays bounds the first sync.
	plaudDefaultSinceDays = 30
	// plaudDefaultMaxFiles caps recordings fetched per sync.
	plaudDefaultMaxFiles = 200
	// plaudListPageSize is the list_files page size requested.
	plaudListPageSize = 50
	// plaudRelistOverlap re-lists this far behind the cursor so late
	// transcripts and edited summaries are picked up.
	plaudRelistOverlap = 24 * time.Hour
	// plaudLoginWindow is how long a login session stays alive to receive
	// the OAuth callback.
	plaudLoginWindow = 10 * time.Minute
	// plaudLoginReplyWait bounds how long Connect waits for the login tool
	// to answer before returning whatever URL has surfaced so far.
	plaudLoginReplyWait = 8 * time.Second
	// plaudHomeInherit keeps the hive process HOME for the MCP server.
	plaudHomeInherit = "inherit"
)

// plaudConnector syncs Plaud recordings: list_files → get_file (block
// inventory) → get_note / get_transcript for the blocks that exist → one page
// per recording. Scope keys: command, home, since_days, max_files,
// include_audio (also store the 24h audio link in the fact; on-demand
// playback in the Inbox never depends on it), query, tags. No
// auth.env/auth.file: Plaud's OAuth token lives in the MCP server's own store
// ($HOME/.plaud).
type plaudConnector struct {
	cfg      ConnectorConfig
	logger   *slog.Logger
	dial     mcpDialer
	now      func() time.Time
	stateDir string
	// home is the MCP server's HOME (token store); empty inherits the
	// process HOME.
	home string
	// callbackBase is where a pasted OAuth redirect is forwarded while a
	// login session is alive (the MCP server's fixed localhost listener).
	callbackBase string
	// vaultDir is where this connector's facts are written
	// (<KnowledgeDir>/connectors/<layer>); empty disables pending refetch.
	vaultDir string

	mu    sync.Mutex
	login *plaudLogin
	auth  AuthState
}

// plaudLogin is an in-flight OAuth login kept alive for the callback.
type plaudLogin struct {
	client mcpClient
	cancel context.CancelFunc
	result string
	done   chan struct{}
}

func newPlaudConnector(cfg ConnectorConfig, deps Deps) (Connector, error) {
	c := &plaudConnector{cfg: cfg, logger: deps.logger(), now: time.Now, stateDir: deps.StateDir}
	home := cfg.ScopeValue("home")
	switch {
	case home == plaudHomeInherit:
		home = ""
	case home == "" && deps.StateDir != "":
		home = filepath.Join(deps.StateDir, "home")
	}
	if _, err := ensureDir(home); err != nil {
		return nil, fmt.Errorf("plaud: %w", err)
	}
	command := cfg.ScopeValue("command")
	if command == "" {
		command = plaudDefaultCommand
	}
	c.dial = stdioMCPDialer(command, home)
	c.home = home
	c.callbackBase = plaudCallbackBase
	if deps.KnowledgeDir != "" && cfg.Layer != "" {
		c.vaultDir = filepath.Join(deps.KnowledgeDir, "connectors", cfg.Layer)
	}
	return c, nil
}

func (c *plaudConnector) Type() string { return TypePlaud }

// Validate checks the scope. Plaud never takes a hive-managed credential.
func (c *plaudConnector) Validate(cfg ConnectorConfig) error {
	if cfg.Auth.Configured() {
		return fmt.Errorf("plaud: auth.env/auth.file are not used; Plaud signs in through its own OAuth flow (Connect in the dashboard)")
	}
	if cmd := cfg.ScopeValue("command"); cmd != "" {
		if _, err := splitCommandLine(cmd); err != nil {
			return err
		}
	}
	if h := cfg.ScopeValue("home"); h != "" && h != plaudHomeInherit && !filepath.IsAbs(h) {
		return fmt.Errorf("plaud: scope.home must be an absolute path or %q", plaudHomeInherit)
	}
	for _, key := range []string{"since_days", "max_files"} {
		if v := cfg.ScopeValue(key); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return fmt.Errorf("plaud: scope.%s must be a positive integer", key)
			}
		}
	}
	if v := cfg.ScopeValue("include_audio"); v != "" {
		if _, err := strconv.ParseBool(v); err != nil {
			return fmt.Errorf("plaud: scope.include_audio must be true or false")
		}
	}
	return nil
}

func (c *plaudConnector) scopeInt(key string, def int) int {
	n, err := strconv.Atoi(c.cfg.ScopeValue(key))
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func (c *plaudConnector) includeAudio() bool {
	b, _ := strconv.ParseBool(c.cfg.ScopeValue("include_audio"))
	return b
}

// plaudCursor is the newest recording time seen, RFC3339.
func parsePlaudCursor(cur Cursor) time.Time {
	t, err := time.Parse(time.RFC3339, string(cur))
	if err != nil {
		return time.Time{}
	}
	return t
}

// Sync lists recordings created since the cursor (minus an overlap window)
// and emits one page per recording. The listing is incremental, so unlisted
// pages are never tombstoned.
func (c *plaudConnector) Sync(ctx context.Context, cur Cursor, emit func(Page) error) (Cursor, error) {
	client, err := c.dial(ctx)
	if err != nil {
		return cur, err
	}
	defer func() { _ = client.Close() }()

	since := parsePlaudCursor(cur)
	if since.IsZero() {
		since = c.now().Add(-time.Duration(c.scopeInt("since_days", plaudDefaultSinceDays)) * 24 * time.Hour)
	} else {
		since = since.Add(-plaudRelistOverlap)
	}
	reportProgress(ctx, func(p *Progress) { p.Phase = ProgressListing })
	files, err := c.listFiles(ctx, client, since, c.scopeInt("max_files", plaudDefaultMaxFiles))
	if err != nil {
		return cur, err
	}
	listed := make(map[string]bool, len(files))
	for _, f := range files {
		listed[f.ID] = true
	}
	// Recordings whose fact still has no text (not transcribed when last
	// seen) are re-read even when the listing window no longer covers them.
	files = append(files, c.pendingRefetch(listed)...)
	total := len(files)
	reportProgress(ctx, func(p *Progress) { p.Phase, p.ItemsTotal = ProgressFetching, total })
	newest := parsePlaudCursor(cur)
	var skipped []string
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return cur, err
		}
		title := progressTitle(plaudPageTitle(f))
		reportProgress(ctx, func(p *Progress) { p.Phase, p.Current = ProgressFetching, title })
		page, err := c.fetchPage(ctx, client, f)
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s: %v", f.ID, err))
			// Skipped recordings never reach emit, so count them here.
			reportProgress(ctx, func(p *Progress) { p.ItemsDone++ })
			continue
		}
		if err := emit(page); err != nil {
			return cur, err
		}
		if f.CreatedAt.After(newest) {
			newest = f.CreatedAt
		}
	}
	c.refreshAuth(ctx, client)
	next := cur
	if !newest.IsZero() {
		next = Cursor(newest.UTC().Format(time.RFC3339))
	}
	if len(skipped) > 0 {
		return next, &PartialError{Err: fmt.Errorf("plaud: %d recording(s) skipped: %s", len(skipped), strings.Join(skipped, "; "))}
	}
	return next, nil
}

// listFiles pages through list_files until a page is empty, repeats, or the
// cap is hit. Recordings older than since are dropped client-side as well,
// in case the server ignores date_from.
func (c *plaudConnector) listFiles(ctx context.Context, client mcpClient, since time.Time, maxFiles int) ([]plaudFile, error) {
	seen := map[string]bool{}
	var out []plaudFile
	for page := 1; len(out) < maxFiles; page++ {
		args := map[string]any{"page": page, "page_size": plaudListPageSize}
		if !since.IsZero() {
			args["date_from"] = since.UTC().Format("2006-01-02")
		}
		if q := c.cfg.ScopeValue("query"); q != "" {
			args["query"] = q
		}
		text, err := client.Call(ctx, "list_files", args)
		if err != nil {
			return nil, plaudAuthError(err)
		}
		files, err := decodePlaudFiles(text)
		if err != nil {
			return nil, err
		}
		added := 0
		for _, f := range files {
			if f.ID == "" || seen[f.ID] {
				continue
			}
			seen[f.ID] = true
			if !since.IsZero() && !f.CreatedAt.IsZero() && f.CreatedAt.Before(since) {
				continue
			}
			out = append(out, f)
			added++
			if len(out) >= maxFiles {
				break
			}
		}
		if added == 0 || len(files) < plaudListPageSize {
			break
		}
	}
	return out, nil
}

// fetchPage builds the knowledge page for one recording. A recording Plaud
// has not transcribed yet still becomes a page (so the Inbox lists it and the
// audio can be played) marked plaud_content: pending for later refetch.
func (c *plaudConnector) fetchPage(ctx context.Context, client mcpClient, f plaudFile) (Page, error) {
	content, err := c.fetchContent(ctx, client, f.ID)
	if err != nil {
		return Page{}, err
	}
	audioURL := ""
	if c.includeAudio() {
		audioURL = content.AudioURL
	}
	title := plaudPageTitle(f)
	recorded, recordedSource := plaudFileRecordedTime(f)
	var md strings.Builder
	fmt.Fprintf(&md, "# %s\n\n", title)
	if !recorded.IsZero() {
		fmt.Fprintf(&md, "- **Recorded:** %s\n", recorded.Format(time.RFC3339))
	}
	if f.DurationMS > 0 {
		fmt.Fprintf(&md, "- **Duration:** %s\n", (time.Duration(f.DurationMS) * time.Millisecond).Round(time.Second))
	}
	if audioURL != "" {
		fmt.Fprintf(&md, "- **Audio (24h link):** %s\n", audioURL)
	}
	md.WriteString("\n")
	if content.Pending() {
		md.WriteString("_" + PlaudPendingText + "_\n\n")
	}
	if s := strings.TrimSpace(content.Summary); s != "" {
		md.WriteString("## Summary (Plaud)\n\n")
		md.WriteString(s)
		md.WriteString("\n\n")
	}
	if t := strings.TrimSpace(content.Transcript); t != "" {
		md.WriteString("## Transcript\n\n")
		md.WriteString(t)
		md.WriteString("\n\n")
	}
	if h := strings.TrimSpace(content.Highlights); h != "" {
		md.WriteString("## Highlights\n\nMoments flagged with the device button:\n\n")
		md.WriteString(h)
		md.WriteString("\n")
	}
	attrs := map[string]string{"plaud_file_id": f.ID, plaudContentAttr: plaudContentReady}
	if content.Pending() {
		attrs[plaudContentAttr] = plaudContentPending
	}
	if f.DurationMS > 0 {
		attrs["duration_ms"] = strconv.FormatInt(f.DurationMS, 10)
	}
	// recorded_at carries whatever real time the file has (start, created,
	// modified, or the timestamp in the name), so the fact-backed Inbox item
	// is dated even when Plaud reports no start time for a note. Without it
	// the item falls back to the fact's synthesized time, which for a
	// time-less file is the sync time - fabricated freshness.
	if !recorded.IsZero() {
		attrs["recorded_at"] = recorded.Format(time.RFC3339)
		// The field the date came from, so a later sync that no longer
		// reports it keeps the date (FactWriter.preserveRecordedAt) and the
		// fact says where the date originated.
		attrs["recorded_at_source"] = recordedSource
	}
	if tags := c.cfg.ScopeValue("tags"); tags != "" {
		attrs["tags"] = tags
	}
	if f.Serial != "" {
		attrs["device_serial"] = f.Serial
	}
	updated := f.CreatedAt
	if f.StartAt.After(updated) {
		updated = f.StartAt
	}
	if updated.IsZero() {
		updated = recorded
	}
	return Page{
		ID:        f.ID,
		Title:     title,
		Markdown:  md.String(),
		UpdatedAt: updated,
		Path:      []string{"Plaud"},
		Attrs:     attrs,
	}, nil
}

// plaudNameTime parses a recording's display name as a timestamp. Plaud
// names a note the moment it was recorded ("2026-12-02 12:02:14") when the
// MCP payload carries no time fields for it, so the name is the only real
// signal left; it is used as the last resort, never in place of a field.
func plaudNameTime(name string) time.Time {
	name = strings.TrimSpace(name)
	if name == "" {
		return time.Time{}
	}
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, name); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// plaudFileRecordedAt is a file's real recorded time: its start time, then
// the file's created time, then its modified time, then (last resort, for a
// note whose payload carries none of them) the timestamp Plaud put in the
// name. Never the sync time: a file with no real timestamp anywhere stays
// zero, and the Inbox then dates it by the hive's own ingest time
// (pkg/inbox/dates.go), never as an undated item.
func plaudFileRecordedAt(f plaudFile) time.Time {
	t, _ := plaudFileRecordedTime(f)
	return t
}

// The plaudRecordedAt* values name where a recording's time came from, in
// the fact's attr_recorded_at_source. "name" is the weakest: Plaud never titled
// the note anything but the moment it was recorded, so a rename upstream
// erases the signal and the fact keeps the date it already had.
const (
	plaudRecordedAtStart    = "start"
	plaudRecordedAtCreated  = "created"
	plaudRecordedAtModified = "modified"
	plaudRecordedAtName     = "name"
)

// plaudFileRecordedTime is plaudFileRecordedAt plus the field the time came
// from. It is the same chain (start, created, modified, then the name), and
// a file with none of them returns the zero time and an empty source.
func plaudFileRecordedTime(f plaudFile) (time.Time, string) {
	switch {
	case !f.StartAt.IsZero():
		return f.StartAt.UTC(), plaudRecordedAtStart
	case !f.CreatedAt.IsZero():
		return f.CreatedAt.UTC(), plaudRecordedAtCreated
	case !f.ModifiedAt.IsZero():
		return f.ModifiedAt.UTC(), plaudRecordedAtModified
	default:
		if t := plaudNameTime(f.Name); !t.IsZero() {
			return t, plaudRecordedAtName
		}
		return time.Time{}, ""
	}
}

// plaudPageTitle is the fact title for one recording: its name, or a
// placeholder naming the file ID when Plaud has none.
func plaudPageTitle(f plaudFile) string {
	title := strings.TrimSpace(f.Name)
	if title == "" {
		title = "Plaud recording " + f.ID
	}
	return title
}

// plaudAuthError rewrites "not authenticated" tool errors into a hint that
// points at the dashboard Connect button.
func plaudAuthError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "401") || strings.Contains(msg, "not authenticated") || strings.Contains(msg, "unauthorized") || strings.Contains(msg, "login") {
		return fmt.Errorf("plaud: not connected — use Connect in the Knowledge → Integrations → Plaud card (%w)", err)
	}
	return err
}

// Attrs returned by the MCP server for one recording.
type plaudFile struct {
	ID        string
	Name      string
	CreatedAt time.Time
	StartAt   time.Time
	// ModifiedAt is the file's last change time, when the MCP reports one;
	// it is the last resort for sorting a recording whose start and created
	// times are both absent (a just-recorded note).
	ModifiedAt time.Time
	DurationMS int64
	Serial     string
}

// plaudEnvelopeMarker opens the wrapper @plaud-ai/mcp (0.3.14+) puts around
// every tool reply: a prose preamble, an <untrusted-user-data-…> tag, the JSON
// payload, and a closing tag AFTER the JSON. json.Unmarshal rejects that
// closing tag as trailing data, so every reply has to be decoded as "the first
// JSON value in the text".
const plaudEnvelopeMarker = "<untrusted-user-data"

// plaudJSONPayload returns the first JSON value found in a Plaud MCP reply,
// skipping any prose or envelope before it and ignoring anything after it. ok
// is false when no JSON value decodes anywhere in the text.
func plaudJSONPayload(text string) (raw any, ok bool) {
	text = strings.TrimSpace(text)
	for i := 0; i < len(text); i++ {
		if text[i] != '{' && text[i] != '[' {
			continue
		}
		var v any
		if err := json.NewDecoder(strings.NewReader(text[i:])).Decode(&v); err == nil {
			return v, true
		}
	}
	return nil, false
}

// plaudStructuredReply is plaudJSONPayload for replies that may legitimately
// be plain text (notes, transcripts): it only looks for JSON when the text is
// JSON to begin with or carries the MCP envelope, so prose never gets mined
// for a stray brace.
func plaudStructuredReply(text string) (raw any, ok bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, false
	}
	if !strings.HasPrefix(text, "{") && !strings.HasPrefix(text, "[") && !strings.Contains(text, plaudEnvelopeMarker) {
		return nil, false
	}
	return plaudJSONPayload(text)
}

// decodePlaudFiles accepts a JSON array of recordings, or an object wrapping
// one under files/items/data/results/recordings, with or without the MCP's
// prose/envelope around it.
func decodePlaudFiles(text string) ([]plaudFile, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	raw, ok := plaudJSONPayload(text)
	if !ok {
		return nil, fmt.Errorf("plaud: list_files returned non-JSON output: %s", firstLine(text))
	}
	var items []any
	switch v := raw.(type) {
	case []any:
		items = v
	case map[string]any:
		for _, key := range []string{"files", "items", "data", "results", "recordings"} {
			if arr, ok := v[key].([]any); ok {
				items = arr
				break
			}
		}
		if items == nil {
			if _, ok := v["id"]; ok {
				items = []any{v}
			}
		}
	}
	out := make([]plaudFile, 0, len(items))
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		f := plaudFile{
			ID:         plaudString(m, "id", "file_id"),
			Name:       plaudString(m, "name", "title", "filename"),
			Serial:     plaudString(m, "serial_number"),
			CreatedAt:  plaudTime(m, "created_at", "create_time"),
			StartAt:    plaudTime(m, "start_at", "start_time"),
			ModifiedAt: plaudTime(m, "modified_at", "update_time", "updated_at", "mtime"),
		}
		if d, ok := m["duration"].(float64); ok {
			f.DurationMS = int64(d)
		}
		if f.ID != "" {
			out = append(out, f)
		}
	}
	return out, nil
}

func plaudString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		case float64:
			return strconv.FormatInt(int64(v), 10)
		}
	}
	return ""
}

func plaudTime(m map[string]any, keys ...string) time.Time {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"} {
				if t, err := time.Parse(layout, strings.TrimSpace(v)); err == nil {
					return t
				}
			}
		case float64:
			// Epoch seconds or milliseconds.
			if v > 1e12 {
				return time.UnixMilli(int64(v)).UTC()
			}
			if v > 0 {
				return time.Unix(int64(v), 0).UTC()
			}
		}
	}
	return time.Time{}
}
