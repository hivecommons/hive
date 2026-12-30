package config

import (
	"fmt"
	"sort"
	"strings"
)

// governor.producer_max_issues (hivecommons/hive#28748): the hive's own cap
// on how many issues one producer turn files.
//
// Before this key, the only cap was HIVE_PRODUCER_MAX_ISSUES on the worker
// (default 2), which the hive could neither see nor change — and the worker
// autoscaler rewrote it from a merge target of its own
// (src/deploy/clanker-autoscaler), so two controllers steered the same knob.
// The hive now states the number and the workers read it:
//
//   - GET /api/contribute/producer-allowed carries it (producer_max_issues),
//     which every scheduled producer turn asks before it starts, so the hive
//     never reaches into a cluster;
//   - bin/producer-entrypoint.sh uses the LOWER of the hive's number and its
//     own HIVE_PRODUCER_MAX_ISSUES: the worker's number stays the cap of
//     whoever runs the machine;
//   - the worker autoscaler leaves the limit alone while the hive states a
//     number, and says so in its log;
//   - the hive's own agents get the same number in their kick.
//
// Unset means today's behaviour: the worker's own number stays the only cap,
// and an older worker that has never heard of the field keeps its own number.

// ProducerMaxIssuesFor resolves the hive's per-turn issue cap for a role
// (hivecommons/hive#28748): the per-role entry in
// governor.producer_max_issues_by_role, else the global
// governor.producer_max_issues. ok is false when the hive states no number
// for the role, which means today's behaviour: the worker's own
// HIVE_PRODUCER_MAX_ISSUES stays the only cap. A per-role entry REPLACES the
// global for that role — it may raise the cap above the global as well as
// lower it — and a role with no entry reads the global number, which when
// unset means no hive-stated cap at all.
func (g GovernorConfig) ProducerMaxIssuesFor(role string) (int, bool) {
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "" {
		if v, ok := g.ProducerMaxIssuesByRole[role]; ok && v > 0 {
			return v, true
		}
	}
	if g.ProducerMaxIssues != nil && *g.ProducerMaxIssues > 0 {
		return *g.ProducerMaxIssues, true
	}
	return 0, false
}

// ProducerMaxIssuesForGlobal returns the global governor.producer_max_issues,
// or 0 when the hive states no global number (a per-role map may still exist).
// It is what /api/status publishes for the worker autoscaler, which caps all
// producer roles with one knob and so reads only the global number.
func (g GovernorConfig) ProducerMaxIssuesForGlobal() int {
	if g.ProducerMaxIssues != nil && *g.ProducerMaxIssues > 0 {
		return *g.ProducerMaxIssues
	}
	return 0
}

// StatesProducerMaxIssues reports whether the hive states a producer issue
// cap at all (a global number or any per-role entry). The worker autoscaler
// reads it to know when to stand back from HIVE_PRODUCER_MAX_ISSUES: while
// the hive owns the cap, two controllers must not steer the same knob.
func (g GovernorConfig) StatesProducerMaxIssues() bool {
	if g.ProducerMaxIssuesForGlobal() > 0 {
		return true
	}
	for _, v := range g.ProducerMaxIssuesByRole {
		if v > 0 {
			return true
		}
	}
	return false
}

// ValidateProducerMaxIssues checks governor.producer_max_issues and its
// per-role map. An explicit 0 (or a negative value) is REFUSED rather than
// read as "no cap", because unset already means "the hive states no number":
// a zero that silently passed would look configured while doing nothing.
func ValidateProducerMaxIssues(g GovernorConfig) error {
	if g.ProducerMaxIssues != nil && *g.ProducerMaxIssues < 1 {
		return fmt.Errorf("governor.producer_max_issues must be at least 1 when set (got %d): 0 or negative is refused — unset the key to let the workers' own HIVE_PRODUCER_MAX_ISSUES stay the only cap", *g.ProducerMaxIssues)
	}
	if len(g.ProducerMaxIssuesByRole) == 0 {
		return nil
	}
	roles := make([]string, 0, len(g.ProducerMaxIssuesByRole))
	for role := range g.ProducerMaxIssuesByRole {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	for _, role := range roles {
		if strings.TrimSpace(role) == "" {
			return fmt.Errorf("governor.producer_max_issues_by_role has an empty role name: name the role the entry caps")
		}
		if v := g.ProducerMaxIssuesByRole[role]; v < 1 {
			return fmt.Errorf("governor.producer_max_issues_by_role.%s must be at least 1 (got %d): 0 or negative is refused — remove the entry to let the role read the global number", role, v)
		}
	}
	return nil
}
