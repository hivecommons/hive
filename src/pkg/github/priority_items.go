package github

// Priority items (hivecommons/hive#26224): the hive's one definition of an
// item that is handed out first - an item an owner starred, an
// issue an end-user customer opened, or an item carrying a high-priority
// label.
//
// It decides ORDER only. Nothing here admits, withholds or releases work: a
// hand-out path first applies its own grants, holds, claims and gates, and
// then asks which of the items it may already offer come first.
//
// It lives in this package, beside RankActionableIssues, so every ordering
// surface can read the same answer without a new dependency: the role-work
// lanes and the stage tracker (pkg/dashboard) today, and the issue ranking
// here and the merge and branch-update order (pkg/github/automerge) through
// the same PriorityItemClassifier.

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The reasons an item is a priority item, as they appear on the wire
// (priority_reasons). An item may carry several, in this order.
const (
	// PriorityReasonStarred: a dashboard user whose role counts starred the item.
	PriorityReasonStarred = "starred"
	// PriorityReasonEndUser: the issue was opened by a person the customers store
	// tags as an end user.
	PriorityReasonEndUser = "end_user"
	// PriorityReasonHighPriority: the item carries a label that counts as high
	// priority.
	PriorityReasonHighPriority = "high_priority"
	// PriorityReasonUnblocks: another open item is blocked and waits for this
	// one, so working on it is what ends that block (hivecommons/hive#29179).
	PriorityReasonUnblocks = "unblocks"
	// PriorityReasonOfferPastLimit: the rework row has been on offer past its
	// offer limit with no worker taking it, so the lane hands it out first —
	// the next worker that frees up takes it (hivecommons/hive#27710).
	PriorityReasonOfferPastLimit = "offer_past_limit"
)

// PriorityItemPolicy is the resolved hub.priority_items setting.
type PriorityItemPolicy struct {
	// Enabled turns the whole notion on. Off, no item is a priority item
	// and every surface keeps the order it had.
	Enabled bool
	// Stars lets a star make an item a priority item.
	Stars bool
	// EndUserIssues lets an end-user customer's issue be a priority item.
	EndUserIssues bool
	// Labels are the labels that count as high priority.
	Labels []string
	// OrdinaryAfter is the starvation guard: how many priority items are
	// offered in a row before one ordinary item is offered. 0 offers every
	// priority item before any ordinary one.
	OrdinaryAfter int
}

// PriorityItemClassifier answers "is this item a priority item, and why" for one
// resolved policy and one set of counted stars. A nil PriorityItemClassifier answers
// "no" for everything, so a caller without one needs no guard.
type PriorityItemClassifier struct {
	policy  PriorityItemPolicy
	starred map[string]struct{}
	labels  map[string]struct{}
	// inherited holds, per item (PriorityItemKey), the reasons it takes from
	// other items: a pull request from the open issues it closes, and any item
	// from the blocked ones that wait for it. Set by WithInherited.
	inherited map[string][]string
	// opened holds, per pull request (PriorityItemKey), when the oldest open
	// issue it closes was opened. Set by WithIssueOpened.
	opened map[string]time.Time
}

// PriorityItemKey is the identity a star is stored under: the lower-cased
// "owner/repo#number".
func PriorityItemKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// NewPriorityItemClassifier builds a PriorityItemClassifier. starred holds the star keys that count (the
// caller has already dropped the stars of users whose role does not count);
// it is ignored when the policy turns stars off.
func NewPriorityItemClassifier(policy PriorityItemPolicy, starred []string) *PriorityItemClassifier {
	c := &PriorityItemClassifier{policy: policy, starred: map[string]struct{}{}, labels: map[string]struct{}{}}
	if !policy.Enabled {
		return c
	}
	if policy.Stars {
		for _, key := range starred {
			if key = strings.ToLower(strings.TrimSpace(key)); key != "" {
				c.starred[key] = struct{}{}
			}
		}
	}
	for _, label := range policy.Labels {
		if label = strings.ToLower(strings.TrimSpace(label)); label != "" {
			c.labels[label] = struct{}{}
		}
	}
	return c
}

// Active reports whether the classifier can mark anything at all.
func (c *PriorityItemClassifier) Active() bool {
	return c != nil && c.policy.Enabled
}

// OrdinaryAfter is the policy's starvation guard (see Arrange).
func (c *PriorityItemClassifier) OrdinaryAfter() int {
	if c == nil {
		return 0
	}
	return c.policy.OrdinaryAfter
}

// WithInherited returns a copy of c that also gives an item the reasons
// inherited lists for it, keyed by PriorityItemKey: those of the open issues a
// pull request closes (hivecommons/hive#26447), and PriorityReasonUnblocks for
// an item a blocked one waits for. The caller
// works the index out; this package makes no call to find it. A nil or
// inactive classifier is returned as it is. The index is read, never changed.
func (c *PriorityItemClassifier) WithInherited(inherited map[string][]string) *PriorityItemClassifier {
	if !c.Active() {
		return c
	}
	out := *c
	out.inherited = inherited
	return &out
}

// WithIssueOpened returns a copy of c that knows when the oldest open issue
// each pull request closes was opened, keyed by PriorityItemKey. The index is
// read, never changed.
func (c *PriorityItemClassifier) WithIssueOpened(opened map[string]time.Time) *PriorityItemClassifier {
	if !c.Active() {
		return c
	}
	out := *c
	out.opened = opened
	return &out
}

