package kubejob

import (
	"sort"
	"sync"
	"time"
)

// Per-node circuit breaker for job_never_started (hivecommons/hive#22507). A
// node whose container runtime or mounts are broken fails every kick placed on
// it at the start grace; the retry moves that one kick elsewhere, but the next
// kick could land on the same node again. The breaker counts each node's
// job_never_started failures, and once a node has nodeBreakerThreshold of them
// inside nodeBreakerWindow every kick avoids it (the same NotIn on
// kubernetes.io/hostname the retry uses) for nodeBreakerCooldown. It is
// process-wide: Launchers are built per kick, the node's health is not.

const (
	// nodeBreakerThreshold failures inside nodeBreakerWindow trip a node.
	// Two is the number #22510 gives: each failure already costs a kick its
	// whole start grace, while a false trip only costs the node its 30-minute
	// cooldown, so the breaker errs toward quarantining a sick node early.
	nodeBreakerThreshold = 2
	nodeBreakerWindow    = time.Hour
	// nodeBreakerCooldown is how long a tripped node is avoided.
	nodeBreakerCooldown = 30 * time.Minute
)

// NodeBreaker tracks job_never_started failures per node. The zero value is
// not usable; use NewNodeBreaker.
type NodeBreaker struct {
	mu       sync.Mutex
	failures map[string][]time.Time
	until    map[string]time.Time
}

// NewNodeBreaker returns an empty breaker.
func NewNodeBreaker() *NodeBreaker {
	return &NodeBreaker{failures: map[string][]time.Time{}, until: map[string]time.Time{}}
}

// defaultNodeBreaker is the breaker a Launcher without its own uses.
var defaultNodeBreaker = NewNodeBreaker()

// breaker is the Launcher's breaker, or the process-wide one.
func (l *Launcher) breaker() *NodeBreaker {
	if l.Breaker != nil {
		return l.Breaker
	}
	return defaultNodeBreaker
}

// RecordNeverStarted counts one job_never_started on node at now and reports
// whether that tripped the node (it is avoided from now on).
func (b *NodeBreaker) RecordNeverStarted(node string, now time.Time) bool {
	if node == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.failures[node][:0]
	for _, t := range b.failures[node] {
		if now.Sub(t) < nodeBreakerWindow {
			kept = append(kept, t)
		}
	}
	kept = append(kept, now)
	if len(kept) < nodeBreakerThreshold {
		b.failures[node] = kept
		return false
	}
	// Tripped: the count starts over, so a node is avoided again only after
	// another full run of failures once its cooldown ends.
	delete(b.failures, node)
	b.until[node] = now.Add(nodeBreakerCooldown)
	return true
}

// Avoided lists the nodes still in their cooldown at now, sorted, and forgets
// the ones whose cooldown has ended.
func (b *NodeBreaker) Avoided(now time.Time) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for node, until := range b.until {
		if !now.Before(until) {
			delete(b.until, node)
			continue
		}
		out = append(out, node)
	}
	sort.Strings(out)
	return out
}
