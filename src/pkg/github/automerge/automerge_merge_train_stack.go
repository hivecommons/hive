package automerge

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/mergestack"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The merge train tested as a stack (hivecommons/hive#26315).
//
// Under the hive's own current-base rule every merge leaves the other ready
// pull requests behind, and a behind head merges only after a refresh and a
// CI run, so a base merges one pull request per CI cycle. With
// auto_merge.merge_train.stack on for a repository, the ready members are
// tested instead as a stack on throwaway refs (pkg/mergestack): "tested as
// ref n" takes the place of "the branch contains the base tip and is green".
//
// Only that one question changes, in currentBaseGate. Every other gate of a
// lane has already passed on the pull request's own head when it is asked,
// and that head never moves. The proof is checked again as the last thing
// before the merge call (mergeTrainStackMayLand).
//
// It applies only where the current-base rule is the hive's own. Where GitHub
// requires up-to-date branches it judges the pull request's head, which a
// proof on another ref does not change, so the one-at-a-time refresh stays.

// MergeTrainStackPolicy is auto_merge.merge_train.stack resolved for one
// repository. The zero value is off.
type MergeTrainStackPolicy struct {
	// Enabled: the repository opted in.
	Enabled bool
	// RequiredChecks are the checks that prove a ref. None means off.
	RequiredChecks []string
	// Depth is the most members tested at once.
	Depth int
	// MaxPerRepo is how many bases of the repository may have a stack.
	MaxPerRepo int
	// RerunFailed tests a failed ref once more before ejecting its member.
	RerunFailed bool
	// ProofTimeout is how long a ref may wait for its checks.
	ProofTimeout time.Duration
	// CheckEvery is how often a stack's refs and base are read.
	CheckEvery time.Duration
}

// MergeTrainStackSource reads the live auto_merge.merge_train.stack.
type MergeTrainStackSource interface {
	MergeTrainStack(repo string) MergeTrainStackPolicy
}

const (
	// DefaultMergeTrainStackMaxPerRepo mirrors config's default.
	DefaultMergeTrainStackMaxPerRepo = 1
	// DefaultMergeTrainStackCheckEvery mirrors config's default.
	DefaultMergeTrainStackCheckEvery = 3 * time.Minute
	// mergeTrainStackGather is how long the first ready member of a base
	// waits for others before the first ref is built: a sweep reaches the
	// members one by one, and the order is among all of them.
	mergeTrainStackGather = time.Minute
	// mergeTrainStackTicketFresh is how long a ready member is believed
	// without its lane, or a read of the pull request, confirming it.
	mergeTrainStackTicketFresh = 15 * time.Minute
	// mergeTrainStackDir is the ledger directory, beside base-preparation.
	mergeTrainStackDir = "merge-train-stacks"
	// mergeTrainStackQueuedLane names the merger-queue lane on a ticket.
	mergeTrainStackQueuedLane = "queued"
	// mergeTrainStackOutsideLane names a merge that lands outside the
	// engine's lanes (MergeTrainLastCheck: the relay, the dashboard's
	// merge-now). It is never the promotion lane, whose ref updates the
	// stack must not judge.
	mergeTrainStackOutsideLane = "outside"
)

// stackTicket is a member its lane found ready.
type stackTicket struct {
	mergestack.Member
	Lane     string
	Created  time.Time
	Priority int
	EndUser  bool
	SeenAt   time.Time
}

// stackTicketLess is the one order (mergeOrder). Every member rides the base's
// one stack, so none is outside.
func stackTicketLess(a, b stackTicket) int {
	return a.order().compare(b.order())
}

func (t stackTicket) order() mergeOrder {
	return mergeOrder{Class: t.Priority, EndUser: t.EndUser, Opened: t.Created, Number: t.Number}
}