// IssueOpened is when the oldest open issue the pull request closes was
// opened, zero when none is known. repo may be given in more than one
// spelling.
func (c *PriorityItemClassifier) IssueOpened(number int, repo ...string) time.Time {
	if !c.Active() {
		return time.Time{}
	}
	for _, name := range repo {
		if at, ok := c.opened[PriorityItemKey(name, number)]; ok {
			return at
		}
	}
	return time.Time{}
}

// MergePriorityReasons returns every reason found in a or b, once each, in the
// wire order (starred, end_user, high_priority, unblocks). It returns nil when
// neither holds a reason.
func MergePriorityReasons(a, b []string) []string {
	var out []string
	for _, reason := range []string{PriorityReasonStarred, PriorityReasonEndUser, PriorityReasonHighPriority, PriorityReasonUnblocks} {
		if slices.Contains(a, reason) || slices.Contains(b, reason) {
			out = append(out, reason)
		}
	}
	return out
}

// Reasons lists why the item is a priority item, or nil when it is not one.
// repo may be given in more than one spelling (the short and the qualified
// name): a star on any of them counts. endUserIssue is the enumeration's
// end-user mark, which only an issue carries.
func (c *PriorityItemClassifier) Reasons(number int, labels []string, endUserIssue bool, repo ...string) []string {
	if !c.Active() {
		return nil
	}
	var reasons []string
	if len(c.starred) > 0 {
		for _, name := range repo {
			if _, ok := c.starred[PriorityItemKey(name, number)]; ok {
				reasons = append(reasons, PriorityReasonStarred)
				break
			}
		}
	}
	if endUserIssue && c.policy.EndUserIssues {
		reasons = append(reasons, PriorityReasonEndUser)
	}
	if len(c.labels) > 0 {
		for _, label := range labels {
			if _, ok := c.labels[strings.ToLower(strings.TrimSpace(label))]; ok {
				reasons = append(reasons, PriorityReasonHighPriority)
				break
			}
		}
	}
	if len(c.inherited) > 0 {
		for _, name := range repo {
			if taken := c.inherited[PriorityItemKey(name, number)]; len(taken) > 0 {
				return MergePriorityReasons(reasons, taken)
			}
		}
	}
	return reasons
}

// ArrangePriorityItems puts the priority items of an already ordered list first without
// letting them starve the rest. Both classes keep the relative order they
// came in. With ordinaryAfter > 0, one ordinary item follows every run of
// ordinaryAfter priority items, so a list of P priority and O ordinary items
// places ordinary item k no later than position k*(ordinaryAfter+1); with
// ordinaryAfter <= 0 every priority item precedes every ordinary one. The
// result always holds exactly the input's items.
func ArrangePriorityItems[T any](items []T, isPriority func(T) bool, ordinaryAfter int) []T {
	var priority, ordinary []T
	for _, item := range items {
		if isPriority(item) {
			priority = append(priority, item)
		} else {
			ordinary = append(ordinary, item)
		}
	}
	if len(priority) == 0 || len(ordinary) == 0 {
		return items
	}
	out := make([]T, 0, len(items))
	if ordinaryAfter <= 0 {
		return append(append(out, priority...), ordinary...)
	}
	run := 0
	for len(priority) > 0 {
		if run == ordinaryAfter && len(ordinary) > 0 {
			out = append(out, ordinary[0])
			ordinary = ordinary[1:]
			run = 0
			continue
		}
		out = append(out, priority[0])
		priority = priority[1:]
		run++
	}
	return append(out, ordinary...)
}

// priorityItemSource is where RankActionableIssues reads the hive's priority
// items from. The classifier needs the dashboard's star store, which this
// package does not import, so the hive installs a source at boot
// (SetPriorityItemSource), the way it installs SetEndUserResolver.
var priorityItemSource = struct {
	sync.RWMutex
	fn func() (classifier *PriorityItemClassifier, org string)
}{}

// SetPriorityItemSource installs the source of the live classifier for the
// hive's own issue order (RankActionableIssues). fn returns the classifier
// the lanes read and the hive's organisation; the organisation qualifies an
// issue listed under a bare repository name, so a star stored as
// "owner/repo#number" matches it. nil removes the source, and the issue
// order is then exactly ActionableIssueRank's.
func SetPriorityItemSource(fn func() (classifier *PriorityItemClassifier, org string)) {
	priorityItemSource.Lock()
	defer priorityItemSource.Unlock()
	priorityItemSource.fn = fn
}

// PriorityItemSourceInstalledForTest reports whether a source is installed.
func PriorityItemSourceInstalledForTest() bool {
	priorityItemSource.RLock()
	defer priorityItemSource.RUnlock()
	return priorityItemSource.fn != nil
}

// arrangeActionablePriorityItems moves the hive's priority items ahead in an
// issue list RankActionableIssues has just ranked, in place. Both groups
// keep the order the rank gave them and one ordinary issue follows every
// ordinary_after priority issues (ArrangePriorityItems). With no source
// installed, or the rule off, the list is left as it is. It decides order
// only: every issue in the list was already admitted by the enumeration.
func arrangeActionablePriorityItems(issues []Issue) {
	priorityItemSource.RLock()
	fn := priorityItemSource.fn
	priorityItemSource.RUnlock()
	if fn == nil || len(issues) < 2 {
		return
	}
	classifier, org := fn()
	if !classifier.Active() {
		return
	}
	arranged := ArrangePriorityItems(issues, func(issue Issue) bool {
		return len(classifier.Reasons(issue.Number, issue.Labels, issue.EndUser, issue.Repo, fullRepoName(org, issue.Repo))) > 0
	}, classifier.OrdinaryAfter())
	copy(issues, arranged)
}
