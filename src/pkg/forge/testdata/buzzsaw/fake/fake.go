// Package fake is an in-memory forge with a tiny git model (commits, file-level
// three-way merge) and simulated CI. It backs the queue tests, the load
// simulation and the GitHub adapter's mock server.
package fake

import (
	"context"
	"crypto/sha1"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/forge/testdata/buzzsaw/forge"
)

// FailMarker is a file value that makes any commit containing it fail CI.
const FailMarker = "FAIL"

type commit struct {
	sha     string
	parents []string
	files   map[string]string
	gen     int
}

type pr struct {
	number   int
	head     string
	priority int
	hold     bool
	queued   bool
	failed   bool
	comments []string
}

// Forge is safe for concurrent use.
type Forge struct {
	mu      sync.Mutex
	Now     func() time.Time
	CIDelay time.Duration

	commits map[string]*commit
	refs    map[string]string
	prs     map[int]*pr
	started map[string]time.Time // first time CI could see a commit
	builds  int
	// Fail is consulted for every tested tree; default is FailMarker detection.
	Fail func(files map[string]string) bool
}

// New returns a forge whose base branch holds one empty commit.
func New(base string, now func() time.Time, ciDelay time.Duration) *Forge {
	f := &Forge{
		Now: now, CIDelay: ciDelay,
		commits: map[string]*commit{}, refs: map[string]string{}, prs: map[int]*pr{},
		started: map[string]time.Time{},
	}
	f.Fail = func(files map[string]string) bool {
		for _, v := range files {
			if v == FailMarker {
				return true
			}
		}
		return false
	}
	root := f.newCommit("root", nil, map[string]string{})
	f.refs[base] = root.sha
	return f
}

func (f *Forge) newCommit(msg string, parents []string, files map[string]string) *commit {
	h := sha1.New()
	fmt.Fprint(h, msg, parents)
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprint(h, k, "=", files[k], ";")
	}
	sha := fmt.Sprintf("%x", h.Sum(nil))
	if c, ok := f.commits[sha]; ok {
		return c
	}
	gen := 0
	for _, p := range parents {
		if g := f.commits[p].gen + 1; g > gen {
			gen = g
		}
	}
	cp := map[string]string{}
	for k, v := range files {
		cp[k] = v
	}
	c := &commit{sha: sha, parents: parents, files: cp, gen: gen}
	f.commits[sha] = c
	return c
}

func (f *Forge) ancestors(sha string) map[string]bool {
	seen := map[string]bool{}
	stack := []string{sha}
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[s] {
			continue
		}
		seen[s] = true
		stack = append(stack, f.commits[s].parents...)
	}
	return seen
}

func (f *Forge) mergeBase(a, b string) string {
	aa := f.ancestors(a)
	best := ""
	for s := range f.ancestors(b) {
		if aa[s] && (best == "" || f.commits[s].gen > f.commits[best].gen) {
			best = s
		}
	}
	return best
}

// merge returns the merge commit of head into tip, or ok=false on conflict.
func (f *Forge) merge(tip, head string) (string, bool) {
	if f.ancestors(tip)[head] {
		return tip, true
	}
	mb := f.commits[f.mergeBase(tip, head)].files
	b, h := f.commits[tip].files, f.commits[head].files
	out := map[string]string{}
	paths := map[string]bool{}
	for _, m := range []map[string]string{mb, b, h} {
		for k := range m {
			paths[k] = true
		}
	}
	for p := range paths {
		bv, bok := b[p]
		hv, hok := h[p]
		mv, mok := mb[p]
		var v string
		var ok bool
		switch {
		case hok == mok && hv == mv:
			v, ok = bv, bok
		case bok == mok && bv == mv:
			v, ok = hv, hok
		case bok == hok && bv == hv:
			v, ok = bv, bok
		default:
			return "", false
		}
		if ok {
			out[p] = v
		}
	}
	return f.newCommit("merge "+head+" into "+tip, []string{tip, head}, out).sha, true
}

// AddPR creates a PR whose head commit sits on the current tip of base and sets
// files. It returns the head SHA.
func (f *Forge) AddPR(number int, base string, files map[string]string, priority int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	tip := f.commits[f.refs[base]]
	merged := map[string]string{}
	for k, v := range tip.files {
		merged[k] = v
	}
	for k, v := range files {
		merged[k] = v
	}
	c := f.newCommit(fmt.Sprintf("pr %d", number), []string{tip.sha}, merged)
	f.prs[number] = &pr{number: number, head: c.sha, priority: priority}
	return c.sha
}

// Enqueue admits a PR (the label).
func (f *Forge) Enqueue(number int) { f.set(number, func(p *pr) { p.queued, p.failed = true, false }) }

// SetHold sets or clears the hold flag.
func (f *Forge) SetHold(number int, hold bool) { f.set(number, func(p *pr) { p.hold = hold }) }

// Push replaces a PR head with a new commit that adds files on its old head.
func (f *Forge) Push(number int, files map[string]string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.prs[number]
	merged := map[string]string{}
	for k, v := range f.commits[p.head].files {
		merged[k] = v
	}
	for k, v := range files {
		merged[k] = v
	}
	p.head = f.newCommit(fmt.Sprintf("pr %d update", number), []string{p.head}, merged).sha
	return p.head
}