// mergeTrainStacks is what the process knows beside the durable ledger. A
// restart loses it and rebuilds it: the members of a stored stack are taken
// as ready until their lane or a read of the pull request says otherwise.
type mergeTrainStacks struct {
	store mergestack.Store
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	// tickets are the ready members per base, due when each base is read next.
	tickets map[string]map[int]stackTicket
	due     map[string]time.Time
	// fallback holds, per base and pull request, the head the gate sent to
	// the one-at-a-time path, whose own rule then decides the merge.
	fallback map[string]map[int]string
}

func newMergeTrainStacks(preparationDir string) *mergeTrainStacks {
	s := &mergeTrainStacks{store: &mergestack.MemoryStore{}, locks: map[string]*sync.Mutex{}, tickets: map[string]map[int]stackTicket{},
		due: map[string]time.Time{}, fallback: map[string]map[int]string{}}
	if preparationDir != "" {
		s.store = &mergestack.FileStore{Dir: filepath.Join(filepath.Dir(preparationDir), mergeTrainStackDir)}
	}
	return s
}

// trainStacks is shared by every engine that shares the preparation store.
func (s *BasePreparationStore) trainStacks() *mergeTrainStacks {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stacks == nil {
		s.stacks = newMergeTrainStacks(s.dir)
	}
	return s.stacks
}

func (s *mergeTrainStacks) lock(key string) func() {
	s.mu.Lock()
	l := s.locks[key]
	if l == nil {
		l = &sync.Mutex{}
		s.locks[key] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (s *mergeTrainStacks) setFallback(key string, number int, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fallback[key] == nil {
		s.fallback[key] = map[int]string{}
	}
	if head == "" {
		delete(s.fallback[key], number)
		return
	}
	s.fallback[key][number] = head
}

func (s *mergeTrainStacks) isFallback(key string, number int, head string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return head != "" && s.fallback[key][number] == head
}

// drop forgets number's ticket, when lane issued it ("" for any lane).
func (s *mergeTrainStacks) drop(key string, number int, lane string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tickets[key][number]; ok && (lane == "" || t.Lane == lane) {
		delete(s.tickets[key], number)
	}
}

// admit records t as ready now. The first member of a base starts the
// gathering time.
func (s *mergeTrainStacks) admit(key string, t stackTicket, st mergestack.Stack, gather time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tickets[key] == nil {
		s.tickets[key] = map[int]stackTicket{}
		for _, slot := range st.Slots {
			s.tickets[key][slot.Number] = stackTicket{Member: mergestack.Member{Number: slot.Number, Head: slot.Head, Method: slot.Method}, SeenAt: t.SeenAt}
		}
	}
	if len(s.tickets[key]) == 0 {
		s.due[key] = t.SeenAt.Add(gather)
	}
	s.tickets[key][t.Number] = t
}

// ready lists the tickets in train order.
func (s *mergeTrainStacks) ready(key string) []stackTicket {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]stackTicket, 0, len(s.tickets[key]))
	for _, t := range s.tickets[key] {
		out = append(out, t)
	}
	slices.SortFunc(out, stackTicketLess)
	return out
}

func (s *mergeTrainStacks) dueAt(key string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !now.Before(s.due[key])
}

func (s *mergeTrainStacks) setDue(key string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.due[key] = at
}

func stackMembers(tickets []stackTicket) []mergestack.Member {
	out := make([]mergestack.Member, len(tickets))
	for i, t := range tickets {
		out[i] = t.Member
	}
	return out
}

func (c *Engine) mergeTrainStackEngine(owner, repo string) *mergestack.Engine {
	return &mergestack.Engine{Forge: mergeTrainStackForge{c: c, owner: owner, repo: repo}, Store: c.preparationStore().trainStacks().store, Now: c.now}
}

func (p MergeTrainStackPolicy) planner() mergestack.Policy {
	return mergestack.Policy{Depth: p.Depth, RequiredChecks: p.RequiredChecks, RetryFailedOnce: p.RerunFailed, ProofTimeout: p.ProofTimeout}
}

