// Package checkdrift detects a branch-protection configuration that no
// workflow can satisfy: a required status context that the repository's
// workflows have not published (and, for the matrix case, that only exists
// under a longer job name).
//
// The motivating incident is hivecommons/pluk: branch protection required
// `test (22)`, `test (24)` and `test (26)` while the workflow publishes
// `test (ubuntu-latest, 22)`, `test (macos-latest, 24)` and
// `test (ubuntu-latest, 26)`. No push could ever make the required names
// appear, so nine green PRs sat merge-blocked while the board read
// `required-check-missing`, indistinguishable from slow CI.
//
// This package is a pure evaluator plus a small process-wide snapshot. It
// never changes branch protection: a finding carries the exact
// recommendation for a person to apply. Fetching protection and workflow
// evidence lives in pkg/github (SweepRequiredCheckDrift), which records the
// snapshot read here by the dashboard health surface and by
// EvaluateCommitCI.
//
// The package is a leaf (no hive imports) so both pkg/github and
// pkg/dashboard can depend on it.
package checkdrift

import (
	"slices"
	"sort"
	"strings"
	"sync"
)

// Mismatch kinds name why a required context is unsatisfiable.
const (
	// KindUnpublished: no workflow published the required context (or
	// anything close) within the lookback window.
	KindUnpublished = "unpublished"
	// KindMatrixDetail: a workflow publishes the same job with extra matrix
	// detail while protection requires the shorter form (the pluk shape).
	KindMatrixDetail = "matrix-detail"
)

// PublishedContext is one check name a workflow actually produced, with the
// workflow file and event that produced it. Event is kept so a context
// produced only by a `schedule` trigger is visibly published, not mistaken
// for absent.
type PublishedContext struct {
	Name     string
	Workflow string
	Event    string
}

// Mismatch is one required context that cannot be satisfied.
type Mismatch struct {
	// Required is the exact context branch protection requires.
	Required string `json:"required"`
	// ClosestPublished is the nearest context a workflow published, or ""
	// when nothing is close.
	ClosestPublished string `json:"closest_published,omitempty"`
	// Kind is KindUnpublished or KindMatrixDetail.
	Kind string `json:"kind"`
	// Recommendation is the exact change a person should make.
	Recommendation string `json:"recommendation"`
}

// Finding is the drift verdict for one repository. At most one finding
// exists per repository, carrying every unsatisfiable pair.
type Finding struct {
	Repo string `json:"repo"`
	// Unknown is true when the App could not read branch protection. That is
	// "we do not know", never drift: reporting it as drift would send an
	// operator to fix a workflow for a configuration nobody read.
	Unknown bool `json:"unknown,omitempty"`
	// Detail explains Unknown (or, when known, is empty).
	Detail string `json:"detail,omitempty"`
	// Mismatches is every unsatisfiable required context, sorted by Required.
	Mismatches []Mismatch `json:"mismatches,omitempty"`
}

// HasDrift reports whether the finding names at least one unsatisfiable
// required context.
func (f Finding) HasDrift() bool { return !f.Unknown && len(f.Mismatches) > 0 }

// Summary renders the finding for a dashboard health row or log line.
func (f Finding) Summary() string {
	if f.Unknown {
		if f.Detail != "" {
			return f.Detail
		}
		return "branch protection could not be read"
	}
	parts := make([]string, 0, len(f.Mismatches))
	for _, m := range f.Mismatches {
		switch {
		case m.ClosestPublished != "":
			parts = append(parts, m.Required+" -> "+m.ClosestPublished)
		default:
			parts = append(parts, m.Required+" -> (nothing published)")
		}
	}
	return strings.Join(parts, "; ")
}

// Evaluate returns the finding for one repository. required is the set of
// contexts branch protection names; protectionKnown is false when the App
// could not read it. published is every context the repository's workflows
// produced within the caller's lookback window, whatever the trigger
// (including `schedule`). A required context that is not in published is a
// Mismatch; exact matches are satisfied and produce nothing.
func Evaluate(repo string, required []string, protectionKnown bool, published []PublishedContext) Finding {
	repo = strings.TrimSpace(repo)
	if !protectionKnown {
		return Finding{Repo: repo, Unknown: true, Detail: "branch protection could not be read"}
	}
	names := publishedNames(published)
	if len(names) == 0 && len(required) == 0 {
		return Finding{Repo: repo}
	}
	required = uniqueSorted(required)
	f := Finding{Repo: repo}
	for _, want := range required {
		if names[want] {
			continue
		}
		closest, kind := closestMatch(want, names)
		f.Mismatches = append(f.Mismatches, Mismatch{
			Required:         want,
			ClosestPublished: closest,
			Kind:             kind,
			Recommendation:   recommendation(want, closest, kind),
		})
	}
	return f
}

func publishedNames(published []PublishedContext) map[string]bool {
	out := make(map[string]bool, len(published))
	for _, p := range published {
		if name := strings.TrimSpace(p.Name); name != "" {
			out[name] = true
		}
	}
	return out
}

