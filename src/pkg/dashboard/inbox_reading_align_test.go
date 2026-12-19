package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The Inbox reading pane starts at the first item card's top edge. That is a
// structural rule, not a margin: the list column's header (the sort/search
// controls plus the first date group heading) occupies grid row 1 and spans
// only the list column, the list column carries those rows through subgrid,
// and the reading pane is placed in row 2. Nothing here assumes a heading
// height or a fixed controls-row height, so a wrapped controls row or a list
// without date headings stays aligned, and the filtered empty state aligns
// with the list body where the first item would be.
func TestInboxReadingPaneAlignsWithFirstItem(t *testing.T) {
	cssRaw, err := os.ReadFile("static-src/css/inbox.css")
	if err != nil {
		t.Fatalf("reading static-src/css/inbox.css: %v", err)
	}
	jsRaw, err := os.ReadFile("static-src/js/inbox-folders.js")
	if err != nil {
		t.Fatalf("reading static-src/js/inbox-folders.js: %v", err)
	}
	css, js := string(cssRaw), string(jsRaw)

	mail := ruleWith(t, css, ".inbox-mail", "grid-template-rows:")
	if mail == "" {
		t.Fatal(".inbox-mail must declare its rows so the list and reading columns share one row boundary")
	}

	main := ruleWith(t, css, ".inbox-mail-main", "subgrid")
	if main == "" {
		t.Fatal(".inbox-mail-main must carry the list column's rows through subgrid")
	}
	if !strings.Contains(main, "grid-row: 1 / span 2") {
		t.Fatalf(".inbox-mail-main must span the header row and the item row:\n%s", main)
	}

	reading := ruleWith(t, css, ".inbox-mail:is(.has-reading, .has-reading-pane) .inbox-reading", "grid-row: 2")
	if reading == "" {
		t.Fatal("the reading pane must start in the list's item row, not the controls row")
	}
	for _, body := range cssRules(css, ".inbox-mail:is(.has-reading, .has-reading-pane) .inbox-reading") {
		if strings.Contains(body, "margin-top") || strings.Contains(body, "padding-top") {
			t.Fatalf("the reading pane alignment must not use an offset constant:\n%s", body)
		}
	}
	for _, body := range cssRules(css, ".inbox-reading") {
		if strings.Contains(body, "margin-top") {
			t.Fatalf("the reading pane must not carry a top offset:\n%s", body)
		}
	}

	// The list's header block carries the controls and the first date group
	// heading; the item list is its own second child, which is the row the
	// reading pane aligns to.
	list := funcBody(t, js, "inboxListHtml")
	for _, want := range []string{`'<div class="inbox-list-header'`, `'<div class="kb-fact-list inbox-list">'`, "inboxGroupedItemsHtmlParts(shown)"} {
		if !strings.Contains(list, want) {
			t.Fatalf("inboxListHtml must emit the header block and the item list as its two children (%q missing):\n%s", want, list)
		}
	}
	parts := funcBody(t, js, "inboxGroupedItemsHtmlParts")
	for _, want := range []string{"lead", "inbox-date-group"} {
		if !strings.Contains(parts, want) {
			t.Fatalf("inboxGroupedItemsHtmlParts must split the first date heading into the header (%q missing):\n%s", want, parts)
		}
	}
	if grouped := funcBody(t, js, "inboxGroupedItemsHtml"); !strings.Contains(grouped, "inboxGroupedItemsHtmlParts") {
		t.Fatalf("inboxGroupedItemsHtml must delegate to the split renderer:\n%s", grouped)
	}

	// The phone layout is single pane: the reading pane must not be squeezed
	// into a grid column beside a hidden list.
	if !strings.Contains(css, "@media (max-width: 720px)") || !strings.Contains(css, "grid-column: 1 / -1") {
		t.Fatal("a phone breakpoint must give the reading pane the full width")
	}
}

// cssRules returns every declaration block for an exact selector, in source
// order (a selector can appear inside a media query and again outside).
func cssRules(css, selector string) []string {
	re := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(selector) + `\s*\{([^}]*)\}`)
	var out []string
	for _, m := range re.FindAllStringSubmatch(css, -1) {
		out = append(out, m[1])
	}
	return out
}

func ruleWith(t *testing.T, css, selector, want string) string {
	t.Helper()
	rules := cssRules(css, selector)
	if len(rules) == 0 {
		t.Fatalf("CSS rule %q not found", selector)
	}
	for _, body := range rules {
		if strings.Contains(body, want) {
			return body
		}
	}
	return ""
}

// funcBody returns the source of a top-level "function name(...) { ... }".
func funcBody(t *testing.T, src, name string) string {
	t.Helper()
	start := strings.Index(src, "function "+name+"(")
	if start < 0 {
		t.Fatalf("function %s not found", name)
	}
	depth := 0
	for i := strings.Index(src[start:], "{") + start; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return src[start : i+1]
			}
		}
	}
	t.Fatalf("unbalanced function %s", name)
	return ""
}