func (p MergeTrainStackPolicy) checkEvery() time.Duration {
	if p.CheckEvery <= 0 {
		return DefaultMergeTrainStackCheckEvery
	}
	return p.CheckEvery
}

func (p MergeTrainStackPolicy) maxPerRepo() int {
	if p.MaxPerRepo <= 0 {
		return DefaultMergeTrainStackMaxPerRepo
	}
	return p.MaxPerRepo
}

// mergeTrainStackFor resolves the setting for a repository. ok is false, and
// everything in this file does nothing, unless the repository opted in, named
// its checks, and merges under the hive's own current-base rule alone: listed
// in (or defaulted into) auto_merge.require_current_base, not on the
// serialized lane, and not seen to require up-to-date branches by GitHub.
func (c *Engine) mergeTrainStackFor(owner, repo string) (MergeTrainStackPolicy, bool) {
	if c == nil || c.gh == nil || c.observeOnly || c.mergeTrainPolicy == nil {
		return MergeTrainStackPolicy{}, false
	}
	train := c.mergeTrainPolicyNow()
	if !train.Enabled || train.Stack == nil {
		return MergeTrainStackPolicy{}, false
	}
	slug := owner + "/" + repo
	p := train.Stack.MergeTrainStack(slug)
	if !p.Enabled || len(p.RequiredChecks) == 0 || c.requireCurrentBase == nil || !c.requireCurrentBase(slug) || c.strictBaseObserved(slug) {
		return MergeTrainStackPolicy{}, false
	}
	if serialized, _ := c.serializedLane(slug); serialized {
		return MergeTrainStackPolicy{}, false
	}
	return p, true
}

// mergeTrainStackUnsupported is why pr cannot be tested on a ref whose proof
// GitHub and the hive would both honour, "" when it can.
func (c *Engine) mergeTrainStackUnsupported(ctx context.Context, owner, repo, base string, pr *gh.PullRequest) string {
	switch {
	case pr == nil:
		return "no-pull-request-payload"
	case strings.EqualFold(strings.TrimSpace(pr.GetMergeableState()), "behind"):
		return "github-requires-current-branch"
	case c.mergeQueueBaseHoldsRefresh(owner, repo, base), c.nativeQueueEnabled(ctx, owner+"/"+repo, pr):
		return "native-merge-queue"
	case c.isForkPR(pr) || pr.GetHead().GetRepo() == nil:
		// A push to a branch of this repository runs its workflows with the
		// repository's secrets. A fork's code is not given that.
		return "fork"
	}
	return ""
}

