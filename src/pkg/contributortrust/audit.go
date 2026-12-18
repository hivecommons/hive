package contributortrust

import (
	"sync"
	"time"
)

// DefaultAuditCapacity is how many entries the in-memory audit log keeps
// before the oldest are dropped. Operators who need the full history mirror
// the log through Sink.
const DefaultAuditCapacity = 10000

// Outcome is what happened to a request.
type Outcome string

const (
	// OutcomeAllowed means the action was permitted and performed.
	OutcomeAllowed Outcome = "allowed"
	// OutcomeDenied means the action was refused; Reason says why.
	OutcomeDenied Outcome = "denied"
	// OutcomeDryRun means the action would have been allowed but nothing
	// was written because dry-run mode was on.
	OutcomeDryRun Outcome = "dry-run"
)

// AuditEntry is one decision the policy made.
type AuditEntry struct {
	// Seq is the entry's position in the log, monotonically increasing.
	Seq uint64 `json:"seq"`
	// At is when the decision was made.
	At time.Time `json:"at"`
	// Agent is the sponsor/agent identity.
	Agent string `json:"agent"`
	// Repo is the owner/repo the action targets, if any.
	Repo string `json:"repo,omitempty"`
	// Issue is the issue or PR number, if any.
	Issue int `json:"issue,omitempty"`
	// Action is the tool invoked.
	Action Action `json:"action"`
	// Tier is the agent's tier at decision time.
	Tier Tier `json:"tier"`
	// Outcome is allowed, denied or dry-run.
	Outcome Outcome `json:"outcome"`
	// Reason explains a denial, or is empty.
	Reason string `json:"reason,omitempty"`
	// Note is the agent's scrubbed note, if it supplied one.
	Note string `json:"note,omitempty"`
}

// AuditQuery filters Audit.Query. Zero fields match everything.
type AuditQuery struct {
	Agent   string
	Repo    string
	Issue   int
	Action  Action
	Outcome Outcome
	// Since keeps entries at or after this time.
	Since time.Time
	// Limit caps the result (most recent first); 0 means no cap.
	Limit int
}

// Audit is a bounded in-memory audit log. Every Authorize decision is
// appended; Query answers "who did what, when" for operators and for the
// whoami tool.
type Audit struct {
	capacity int
	// Sink, when set, receives every entry as it is recorded, so a hub can
	// persist the log beyond the ring buffer.
	Sink func(AuditEntry)

	mu      sync.RWMutex
	entries []AuditEntry
	seq     uint64
}

// NewAudit returns an audit log keeping at most capacity entries
// (DefaultAuditCapacity when capacity is not positive).
func NewAudit(capacity int) *Audit {
	if capacity <= 0 {
		capacity = DefaultAuditCapacity
	}
	return &Audit{capacity: capacity}
}

// Record appends e, assigning its sequence number, and returns it.
func (a *Audit) Record(e AuditEntry) AuditEntry {
	a.mu.Lock()
	a.seq++
	e.Seq = a.seq
	a.entries = append(a.entries, e)
	if over := len(a.entries) - a.capacity; over > 0 {
		a.entries = append(a.entries[:0], a.entries[over:]...)
	}
	sink := a.Sink
	a.mu.Unlock()
	if sink != nil {
		sink(e)
	}
	return e
}

// Query returns the entries matching q, most recent first.
func (a *Audit) Query(q AuditQuery) []AuditEntry {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var out []AuditEntry
	for i := len(a.entries) - 1; i >= 0; i-- {
		e := a.entries[i]
		if q.Agent != "" && e.Agent != q.Agent {
			continue
		}
		if q.Repo != "" && e.Repo != q.Repo {
			continue
		}
		if q.Issue != 0 && e.Issue != q.Issue {
			continue
		}
		if q.Action != "" && e.Action != q.Action {
			continue
		}
		if q.Outcome != "" && e.Outcome != q.Outcome {
			continue
		}
		if !q.Since.IsZero() && e.At.Before(q.Since) {
			continue
		}
		out = append(out, e)
		if q.Limit > 0 && len(out) >= q.Limit {
			break
		}
	}
	return out
}

// Len is the number of entries currently held.
func (a *Audit) Len() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return len(a.entries)
}
