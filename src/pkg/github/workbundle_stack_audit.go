package github

import (
	"sort"
	"strconv"
)

// Stack recognition audit trail (hivecommons/hive#25157).
//
// Recognition runs on every repository enumeration and, before this, left
// nothing behind but the in-memory index StackCarriedIn reads, so a hive
// that recognized no stack and a hive whose recognition never ran looked
// the same. auditStackTransitions writes one row per change of the index:
// consolidator_stack_carried when a PR is first seen carried by a stack PR,
// consolidator_stack_released when a PR recorded as carried is no longer
// carried by that stack PR (the stack closed, merged, or stopped carrying
// it). An enumeration that changes nothing writes nothing.
//
// Each row carries an event_key naming the PR and its carrier. The audit
// log keeps the keys it has counted (consolidator_counters.go), so the
// re-recognition that follows a restart, when the in-memory index starts
// empty, is not counted or written a second time.

// stackAuditAgent is the agent field of a stack recognition audit row: the
// hive's consolidator, not an agent session.
const stackAuditAgent = "consolidator"

// auditStackTransitions records the carries next adds over prev and the
// carries it drops, in PR number order so the trail reads deterministically.
func (c *Client) auditStackTransitions(repo string, prev, next StackConsolidationIndex) {
	if c == nil {
		return
	}
	meta := InvocationMeta{Agent: stackAuditAgent}
	for _, n := range sortedCarried(next.carried) {
		stack := next.carried[n]
		if stack <= 0 || prev.carried[n] == stack {
			continue
		}
		c.recordWriteAudit(AuditActionConsolidatorStackCarried, meta, WriteTarget{Repo: repo, Number: n},
			"carrier", strconv.Itoa(stack),
			"via", stackCarryVia(next.via[n]),
			"event_key", stackEventKey("carried", repo, n, stack))
	}
	for _, n := range sortedCarried(prev.carried) {
		stack := prev.carried[n]
		if stack <= 0 || next.carried[n] == stack {
			continue
		}
		c.recordWriteAudit(AuditActionConsolidatorStackReleased, meta, WriteTarget{Repo: repo, Number: n},
			"carrier", strconv.Itoa(stack),
			"event_key", stackEventKey("released", repo, n, stack))
	}
}

// stackCarryVia names the signal of a carry in the audit detail: a carry
// with no Via was declared by a Carries:/Stack: body line.
func stackCarryVia(via string) string {
	if via == "" {
		return "body-line"
	}
	return via
}

// stackEventKey is the durable de-duplication key of one stack transition.
// It holds no comma, so the audit detail parser reads it whole.
func stackEventKey(kind, repo string, number, stack int) string {
	return "stack-" + kind + ":" + repo + "#" + strconv.Itoa(number) + "@" + strconv.Itoa(stack)
}

func sortedCarried(carried map[int]int) []int {
	out := make([]int, 0, len(carried))
	for n := range carried {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}