// mergeTrainStackGate answers the current-base question for a repository
// with stacking on. handled is false when the pull request is not one the
// stack can serve, and the caller goes on as without the setting. handled
// with an empty reason lets the merge go on to its remaining gates and to
// mergeTrainStackMayLand. readOnly evaluations build and record nothing.
func (c *Engine) mergeTrainStackGate(ctx context.Context, owner, repo, base string, number int, head string, pr *gh.PullRequest, lane string, readOnly bool) (reason string, handled bool, err error) {
	policy, ok := c.mergeTrainStackFor(owner, repo)
	if !ok || base == "" || head == "" {
		return "", false, nil
	}
	stacks, key := c.preparationStore().trainStacks(), preparationKey(owner, repo, base)
	fallBack := func(why string) (string, bool, error) {
		if !readOnly {
			stacks.setFallback(key, number, head)
			stacks.drop(key, number, "")
			if c.markTerminalHoldLogged(owner, repo, number, head, "merge-train-stack:"+why) {
				c.info("merge train: member not tested in the stack, refreshed on its own turn instead", "repo", owner+"/"+repo, "base", base, "pr", number, "reason", why)
			}
		}
		return "", false, nil
	}
	if why := c.mergeTrainStackUnsupported(ctx, owner, repo, base, pr); why != "" {
		return fallBack(why)
	}
	method, _ := c.mergeMethodWithReason(ctx, owner, repo, pr)
	if method != mergestack.MethodSquash && method != mergestack.MethodMerge {
		return fallBack("merge-method-" + method)
	}
	readOnly = readOnly || integrationEligibilityProbe(ctx) || !hgithub.DestinationMergeHeld(ctx, destinationDirectory(c), owner+"/"+repo, base)
	unlock := stacks.lock(key)
	defer unlock()
	engine, now := c.mergeTrainStackEngine(owner, repo), c.now()
	st, err := engine.Snapshot(key)
	if err != nil {
		return autoMergeReasonCurrentBaseCheck, true, err
	}
	member := mergestack.Member{Number: number, Head: head, Method: method}
	if readOnly {
		status := st.Statuses([]mergestack.Member{member}, policy.planner(), now)[0]
		switch {
		case status.State == mergestack.StatePaused, status.State == mergestack.StateUnsupported, status.State == mergestack.StateNoChecks,
			len(st.Slots) == 0 && st.AfterMerge == 0 && status.State == mergestack.StateWaiting:
			// Not the stack's to answer, or nothing is being tested: the
			// ordinary rule says whether the head is current. It pushes
			// nothing for a read-only evaluation.
			return "", false, nil
		case status.State != mergestack.StateProven || status.Position != 1:
			return c.mergeTrainStackReason(status), true, nil
		}
		why, err := engine.MayMerge(ctx, key, base, member, policy.RequiredChecks)
		if err != nil || why != "" {
			return nonEmpty(c.mergeTrainStackRefusal(why), autoMergeReasonCurrentBaseCheck), true, err
		}
		return "", true, nil
	}
	stacks.setFallback(key, number, "")
	if len(st.Slots) == 0 && st.AfterMerge == 0 {
		// Nothing is being tested on this base. A head that already contains
		// the tip was tested as the tree its merge lands: it needs no ref.
		current, err := c.mergeTrainStackHeadCurrent(ctx, owner, repo, base, head)
		if err != nil {
			return autoMergeReasonCurrentBaseCheck, true, err
		}
		if current {
			return "", true, nil
		}
		if n, err := c.mergeTrainStacksElsewhere(owner, repo, key); err != nil {
			return autoMergeReasonCurrentBaseCheck, true, err
		} else if n >= policy.maxPerRepo() {
			return fallBack("stacks-in-use-on-other-bases")
		}
	}
	place := c.mergeOrderOf(owner, repo, pr)
	stacks.admit(key, stackTicket{Member: member, Lane: lane, Created: place.Opened, Priority: place.Class, EndUser: place.EndUser, SeenAt: now},
		st, min(mergeTrainStackGather, policy.checkEvery()))
	if stacks.dueAt(key, now) {
		stacks.setDue(key, now.Add(policy.checkEvery()))
		c.mergeTrainStackRecheckTickets(ctx, owner, repo, base, key, now)
		_, events, err := engine.Advance(ctx, key, base, stackMembers(stacks.ready(key)), policy.planner())
		after, snapErr := engine.Snapshot(key)
		if snapErr == nil {
			st = after
		}
		c.mergeTrainStackReport(owner, repo, base, st, events)
		if err != nil {
			return autoMergeReasonCurrentBaseCheck, true, err
		}
	}
	status := st.Statuses([]mergestack.Member{member}, policy.planner(), now)[0]
	switch status.State {
	case mergestack.StateProven:
		if status.Position == 1 {
			return "", true, nil
		}
	case mergestack.StateEjected:
		// Written on every evaluation: the seat planner, which runs before
		// it, knows only that the lane called the head red.
		c.stageStoreOrShared().NoteTrainEjected(stagelabels.Key(owner+"/"+repo, number), head, mergeTrainStackEjectNote(status), now)
		return requiredCheckFailingPrefix + status.Check, true, nil
	case mergestack.StateUnsupported, mergestack.StatePaused, mergestack.StateNoChecks:
		return fallBack(status.State + ": " + status.Check)
	}
	return c.mergeTrainStackReason(status), true, nil
}

