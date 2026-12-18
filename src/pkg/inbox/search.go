package inbox

import (
	"context"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Server-side Inbox search (hivecommons/hive#24422). It runs on the hive so
// it spans every folder and mailbox, not just the page the client loaded.
// The query grammar is Apple Mail's spirit: `from:`, `subject:`,
// `has:attachment`, `is:unread`, `in:<folder>`, `before:` and `after:`
// operators plus plain terms (double quotes group a phrase), matched
// case-insensitively against the title, excerpt, summary, sender, source
// and id. Trash is not searched: those items are on their way out.

// SearchQuery is one parsed search.
type SearchQuery struct {
	From         string
	Subject      string
	HasAttach    bool
	HasAttachSet bool
	Unread       bool
	UnreadSet    bool
	// Folder is a folder id or name; "inbox" means unfiled.
	Folder        string
	Before, After time.Time
	Terms         []string
}

// searchQueryTermRunes bounds one search term.
const searchQueryTermRunes = 200

// ParseSearchQuery splits a raw query into operators and plain terms.
func ParseSearchQuery(q string) SearchQuery {
	var out SearchQuery
	for _, tok := range splitSearchTokens(q) {
		val := ""
		op, rest, has := strings.Cut(tok, ":")
		if has {
			val = strings.Trim(rest, "\"")
		}
		switch {
		case !has:
			if tok != "" {
				out.Terms = append(out.Terms, truncateRunes(strings.ToLower(tok), searchQueryTermRunes))
			}
		case op == "from" && val != "":
			out.From = strings.ToLower(truncateRunes(val, searchQueryTermRunes))
		case op == "subject" && val != "":
			out.Subject = strings.ToLower(truncateRunes(val, searchQueryTermRunes))
		case op == "has" && (val == "attachment" || val == "attachments"):
			out.HasAttach, out.HasAttachSet = true, true
		case op == "is" && (val == "unread" || val == "read"):
			out.Unread, out.UnreadSet = val == "unread", true
		case op == "in" && val != "":
			out.Folder = truncateRunes(val, searchQueryTermRunes)
		case op == "before" && val != "":
			out.Before = parseSearchDate(val)
		case op == "after" && val != "":
			out.After = parseSearchDate(val)
		}
	}
	return out
}

// splitSearchTokens splits on spaces, keeping "quoted phrases" whole.
func splitSearchTokens(q string) []string {
	var out []string
	var b strings.Builder
	inQuote := false
	for _, r := range strings.TrimSpace(q) {
		switch {
		case r == '"':
			inQuote = !inQuote
			b.WriteRune(r)
		case (r == ' ' || r == '\t') && !inQuote:
			if b.Len() > 0 {
				out = append(out, b.String())
				b.Reset()
			}
		default:
			b.WriteRune(r)
		}
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	// A quoted phrase keeps its quotes through splitting; strip them for
	// operator values above and keep them out of plain terms here.
	for i, tok := range out {
		out[i] = strings.Trim(tok, "\"")
	}
	return out
}

// parseSearchDate reads an RFC3339 timestamp or a bare YYYY-MM-DD day
// (midnight UTC: before: the day excludes it, after: the day includes it).
func parseSearchDate(v string) time.Time {
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t.UTC()
	}
	if d, err := time.Parse("2006-01-02", v); err == nil {
		return d.UTC()
	}
	return time.Time{}
}

// itemHasAttachment reports whether the item carries a file: a mailed-in
// item or a dropped file. Audio alone is not an attachment.
func itemHasAttachment(it Item) bool {
	return it.Source == EmailType || it.Source == UploadType
}

// searchHaystack is the text plain terms match against.
func searchHaystack(it Item) string {
	return strings.ToLower(strings.Join([]string{it.Title, it.Excerpt, it.Summary, it.Sender, it.Source, it.ID, it.ThreadID}, "\n"))
}

// Matches reports whether one item satisfies the parsed query. fs, when
// non-nil, resolves folder names and memberships for in:.
func (q SearchQuery) Matches(it Item, fs *FolderStore, user string) bool {
	if q.From != "" && !strings.Contains(strings.ToLower(it.Sender), q.From) {
		return false
	}
	if q.Subject != "" && !strings.Contains(strings.ToLower(it.Title), q.Subject) {
		return false
	}
	if q.HasAttachSet && itemHasAttachment(it) != q.HasAttach {
		return false
	}
	if q.UnreadSet && it.Read == q.Unread {
		return false
	}
	if q.Folder != "" && !q.matchesFolder(it, fs, user) {
		return false
	}
	if !q.Before.IsZero() && (it.RecordedAt.IsZero() || !it.RecordedAt.Before(q.Before)) {
		return false
	}
	if !q.After.IsZero() && (it.RecordedAt.IsZero() || !it.RecordedAt.After(q.After)) {
		return false
	}
	hay := searchHaystack(it)
	for _, term := range q.Terms {
		if !strings.Contains(hay, term) {
			return false
		}
	}
	return true
}

// matchesFolder resolves in:<folder> by id, by name, or as "inbox" for
// unfiled items. A trashed item is in none of them: Trash is a mailbox,
// not a folder, so it never matches an in: term.
func (q SearchQuery) matchesFolder(it Item, fs *FolderStore, user string) bool {
	if it.Mailbox == MailboxTrash {
		return false
	}
	want := strings.ToLower(q.Folder)
	if want == "inbox" {
		return it.FolderID == ""
	}
	if fs == nil {
		return false
	}
	for _, f := range fs.Folders(user) {
		if f.ID == q.Folder || strings.ToLower(f.Name) == want {
			return it.FolderID == f.ID
		}
	}
	return false
}

// Search lists the items matching q for the identity, newest first, across
// every folder and mailbox except Trash.
func (s *Service) Search(ctx context.Context, user, q string) ([]Item, error) {
	return s.SearchVisible(ctx, user, q, Viewer{Identity: user, Role: config.RoleReadWrite})
}

// SearchVisible is Search with the requesting identity's viewer, so private
// items and private folders are enforced against live hive access.
func (s *Service) SearchVisible(ctx context.Context, user, q string, viewer Viewer) ([]Item, error) {
	items, err := s.Items(ctx)
	if err != nil && len(items) == 0 {
		return nil, err
	}
	fs := s.Folders()
	// Search never returns an item the viewer may not see: privacy and folder
	// visibility are applied before matching, so a hidden item is never
	// considered, counted or serialised.
	if fs != nil {
		fs.ApplyTo(items, user)
		fs.ApplyMailState(items, user)
		items = fs.VisibleItems(viewer, items)
	}
	query := ParseSearchQuery(q)
	out := make([]Item, 0, len(items))
	for _, it := range items {
		if it.Mailbox == MailboxTrash {
			continue
		}
		if query.Matches(it, fs, user) {
			out = append(out, it)
		}
	}
	return out, nil
}
