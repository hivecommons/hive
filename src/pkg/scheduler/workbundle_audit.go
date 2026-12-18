package scheduler

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// Work bundling audit trail (hivecommons/hive#25157).
//
// logBundleDecision writes the grouping decision to the lane log only, so a
// hive that bundled nothing and a hive whose bundling never ran looked the
// same once the log rolled. auditBundleDecision also writes one audit row
// per distinct decision: consolidator_bundle_grouped when children group
// into one work package (or late children join a held one),
// consolidator_bundle_skipped when a family's children are kept separate.
//
// Bundling re-runs on every kick and repeats the same decision while the
// family is unchanged, so each decision carries an event_key (the action,
// the decision, the root and the sorted child set). This process audits a
// key once; the audit log keeps the keys it counted across restarts
// (dashboard consolidator_counters.go), so a restart does not count the same
// decision twice either. A child joining or leaving the set is a new key and
// a new row.

// Decision values carried in the audit detail.
const (
	bundleDecisionGrouped     = "grouped"
	bundleDecisionJoined      = "joined"
	bundleDecisionRootBlocked = "root_blocked"
	bundleDecisionSeparate    = "directive_separate"
)

// auditBundleDecision records one bundling decision on the audit trail,
// once per event_key per process. rootKey is "owner/repo#N".
func (s *Scheduler) auditBundleDecision(action, decision, rootKey string, children []github.Issue, reason string) {
	if s == nil {
		return
	}
	audit := s.auditLogger()
	if audit == nil {
		return
	}
	refs := make([]string, 0, len(children))
	for _, child := range children {
		refs = append(refs, issueKey(child))
	}
	sort.Strings(refs)
	key := bundleEventKey(action, decision, rootKey, refs)
	if !s.markBundleAudited(key) {
		return
	}
	repo, number := splitRootKey(rootKey)
	parts := []string{"repo=" + repo}
	if number > 0 {
		parts = append(parts, "number="+strconv.Itoa(number))
	}
	parts = append(parts,
		"decision="+decision,
		"children="+strings.Join(refs, " "),
		"event_key="+key,
		"reason="+strconv.Quote(reason))
	audit(action, strings.Join(parts, ", "), "consolidator")
}

// bundleAuditedCap bounds the keys this process remembers. A long-lived hub
// sees many child-set permutations of each family, so the set is reset when
// it fills. A decision repeated after a reset is sent to the audit log again,
// which still drops it: the log remembers the keys it counted
// (consolidator_counters.go), so the reset costs one call, not a row.
const bundleAuditedCap = 4096

// markBundleAudited records key and reports whether it is new to this
// process.
func (s *Scheduler) markBundleAudited(key string) bool {
	s.bundleAuditedMu.Lock()
	defer s.bundleAuditedMu.Unlock()
	if _, seen := s.bundleAudited[key]; seen {
		return false
	}
	if s.bundleAudited == nil || len(s.bundleAudited) >= bundleAuditedCap {
		s.bundleAudited = make(map[string]struct{})
	}
	s.bundleAudited[key] = struct{}{}
	return true
}

// bundleEventKey is the durable de-duplication key of one bundling
// decision: short, comma-free, and stable for the same decision on the same
// root and child set.
func bundleEventKey(action, decision, rootKey string, sortedRefs []string) string {
	sum := sha256.Sum256([]byte(action + "\n" + decision + "\n" + rootKey + "\n" + strings.Join(sortedRefs, "\n")))
	return "bundle-" + decision + ":" + rootKey + ":" + hex.EncodeToString(sum[:8])
}

// splitRootKey splits "owner/repo#N" into its repository and number; a key
// with no parsable number returns the whole key and 0.
func splitRootKey(rootKey string) (string, int) {
	i := strings.LastIndex(rootKey, "#")
	if i < 0 {
		return rootKey, 0
	}
	n, err := strconv.Atoi(rootKey[i+1:])
	if err != nil {
		return rootKey, 0
	}
	return rootKey[:i], n
}