// mergeTrainStackQueuedGate is the stack's gate for the merger-queue lane,
// which does not pass through currentBaseGate. A member the stack would let
// merge still waits for a green, reviewed front that prepared the base, as in
// the other lanes. stacked is false when the stack does not serve the pull
// request; the lane then goes on as without the setting.
func (c *Engine) mergeTrainStackQueuedGate(ctx context.Context, owner, repo, base string, number int, head string, pr *gh.PullRequest) (reason string, stacked bool, err error) {
	if reason := c.trainPRSentBackReason(owner, repo, number, head); reason != "" {
		return reason, true, nil
	}
	reason, stacked, err = c.mergeTrainStackGate(ctx, owner, repo, base, number, head, pr, mergeTrainStackQueuedLane, false)
	if !stacked || reason != "" || err != nil {
		return reason, stacked, err
	}
	return c.preparationOwnerHoldsSuccessor(ctx, owner, repo, base, number), true, nil
}

// requiredCheckFailingPrefix starts the reason of a head whose required
// check is red. An ejected member reads the same: its author owes a fix.
const requiredCheckFailingPrefix = "required-check-failing:"

func (c *Engine) mergeTrainStackReason(s mergestack.Status) string {
	return prstage.MergeTrainStack{State: s.State, Position: s.Position, Of: s.Of, OnTopOf: s.OnTopOf, Check: s.Check}.Reason()
}

// mergeTrainStackRefusal is the wait reason of a merge the last check
// refused, because the proof did not match the base, the head or GitHub's own
// merge result; "" for no refusal.
func (c *Engine) mergeTrainStackRefusal(why string) string {
	if why == "" {
		return ""
	}
	return prstage.MergeTrainStack{State: prstage.MergeTrainStackRefused, Check: why}.Reason()
}

// mergeTrainStackHeadCurrent reports whether head contains base's tip.
func (c *Engine) mergeTrainStackHeadCurrent(ctx context.Context, owner, repo, base, head string) (bool, error) {
	cmp, _, err := c.gh.Repositories.CompareCommits(hgithub.WithRESTCaller(ctx, mergeTrainStackCaller), owner, repo, base, head, &gh.ListOptions{PerPage: 1})
	if err != nil {
		return false, err
	}
	return cmp.GetBehindBy() <= 0, nil
}

// mergeTrainStacksElsewhere counts the other bases of the repository that
// have a stack.
func (c *Engine) mergeTrainStacksElsewhere(owner, repo, key string) (int, error) {
	store := c.preparationStore().trainStacks().store
	keys, err := store.Keys(preparationKey(owner, repo, ""))
	n := 0
	for _, k := range keys {
		if k == key {
			continue
		}
		st, err := store.Load(k)
		if err != nil {
			return 0, err
		}
		if len(st.Slots) > 0 {
			n++
		}
	}
	return n, err
}

// mergeTrainStackRecheckTickets reads the pull requests no lane confirmed
// lately and drops the ones that cannot merge any more, so a closed member
// does not hold its place. One read per member per
// mergeTrainStackTicketFresh.
func (c *Engine) mergeTrainStackRecheckTickets(ctx context.Context, owner, repo, base, key string, now time.Time) {
	stacks := c.preparationStore().trainStacks()
	for _, t := range stacks.ready(key) {
		if now.Sub(t.SeenAt) < mergeTrainStackTicketFresh {
			continue
		}
		pr, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, mergeTrainStackCaller), owner, repo, t.Number)
		if err != nil {
			continue // unknown: MayMerge still guards its merge
		}
		if pr.GetHead().GetSHA() != t.Head || c.preparationInvalidPR(pr, base, false) != "" {
			stacks.drop(key, t.Number, "")
			continue
		}
		t.SeenAt = now
		stacks.mu.Lock()
		stacks.tickets[key][t.Number] = t
		stacks.mu.Unlock()
	}
}

