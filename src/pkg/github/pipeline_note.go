package github

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Pipeline note (hivecommons/hive#23629 follow-up).
//
// A consolidation PR is one PR for many decomposed children, but its body only
// carried the hidden credit marker: a reviewer had to open the child issues to
// see who decomposed and who consolidated. When a PR body is marked with the
// consolidator credit, the watcher appends one visible section built from the
// same marker and the Fixes lines the body already holds. The section is
// display-only: it changes no label, check or merge decision, and an ordinary
// PR body is returned unchanged.
const (
	pipelineNoteMarker  = "<!-- hive:pipeline-note -->"
	pipelineNoteHeading = "### Pipeline"
)

var pipelineFixRefRe = regexp.MustCompile(`(?im)^\s*(?:fixes|closes|resolves)\s*:?\s*(#\d+(?:\s*,\s*#\d+)*)`)

// WithPipelineNote returns body with the visible pipeline section appended
// when it carries the consolidator credit. It is idempotent: a body that
// already has the section is returned unchanged.
func WithPipelineNote(body string) string {
	if strings.Contains(body, pipelineNoteMarker) {
		return body
	}
	credits := ParseCreditMarker(body)
	consolidator, filer, filerRole := "", "", ""
	for _, credit := range credits {
		role, who, _ := strings.Cut(credit, ":")
		switch role {
		case CreditConsolidator:
			if consolidator == "" {
				consolidator = who
			}
		case CreditDecomposer, CreditSpektacular:
			if filer == "" {
				filer, filerRole = who, role
			}
		}
	}
	if consolidator == "" {
		return body
	}
	if filerRole == "" {
		filerRole = CreditDecomposer
	}
	children := pipelineChildRefs(body)
	if len(children) == 0 {
		return body
	}

	var b strings.Builder
	b.WriteString(pipelineNoteMarker)
	b.WriteString("\n")
	b.WriteString(pipelineNoteHeading)
	b.WriteString("\n\n")
	b.WriteString("- consolidated by " + CreditConsolidator + ": " + nonEmpty(consolidator, "bundle"))
	b.WriteString("\n")
	b.WriteString("- child issues: " + strings.Join(children, ", "))
	b.WriteString("\n")
	filed := "- filed by " + filerRole
	if filer != "" {
		filed += " " + filer
	}
	b.WriteString(filed)
	b.WriteString("\n")

	body = strings.TrimRight(body, "\n")
	if body == "" {
		return b.String()
	}
	return body + "\n\n" + b.String()
}

// pipelineChildRefs returns the issue references the body's closing keywords
// name, in order, one "#N" each.
func pipelineChildRefs(body string) []string {
	var out []string
	seen := map[int]bool{}
	for _, m := range pipelineFixRefRe.FindAllStringSubmatch(body, -1) {
		for _, part := range strings.Split(m[1], ",") {
			n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "#")))
			if err != nil || n <= 0 || seen[n] {
				continue
			}
			seen[n] = true
			out = append(out, fmt.Sprintf("#%d", n))
		}
	}
	return out
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}
