package dashboard

import (
	"context"
	"net/url"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/spekmarker"
)

// Session file links (hivecommons/hive#23936). A Spek plan keeps its
// technical detail in files under .spektacular/ on the session's
// hive-session/<id> branch, and the RFC and its tasks name them as plain
// paths, which a contributor reading a child issue cannot open without that
// branch checked out. A publish therefore turns each such path that exists
// on the pushed branch into a GitHub link to that file, in the RFC body, in
// each child body and in each planned task (body and acceptance), so the
// children the release files later carry the links too.
//
// The link targets the session record's workspace repository (the publish
// repository, never one read from the text) at the pushed commit when the
// publish pushed, otherwise at the session branch. A path is linked only
// when GitHub reports it exists at that ref; any other path, a path inside a
// fenced block, inside a longer inline code span, inside an HTML comment, or
// already part of a link is left exactly as written. The rewrite is
// idempotent, and plan comparisons ignore it (sessionPlansEqual), so
// re-publishing the same plan from a newer commit still reuses the issues
// an earlier publish filed.

// sessionPublishMaxLinkedPaths bounds the distinct paths one publish checks
// (one GitHub read each); later paths stay plain text.
const sessionPublishMaxLinkedPaths = 40

// sessionFilePathPattern matches a candidate path under .spektacular/.
var sessionFilePathPattern = regexp.MustCompile(`(?:\./)?\.spektacular/[A-Za-z0-9._\-/]+`)

// sessionFileLinkPattern matches a markdown link whose text is a path,
// optionally in one inline code span, so linked text can be compared as the
// plain text it was written as.
var sessionFileLinkPattern = regexp.MustCompile("\\[(`?)([^\\]`\\s]+)(`?)\\]\\((https://github\\.com/[^)\\s]+)\\)")

// sessionFileRef is the commit or branch a publish links the session's files
// at. A distinct type so it cannot be passed where a repository or session ID
// is expected.
type sessionFileRef string

// sessionFileLinker links the session file paths it found on the pushed ref.
type sessionFileLinker struct {
	repo   string
	ref    sessionFileRef
	exists map[string]bool
}

// sessionFilePath is the repository path a candidate match names (without a
// leading ./ or a trailing /), or "" when it is not one this publish links.
func sessionFilePath(match string) string {
	p := strings.TrimSuffix(strings.TrimPrefix(match, "./"), "/")
	if !strings.HasPrefix(p, ".spektacular/") || len(p) == len(".spektacular/") {
		return ""
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == ".." || seg == "." {
			return ""
		}
	}
	return p
}

// trimSessionFileMatch drops sentence punctuation a path match swallowed.
func trimSessionFileMatch(match string) string {
	return strings.TrimRight(match, ".")
}

// newSessionFileLinker checks which session file paths named in texts exist
// in repo at ref, with gh, and returns a linker for those. An unreadable
// check leaves that path plain: a link must never be broken.
func (s *Server) newSessionFileLinker(ctx context.Context, gh sessionPublishClient, repo string, ref sessionFileRef, texts []string) sessionFileLinker {
	l := sessionFileLinker{repo: repo, ref: ref, exists: map[string]bool{}}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.TrimSpace(string(ref)) == "" {
		return l
	}
	checked := map[string]bool{}
	for _, text := range texts {
		for _, m := range sessionFilePathPattern.FindAllString(text, -1) {
			p := sessionFilePath(trimSessionFileMatch(m))
			if p == "" || checked[p] {
				continue
			}
			if len(checked) >= sessionPublishMaxLinkedPaths {
				return l
			}
			checked[p] = true
			found, err := gh.PathExistsAtRef(ctx, owner, name, p, string(ref))
			if err != nil {
				if s.logger != nil {
					s.logger.Warn("sessions: publish left a session file path unlinked", "repo", repo, "ref", ref, "path", p, "error", err)
				}
				continue
			}
			if found {
				l.exists[p] = true
			}
		}
	}
	return l
}

// url is the GitHub link to repository path p at the linker's ref.
func (l sessionFileLinker) url(p string) string {
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return "https://github.com/" + l.repo + "/blob/" + string(l.ref) + "/" + strings.Join(segs, "/")
}

// link rewrites every linkable path in text; text without one comes back
// unchanged.
func (l sessionFileLinker) link(text string) string {
	if len(l.exists) == 0 || !strings.Contains(text, ".spektacular/") {
		return text
	}
	lines := strings.Split(text, "\n")
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || strings.Contains(line, "<!--") {
			continue
		}
		lines[i] = l.linkLine(line)
	}
	return strings.Join(lines, "\n")
}

// linkLine links the paths of one line: in plain text, and an inline code
// span that holds exactly one path. Odd parts of the split are code spans.
func (l sessionFileLinker) linkLine(line string) string {
	if !strings.Contains(line, ".spektacular/") {
		return line
	}
	parts := strings.Split(line, "`")
	if len(parts)%2 == 0 {
		// An unmatched backtick: leave the line alone rather than guess
		// where code starts.
		return line
	}
	var b strings.Builder
	for i, part := range parts {
		if i%2 == 0 {
			b.WriteString(l.linkPlain(part))
			continue
		}
		p := sessionFilePath(part)
		before, after := parts[i-1], parts[i+1]
		if p != "" && part == strings.TrimSpace(part) && l.exists[p] && !strings.HasSuffix(before, "[") && !strings.HasPrefix(after, "](") {
			b.WriteString("[`" + part + "`](" + l.url(p) + ")")
			continue
		}
		b.WriteString("`" + part + "`")
	}
	return b.String()
}