// mergeTrainStackReport logs what a pass did, with the base's totals.
func (c *Engine) mergeTrainStackReport(owner, repo, base string, st mergestack.Stack, events []mergestack.Event) {
	m := st.Metrics
	for _, e := range events {
		args := []any{"repo", owner + "/" + repo, "base", base, "event", e.Kind, "pr", e.Number, "ref", e.Ref, "on_top_of", e.OnTopOf, "detail", e.Detail,
			"rounds", m.Rounds, "merged", m.Merged, "refs_built", m.RefsBuilt, "refs_wasted", m.RefsWasted, "ejected", m.Ejected, "heads_pushed", m.HeadsPushed}
		switch e.Kind {
		case "mismatch", "pause":
			// The base has a tree nobody tested, or the repository's checks do
			// not run on the refs: both are for a person to know.
			c.warn("merge train stack", args...)
		default:
			c.info("merge train stack", args...)
		}
	}
}

// mergeTrainStackEjectNote is the row's sentence for an ejection.
func mergeTrainStackEjectNote(e mergestack.Status) string {
	note := "required check " + e.Check + " failed on the merge result"
	if len(e.OnTopOf) == 0 {
		return note
	}
	on := make([]string, len(e.OnTopOf))
	for i, n := range e.OnTopOf {
		on[i] = "#" + strconv.Itoa(n)
	}
	return note + " on top of " + strings.Join(on, ", ")
}

// mergeTrainStackMayLand is the last word before the merge call: the
// invariant of hivecommons/hive#26315. With stacking on for the repository,
// number merges only when the exact tree the base will have afterwards has
// passed the required checks: its ref proves that (mergestack.Engine.MayMerge)
// or its head contains the base tip and its own checks did. It returns a wait
// for any other case. A pull request the gate sent to the one-at-a-time path
// is judged by that path's rule, as without the setting; the promotion and
// combined-base paths carry their own merge-result checks.
func (c *Engine) mergeTrainStackMayLand(ctx context.Context, owner, repo string, number int, head, method, lane string) error {
	policy, ok := c.mergeTrainStackFor(owner, repo)
	if !ok || lane == lanePromotion || integrationCombinedBaseProvided(ctx) {
		return nil
	}
	pr, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, mergeTrainStackCaller), owner, repo, number)
	if err != nil {
		return err
	}
	base := pr.GetBase().GetRef()
	stacks, key := c.preparationStore().trainStacks(), preparationKey(owner, repo, base)
	if stacks.isFallback(key, number, head) {
		return nil
	}
	unlock := stacks.lock(key)
	defer unlock()
	why, err := c.mergeTrainStackEngine(owner, repo).MayMerge(ctx, key, base, mergestack.Member{Number: number, Head: head, Method: method}, policy.RequiredChecks)
	if err != nil {
		return err
	}
	if why == "" {
		c.info("merge train stack", "repo", owner+"/"+repo, "base", base, "event", "merge", "pr", number, "head", head, "detail", "the merge result is the tested tree")
		return nil
	}
	current, err := c.mergeTrainStackHeadCurrent(ctx, owner, repo, base, head)
	if err != nil {
		return err
	}
	if current {
		return nil
	}
	c.info("merge train stack", "repo", owner+"/"+repo, "base", base, "event", "refused", "pr", number, "head", head, "detail", why)
	// Whatever moved, the next evaluation should look at once.
	stacks.setDue(key, time.Time{})
	return &preparationWait{reason: c.mergeTrainStackRefusal(why)}
}

