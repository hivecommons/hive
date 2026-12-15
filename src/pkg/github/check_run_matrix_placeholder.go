package github

import (
	"regexp"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// dropSupersededMatrixPlaceholders removes a cancelled check run whose name
// still carries an unexpanded expression, such as
// `Build and push image (${{ matrix.arch }})`, when a run from the same app on
// the same head has a name that the template matches
// (`Build and push image (aarch64)`).
//
// GitHub records such a run when concurrency cancels a matrix workflow before
// it expands strategy.matrix. The run executed no step and gives no verdict on
// the job. Its name never equals the expanded job names, so the newest-run
// fold never retires it. Left in, it reads as a red check on a green head, and
// fix-pr dispatches loop on it (hivecommons/hive#23645). The expanded runs
// carry the job's verdict and are judged as usual. A placeholder with no
// expanded sibling is kept, so a matrix that never expanded still blocks.
func dropSupersededMatrixPlaceholders(checks []*gh.CheckRun) []*gh.CheckRun {
	var templates map[*gh.CheckRun]*regexp.Regexp
	for _, cr := range checks {
		if cr == nil || cr.GetStatus() != "completed" || cr.GetConclusion() != "cancelled" {
			continue
		}
		if re := unexpandedNamePattern(cr.GetName()); re != nil {
			if templates == nil {
				templates = make(map[*gh.CheckRun]*regexp.Regexp)
			}
			templates[cr] = re
		}
	}
	if len(templates) == 0 {
		return checks
	}
	out := make([]*gh.CheckRun, 0, len(checks))
	for _, cr := range checks {
		if re, ok := templates[cr]; ok && hasExpandedSibling(checks, cr, re) {
			continue
		}
		out = append(out, cr)
	}
	return out
}

// hasExpandedSibling reports whether checks holds a run from placeholder's
// app, on its head, whose fully expanded name the template matches.
func hasExpandedSibling(checks []*gh.CheckRun, placeholder *gh.CheckRun, template *regexp.Regexp) bool {
	appID, head := placeholder.GetApp().GetID(), placeholder.GetHeadSHA()
	for _, cr := range checks {
		if cr == nil || cr == placeholder || cr.GetApp().GetID() != appID || !strings.EqualFold(cr.GetHeadSHA(), head) {
			continue
		}
		if name := cr.GetName(); !strings.Contains(name, "${{") && template.MatchString(name) {
			return true
		}
	}
	return false
}

// unexpandedNamePattern turns a check-run name that holds one or more
// `${{ ... }}` expressions into an anchored pattern matching its expansions.
// It returns nil for a name with no complete expression, and for one that is
// only expressions and spaces: with no literal text it would match any other
// job.
func unexpandedNamePattern(name string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	rest, expressions, literal := name, 0, false
	for {
		start := strings.Index(rest, "${{")
		if start < 0 {
			break
		}
		end := strings.Index(rest[start:], "}}")
		if end < 0 {
			return nil
		}
		literal = literal || strings.TrimSpace(rest[:start]) != ""
		b.WriteString(regexp.QuoteMeta(rest[:start]))
		b.WriteString(".*")
		rest = rest[start+end+len("}}"):]
		expressions++
	}
	literal = literal || strings.TrimSpace(rest) != ""
	if expressions == 0 || !literal {
		return nil
	}
	b.WriteString(regexp.QuoteMeta(rest))
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}