func uniqueSorted(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// closestMatch finds the published name nearest to want and classifies the
// relationship. The pluk shape — same job base, required arguments a subset
// of the published matrix arguments — is KindMatrixDetail. Anything else
// that merely shares a name prefix is KindUnpublished with the nearest name
// offered as a hint.
func closestMatch(want string, published map[string]bool) (string, string) {
	names := make([]string, 0, len(published))
	for name := range published {
		names = append(names, name)
	}
	sort.Strings(names)

	// Prefer an exact matrix-detail match: same base job.
	for _, name := range names {
		if isMatrixDetail(want, name) {
			return name, KindMatrixDetail
		}
	}
	// A bare job name against a matrix-published one is the same shape.
	for _, name := range names {
		if strings.HasPrefix(name, want+" (") {
			return name, KindMatrixDetail
		}
	}
	best, bestScore := "", 0
	for _, name := range names {
		score := sharedPrefixLen(want, name)
		if score > bestScore || (score == bestScore && score > 0 && name < best) {
			best, bestScore = name, score
		}
	}
	return best, KindUnpublished
}

// isMatrixDetail reports whether required names the same job as published
// but carries fewer matrix arguments, e.g. required `test (22)` against
// published `test (ubuntu-latest, 22)`.
func isMatrixDetail(required, published string) bool {
	rb, rargs, rok := matrixBaseAndArgs(required)
	pb, pargs, pok := matrixBaseAndArgs(published)
	if !rok || !pok || !strings.EqualFold(rb, pb) || len(rargs) == 0 || len(pargs) == 0 {
		return false
	}
	for _, arg := range rargs {
		if !slices.Contains(pargs, arg) {
			return false
		}
	}
	return true
}

// matrixBaseAndArgs splits `test (ubuntu-latest, 22)` into `test` and
// ["ubuntu-latest", "22"]. ok is false when name has no matrix arguments.
func matrixBaseAndArgs(name string) (base string, args []string, ok bool) {
	name = strings.TrimSpace(name)
	i := strings.Index(name, " (")
	if i <= 0 || !strings.HasSuffix(name, ")") {
		return "", nil, false
	}
	base = strings.TrimSpace(name[:i])
	inner := strings.TrimSpace(name[i+2 : len(name)-1])
	if inner == "" {
		return "", nil, false
	}
	for _, arg := range strings.Split(inner, ",") {
		if arg = strings.TrimSpace(arg); arg != "" {
			args = append(args, arg)
		}
	}
	return base, args, len(args) > 0
}

func sharedPrefixLen(a, b string) int {
	a, b = strings.ToLower(a), strings.ToLower(b)
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

func recommendation(required, closest, kind string) string {
	switch kind {
	case KindMatrixDetail:
		return "branch protection requires " + quote(required) + " but the workflow publishes " +
			quote(closest) + "; require " + quote(closest) + " instead, or rename the job to " +
			quote(required)
	default:
		if closest == "" {
			return "branch protection requires " + quote(required) +
				" but no workflow has published it within the lookback window; remove the requirement or add a job named " +
				quote(required)
		}
		return "branch protection requires " + quote(required) +
			" but no workflow has published it within the lookback window; the closest published context is " +
			quote(closest) + " — require it instead or add a job named " + quote(required)
	}
}

func quote(s string) string { return `"` + s + `"` }

// store is the process-wide snapshot of the last sweep. It is read by the
// dashboard health surface and by EvaluateCommitCI, which rewrites a
// required-check-missing reason to required-check-missing-unpublished when
// the context is in this snapshot.
type store struct {
	mu       sync.RWMutex
	findings map[string]Finding
}

var shared = &store{findings: map[string]Finding{}}

// Replace swaps the whole snapshot. A pass that finds a configuration fixed
// must clear the old finding, so the sweep replaces rather than merges.
func Replace(findings []Finding) {
	next := make(map[string]Finding, len(findings))
	for _, f := range findings {
		repo := strings.TrimSpace(f.Repo)
		if repo == "" {
			continue
		}
		f.Repo = repo
		next[strings.ToLower(repo)] = f
	}
	shared.mu.Lock()
	shared.findings = next
	shared.mu.Unlock()
}

// Unsatisfiable reports whether ctx is a required context recorded as
// unsatisfiable for the repository (owner/repo, case-insensitive).
func Unsatisfiable(repo, ctx string) bool {
	repo = strings.ToLower(strings.TrimSpace(repo))
	ctx = strings.TrimSpace(ctx)
	if repo == "" || ctx == "" {
		return false
	}
	shared.mu.RLock()
	defer shared.mu.RUnlock()
	for _, m := range shared.findings[repo].Mismatches {
		if m.Required == ctx {
			return true
		}
	}
	return false
}

// Counts returns how many repositories in the snapshot have drift and how
// many are unknown. It is the aggregate a PUBLIC surface may serve: the
// per-repo findings name managed repositories, their required contexts and
// workflow job names, which stay on authenticated surfaces
// (hivecommons/hive#25813 review).
func Counts() (drifted, unknown int) {
	shared.mu.RLock()
	defer shared.mu.RUnlock()
	for _, f := range shared.findings {
		if f.Unknown {
			unknown++
			continue
		}
		if len(f.Mismatches) > 0 {
			drifted++
		}
	}
	return drifted, unknown
}

// Findings returns a sorted copy of the last sweep's snapshot. Unknown
// findings and drift are both included; satisfied repositories are not.
func Findings() []Finding {
	shared.mu.RLock()
	out := make([]Finding, 0, len(shared.findings))
	for _, f := range shared.findings {
		if f.Unknown || len(f.Mismatches) > 0 {
			f.Mismatches = append([]Mismatch(nil), f.Mismatches...)
			out = append(out, f)
		}
	}
	shared.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Repo < out[j].Repo })
	return out
}