// linkPlain links the paths of text outside code, leaving one that is
// already a link's text or part of a URL.
func (l sessionFileLinker) linkPlain(text string) string {
	locs := sessionFilePathPattern.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		start := loc[0]
		match := trimSessionFileMatch(text[start:loc[1]])
		end := start + len(match)
		p := sessionFilePath(match)
		before, after := text[:start], text[end:]
		if p == "" || !l.exists[p] || strings.HasSuffix(before, "/") || strings.HasSuffix(before, "](") || strings.HasSuffix(before, "[") || strings.HasPrefix(after, "](") {
			continue
		}
		b.WriteString(text[last:start])
		b.WriteString("[" + match + "](" + l.url(p) + ")")
		last = end
	}
	b.WriteString(text[last:])
	return b.String()
}

// linkPlan links the plan's RFC body, children and tasks. When the linked
// RFC and plan would no longer fit sessionPublishMaxRFCWithPlanBytes, or a
// linked child body sessionPublishMaxBodyBytes, that text stays as written.
func (l sessionFileLinker) linkPlan(plan sessionPublishPlan) sessionPublishPlan {
	if len(l.exists) == 0 {
		return plan
	}
	out := plan
	rfcBody := l.link(plan.RFC.Body)
	if len(plan.Tasks) > 0 {
		tasks := mapSessionPlanText(plan.Tasks, l.link)
		block, err := spekmarker.FormatPlan(tasks)
		if err != nil || len(rfcBody)+2+len(block) > sessionPublishMaxRFCWithPlanBytes {
			return plan
		}
		out.Tasks = tasks
	} else if len(rfcBody) > sessionPublishMaxBodyBytes {
		rfcBody = plan.RFC.Body
	}
	out.RFC.Body = rfcBody
	if len(plan.Children) > 0 {
		children := make([]sessionPublishIssue, len(plan.Children))
		for i, c := range plan.Children {
			if linked := l.link(c.Body); len(linked) <= sessionPublishMaxBodyBytes {
				c.Body = linked
			}
			children[i] = c
		}
		out.Children = children
	}
	return out
}

// sessionPublishLinkTexts are the texts of plan a linker looks for paths in.
func sessionPublishLinkTexts(plan sessionPublishPlan) []string {
	texts := []string{plan.RFC.Body}
	for _, c := range plan.Children {
		texts = append(texts, c.Body)
	}
	for _, t := range plan.Tasks {
		texts = append(texts, t.Body)
		texts = append(texts, t.Acceptance...)
	}
	return texts
}

// unlinkSessionFiles turns every link this file writes for repo back into
// the text it was written as: `[p](https://github.com/<repo>/blob/<ref>/p)`
// becomes p, with any code span kept.
func unlinkSessionFiles(text, repo string) string {
	if !strings.Contains(text, "](https://github.com/") {
		return text
	}
	prefix := strings.ToLower("https://github.com/" + repo + "/blob/")
	return sessionFileLinkPattern.ReplaceAllStringFunc(text, func(m string) string {
		sub := sessionFileLinkPattern.FindStringSubmatch(m)
		open, label, closing, target := sub[1], sub[2], sub[3], sub[4]
		p := sessionFilePath(label)
		if open != closing || p == "" || !strings.HasPrefix(strings.ToLower(target), prefix) {
			return m
		}
		unescaped, err := url.PathUnescape(target)
		if err != nil || !strings.HasSuffix(unescaped, "/"+p) {
			return m
		}
		return open + label + closing
	})
}

// mapSessionPlanText is a copy of plan with f applied to every task's body
// and acceptance items, the plan text that names session files.
func mapSessionPlanText(plan []spekmarker.PlanTask, f func(string) string) []spekmarker.PlanTask {
	out := make([]spekmarker.PlanTask, len(plan))
	for i, t := range plan {
		t.Body = f(t.Body)
		if len(t.Acceptance) > 0 {
			acc := make([]string, len(t.Acceptance))
			for j, a := range t.Acceptance {
				acc[j] = f(a)
			}
			t.Acceptance = acc
		}
		out[i] = t
	}
	return out
}

// unlinkSessionPlan is plan with unlinkSessionFiles applied to every body
// and acceptance item.
func unlinkSessionPlan(plan []spekmarker.PlanTask, repo string) []spekmarker.PlanTask {
	return mapSessionPlanText(plan, func(text string) string { return unlinkSessionFiles(text, repo) })
}

// sessionPlansEqual compares two plans of repo as spekmarker.PlansEqual
// does, ignoring session file links, so a plan re-published from a newer
// commit (whose links pin that commit) is still the same plan.
func sessionPlansEqual(a, b []spekmarker.PlanTask, repo string) bool {
	return spekmarker.PlansEqual(unlinkSessionPlan(a, repo), unlinkSessionPlan(b, repo))
}