func (f *Forge) set(n int, fn func(*pr)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f.prs[n])
}

// ExternalPush simulates a non-queue writer adding a commit on base.
func (f *Forge) ExternalPush(base string, files map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tip := f.commits[f.refs[base]]
	merged := map[string]string{}
	for k, v := range tip.files {
		merged[k] = v
	}
	for k, v := range files {
		merged[k] = v
	}
	f.refs[base] = f.newCommit("external", []string{tip.sha}, merged).sha
}

// Merged reports whether the PR head is contained in base.
func (f *Forge) Merged(number int, base string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ancestors(f.refs[base])[f.prs[number].head]
}

// MergedSet returns every PR number whose head is contained in base, in one pass.
func (f *Forge) MergedSet(base string) map[int]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	tip := f.ancestors(f.refs[base])
	out := map[int]bool{}
	for n, p := range f.prs {
		if tip[p.head] {
			out[n] = true
		}
	}
	return out
}

// Failed reports whether the queue dequeued the PR as failed.
func (f *Forge) Failed(number int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prs[number].failed
}

// Comments returns bot comments on a PR.
func (f *Forge) Comments(number int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.prs[number].comments...)
}

// Builds is the number of distinct temporary commits CI was asked about.
func (f *Forge) Builds() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.builds
}

// BaseFiles returns the file map at the tip of base.
func (f *Forge) BaseFiles(base string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.commits[f.refs[base]].files
}

// Refs returns the names of existing refs (for leak checks).
func (f *Forge) Refs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var r []string
	for k := range f.refs {
		r = append(r, k)
	}
	sort.Strings(r)
	return r
}

// BaseSpine returns the first-parent SHAs of base from newest to oldest.
func (f *Forge) BaseSpine(base string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for s := f.refs[base]; ; {
		out = append(out, s)
		if len(f.commits[s].parents) == 0 {
			return out
		}
		s = f.commits[s].parents[0]
	}
}

// --- forge.Forge ---

func (f *Forge) Kind() string { return "fake" }

func (f *Forge) ListQueued(_ context.Context, base string) ([]forge.PR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []forge.PR
	tip := f.ancestors(f.refs[base])
	for _, p := range f.prs {
		if p.queued && !p.failed && !tip[p.head] {
			out = append(out, forge.PR{Number: p.number, HeadSHA: p.head, Priority: p.priority, Hold: p.hold})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

func (f *Forge) BaseTip(_ context.Context, base string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.refs[base]
	if !ok {
		return "", fmt.Errorf("fake: no branch %s", base)
	}
	return s, nil
}

func (f *Forge) CreateTempRef(_ context.Context, name, parent string, members []forge.PR) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.commits[parent]; !ok {
		return "", fmt.Errorf("fake: unknown parent %s", parent)
	}
	if _, ok := f.refs[name]; ok {
		return "", fmt.Errorf("fake: ref %s exists", name)
	}
	tip := parent
	for _, m := range members {
		if _, ok := f.commits[m.HeadSHA]; !ok {
			return "", fmt.Errorf("fake: unknown head %s", m.HeadSHA)
		}
		next, ok := f.merge(tip, m.HeadSHA)
		if !ok {
			return "", &forge.ConflictError{PR: m.Number}
		}
		tip = next
	}
	f.refs[name] = tip
	if _, seen := f.started[tip]; !seen {
		f.started[tip] = f.Now()
		f.builds++
	}
	return tip, nil
}

func (f *Forge) RefStatus(_ context.Context, name, sha string) (forge.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refs[name] != sha {
		return forge.Status{}, fmt.Errorf("fake: ref %s does not point at %s", name, sha)
	}
	if f.Now().Sub(f.started[sha]) < f.CIDelay {
		return forge.Status{State: forge.Pending}, nil
	}
	if f.Fail(f.commits[sha].files) {
		return forge.Status{State: forge.Failure, Detail: "simulated CI failure"}, nil
	}
	return forge.Status{State: forge.Success}, nil
}

func (f *Forge) FastForward(_ context.Context, base, sha string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ancestors(sha)[f.refs[base]] {
		return forge.ErrBaseMoved
	}
	f.refs[base] = sha
	return nil
}

func (f *Forge) DeleteRef(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.refs, name)
	return nil
}

// ListRefs returns branch names with the prefix, sorted.
func (f *Forge) ListRefs(_ context.Context, prefix string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for n := range f.refs {
		if strings.HasPrefix(n, prefix) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (f *Forge) Comment(_ context.Context, number int, body string) error {
	f.set(number, func(p *pr) { p.comments = append(p.comments, body) })
	return nil
}

func (f *Forge) Dequeue(_ context.Context, number int, reason string) error {
	f.set(number, func(p *pr) {
		p.queued, p.failed = false, true
		p.comments = append(p.comments, "dequeued: "+reason)
	})
	return nil
}

var _ forge.Forge = (*Forge)(nil)