// mergeTrainStackLanded tells the stack that number merged.
func (c *Engine) mergeTrainStackLanded(ctx context.Context, owner, repo string, number int) {
	if _, ok := c.mergeTrainStackFor(owner, repo); !ok {
		return
	}
	stacks := c.preparationStore().trainStacks()
	keys, err := stacks.store.Keys(preparationKey(owner, repo, ""))
	if err != nil {
		c.warn("merge train stack: ledger unreadable after a merge", "repo", owner+"/"+repo, "pr", number, "error", err)
		return
	}
	for _, key := range keys {
		unlock := stacks.lock(key)
		if err := c.mergeTrainStackEngine(owner, repo).NoteMerged(ctx, key, number); err != nil {
			c.warn("merge train stack: merge not recorded; the next pass discards the stack", "repo", owner+"/"+repo, "pr", number, "error", err)
		}
		unlock()
		stacks.drop(key, number, "")
		stacks.setDue(key, time.Time{})
	}
}

// MergeTrainLastCheck is mergeTrainStackMayLand for a merge that lands a
// pull request outside the engine's own effect path — the hive-merge relay,
// the dashboard's merge-now — installed on the client those paths merge
// through (hgithub.Client.SetMergeTrainLandGate) so it is asked as the last
// thing before their merge call, exactly as executeMergeEffect asks it
// before the engine's own (hivecommons/hive#26341). A repository that did
// not opt in answers nil; a wait the sweep would record becomes a
// *hgithub.MergeTrainStackRefusal so the relay can park the request on it,
// and anything unreadable stays an error the merge fails closed on.
func (c *Engine) MergeTrainLastCheck(ctx context.Context, displayRepo string, number int, head, method, auditPath string) error {
	if !c.ready() {
		return nil
	}
	owner, repo := c.transport.SplitRepo(displayRepo)
	err := c.mergeTrainStackMayLand(ctx, owner, repo, number, head, method, mergeTrainStackOutsideLane)
	if err == nil {
		return nil
	}
	if why := preparationWaitReason(err); why != "" {
		return &hgithub.MergeTrainStackRefusal{Reason: why}
	}
	return err
}

// MergeTrainLanded is mergeTrainStackLanded for the same outside merges: a
// merge that passed MergeTrainLastCheck put the tested tree on the base, and
// the stack records it instead of voiding itself on the next pass.
func (c *Engine) MergeTrainLanded(ctx context.Context, displayRepo string, number int) {
	if !c.ready() {
		return
	}
	owner, repo := c.transport.SplitRepo(displayRepo)
	c.mergeTrainStackLanded(ctx, owner, repo, number)
}

// observeMergeTrainStack drops a member whose lane no longer finds it ready
// at the head it was admitted with.
func (c *Engine) observeMergeTrainStack(lane, owner, repo string, pr *gh.PullRequest, reason string, merged bool, evalErr error) {
	if pr == nil {
		return
	}
	if _, ok := c.mergeTrainStackFor(owner, repo); !ok {
		return
	}
	stacks, key := c.preparationStore().trainStacks(), preparationKey(owner, repo, pr.GetBase().GetRef())
	stacks.mu.Lock()
	t, ok := stacks.tickets[key][pr.GetNumber()]
	stacks.mu.Unlock()
	if !ok || t.Head != pr.GetHead().GetSHA() || (!merged && preparationKeepsOwner(reason, evalErr)) {
		// A listing older than the head the gate admitted says nothing about
		// it, and a push reaches the gate or the recheck by itself.
		return
	}
	stacks.drop(key, pr.GetNumber(), lane)
}

// noteMergeTrainStackHeadPush counts a branch update of a stacked member.
func (c *Engine) noteMergeTrainStackHeadPush(owner, repo string, number int) {
	if _, ok := c.mergeTrainStackFor(owner, repo); !ok {
		return
	}
	stacks := c.preparationStore().trainStacks()
	keys, _ := stacks.store.Keys(preparationKey(owner, repo, ""))
	for _, key := range keys {
		unlock := stacks.lock(key)
		_ = c.mergeTrainStackEngine(owner, repo).NoteHeadPushed(key, number)
		unlock()
	}
}

// stacked reports whether base's ready members are ordered by the stack this
// pass: the train's seats then keep none of them from being evaluated.
func (p *mergeTrainPlan) stacked(base string) bool { return p != nil && p.stackedBases[base] }

