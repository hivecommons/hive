package knowledge

import "strings"

// sanitizeFrontmatterValue makes a string safe to embed as a single scalar
// value in the hand-rolled YAML frontmatter written by the vault fact
// writers. parseObsidianFile terminates frontmatter at the FIRST "\n---" and
// matches keys by line prefix, so any embedded newline lets the value inject
// forged frontmatter lines (e.g. "confidence: 0.99") or truncate the block,
// discarding the legitimate metadata written after it (issue #7688).
//
// Carriage returns are stripped and newlines collapsed to a single space;
// the result is always a single line.
func sanitizeFrontmatterValue(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return strings.TrimSpace(s)
	}
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

// normalizeFactText returns a fact file's text as the frontmatter reader and
// writer expect it: without a leading UTF-8 byte order mark and with CRLF line
// endings turned into LF. Windows editors save both forms, and either one
// hides the opening "---\n" from the parser. The frontmatter then goes unread:
// the fact loads with the default type and state (an approved pattern, which
// the public knowledge endpoint serves) and with the frontmatter text in its
// body. Both parseObsidianFileDetailed and upsertFrontmatter start from this
// text, so a file's line endings never decide whether its frontmatter is
// found, and a lifecycle write updates the file's own block instead of adding
// a second one above it.
func normalizeFactText(content string) string {
	return strings.ReplaceAll(strings.TrimPrefix(content, "\uFEFF"), "\r\n", "\n")
}

// sanitizeFrontmatterList sanitizes each entry and joins them for embedding
// inside a "[a, b, c]" inline frontmatter list. Commas inside an entry are
// replaced so one entry cannot smuggle additional list items.
func sanitizeFrontmatterList(items []string) string {
	cleaned := make([]string, 0, len(items))
	for _, it := range items {
		v := strings.ReplaceAll(sanitizeFrontmatterValue(it), ",", " ")
		v = strings.TrimSpace(v)
		if v != "" {
			cleaned = append(cleaned, v)
		}
	}
	return strings.Join(cleaned, ", ")
}
