package fake

import (
	"context"
	"fmt"
	"sort"

	"github.com/hivecommons/hive/pkg/forge/testdata/buzzsaw/forge"
)

// PRState is the raw admission state of a PR, used by host mock servers.
type PRState struct {
	Number   int
	Head     string
	Priority int
	Hold     bool
	Queued   bool
	Failed   bool
}

// PRStates lists every PR not yet contained in base.
func (f *Forge) PRStates(base string) []PRState {
	f.mu.Lock()
	defer f.mu.Unlock()
	tip := f.ancestors(f.refs[base])
	var out []PRState
	for _, p := range f.prs {
		if !tip[p.head] {
			out = append(out, PRState{p.number, p.head, p.priority, p.hold, p.queued, p.failed})
		}
	}
	return out
}

// SetQueued sets or clears the admission label.
func (f *Forge) SetQueued(n int, queued bool) { f.set(n, func(p *pr) { p.queued = queued }) }

// MarkFailed sets the failed label.
func (f *Forge) MarkFailed(n int) { f.set(n, func(p *pr) { p.failed = true }) }

// RefSHA returns the commit a ref points at.
func (f *Forge) RefSHA(name string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.refs[name]
	return s, ok
}

// CreateRef points a new ref at an existing commit.
func (f *Forge) CreateRef(name, sha string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.refs[name]; ok {
		return false
	}
	if _, ok := f.commits[sha]; !ok {
		return false
	}
	f.refs[name] = sha
	return true
}

// MergeInto merges head into ref name, moving the ref. ok=false on conflict.
func (f *Forge) MergeInto(name, head string) (sha string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	next, ok := f.merge(f.refs[name], head)
	if !ok {
		return "", false
	}
	f.refs[name] = next
	if _, seen := f.started[next]; !seen {
		f.started[next] = f.Now()
		f.builds++
	}
	return next, true
}

// StatusOf is RefStatus without the ref-name check.
func (f *Forge) StatusOf(sha string) forge.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Now().Sub(f.started[sha]) < f.CIDelay {
		return forge.Status{State: forge.Pending}
	}
	if f.Fail(f.commits[sha].files) {
		return forge.Status{State: forge.Failure, Detail: "simulated CI failure"}
	}
	return forge.Status{State: forge.Success}
}

// Contains reports whether commit sha is an ancestor of (or equal to) tip.
func (f *Forge) Contains(tip, sha string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ancestors(tip)[sha]
}

// ListFiles implements forge.FileLister: the paths a PR head changes against
// its first parent.
func (f *Forge) ListFiles(_ context.Context, number int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.prs[number]
	if !ok {
		return nil, fmt.Errorf("fake: no PR %d", number)
	}
	head := f.commits[p.head]
	var parent map[string]string
	if len(head.parents) > 0 {
		parent = f.commits[head.parents[0]].files
	}
	var out []string
	for k, v := range head.files {
		if pv, ok := parent[k]; !ok || pv != v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}