// isSibling reports whether number waits behind a front this pass.
func (p *mergeTrainPlan) isSibling(number int) bool {
	if p != nil && p.stackWaits[number] != "" {
		return true
	}
	g, ok := p.group(number)
	return ok && g.Front() != number && !p.stacked(g.Base)
}

// mergeTrainStackPlan marks the bases of prs the stack serves this pass (a
// paused base goes back to seats), or cleans up after a stack that is off.
//
// A member this lane admitted at its listed head, whose ref is still running
// or which waits for a place, cannot merge before the stack is read again. It
// is not evaluated until then (stackWaits): its row keeps its place, and a
// sweep spends no calls on it.
func (c *Engine) mergeTrainStackPlan(ctx context.Context, plan *mergeTrainPlan, prs []*gh.PullRequest) {
	if _, ok := c.mergeTrainStackFor(plan.owner, plan.repo); !ok {
		c.mergeTrainStackCleanUp(ctx, plan.owner, plan.repo)
		return
	}
	policy, _ := c.mergeTrainStackFor(plan.owner, plan.repo)
	stacks, now := c.preparationStore().trainStacks(), c.now()
	plan.stackedBases, plan.stackWaits = map[string]bool{}, map[int]string{}
	ledgers := map[string]mergestack.Stack{}
	for _, pr := range prs {
		base := pr.GetBase().GetRef()
		key := preparationKey(plan.owner, plan.repo, base)
		if _, seen := plan.stackedBases[base]; !seen {
			st, err := stacks.store.Load(key)
			ledgers[base], plan.stackedBases[base] = st, err == nil && !now.Before(st.PausedUntil)
		}
		if !plan.stackedBases[base] || stacks.dueAt(key, now) {
			continue
		}
		stacks.mu.Lock()
		t, ok := stacks.tickets[key][pr.GetNumber()]
		stacks.mu.Unlock()
		if !ok || t.Lane != plan.lane || t.Head != pr.GetHead().GetSHA() {
			continue
		}
		status := ledgers[base].Statuses([]mergestack.Member{t.Member}, policy.planner(), now)[0]
		switch status.State {
		case mergestack.StateTesting, mergestack.StateNoProof, mergestack.StateWaiting:
			plan.stackWaits[pr.GetNumber()] = c.mergeTrainStackReason(status)
		}
	}
}

// mergeTrainStackCleanUp deletes the refs of a repository whose stacks are
// off now: the setting was removed, or GitHub was seen to require up-to-date
// branches. It costs one directory read when there is nothing to do.
func (c *Engine) mergeTrainStackCleanUp(ctx context.Context, owner, repo string) {
	if c == nil || c.gh == nil || c.observeOnly {
		return
	}
	stacks, prefix := c.preparationStore().trainStacks(), preparationKey(owner, repo, "")
	keys, err := stacks.store.Keys(prefix)
	if err != nil {
		c.warn("merge train stack: ledger unreadable", "repo", owner+"/"+repo, "error", err)
		return
	}
	for _, key := range keys {
		st, err := stacks.store.Load(key)
		if err != nil || (len(st.Slots) == 0 && len(st.Doomed) == 0 && st.AfterMerge == 0) {
			continue
		}
		base := strings.TrimPrefix(key, prefix)
		held, release, err := hgithub.AcquireDestinationMerge(ctx, destinationDirectory(c), owner+"/"+repo, base)
		if err != nil {
			continue // a lane is using the base: next pass
		}
		unlock := stacks.lock(key)
		events, err := c.mergeTrainStackEngine(owner, repo).Discard(held, key, "stacking-is-off")
		unlock()
		release()
		if err != nil {
			c.warn("merge train stack: could not discard", "repo", owner+"/"+repo, "base", base, "error", err)
		}
		c.mergeTrainStackReport(owner, repo, base, st, events)
	}
}
