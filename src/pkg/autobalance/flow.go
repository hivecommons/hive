package autobalance

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// The Flow panel's advice (hivecommons/hive#28692). AdviseFlow compares what the
// hive produces, works on and merges with the targets the owner set, names the
// stage that limits the flow, and says which producer cadences to move, if
// any. Like Evaluate it is pure: the same readings and targets always give the
// same advice, and nothing here applies it.

const (
	// FlowRestartHold is how long after a restart the readings are not used:
	// the board, the claims and the queues are still being read again.
	FlowRestartHold = 20 * time.Minute
	// FlowCooldown is the least time between two cadence changes. A change
	// takes 30 to 60 minutes to show in the work in progress.
	FlowCooldown = time.Hour
	// flowFloorPct is how far below the in-work target the work must fall
	// before producers run more often. The wide gap between the two is what
	// keeps the advice from swinging back and forth.
	flowFloorPct = 45
	// flowReadyLow is how many ready issues count as "workers have nothing
	// to take".
	flowReadyLow = 5
	// flowPipeDefault is how many pull requests may sit in CI, review and the
	// merge queue when no merge target says how many an hour's merges are.
	flowPipeDefault = 20
	// FlowReadyWait is how long a change the hive's own verdict calls ready
	// may stay open before it counts as not moving: the merge path gets this
	// long to take its turn (hivecommons/hive#28745).
	FlowReadyWait = 15 * time.Minute
)

// flowLadder is the cadences a step moves along. One step is one rung.
var flowLadder = []time.Duration{
	30 * time.Minute, time.Hour, 2 * time.Hour, 3 * time.Hour, 4 * time.Hour, 6 * time.Hour, 8 * time.Hour,
}

// FlowTargets is what the owner asked for; 0 means not set.
type FlowTargets struct {
	MergesMin, MergesMax int
	InWorkMax            int
	PersonMax            int
}

// FlowCadence is one producer the advice may move: its cadence in the
// governor mode in force.
type FlowCadence struct {
	Agent, Mode string
	// Cadence is the value as configured, Every its interval. Every is 0 for
	// one that is paused, continuous or on a schedule: those are the
	// operator's and never moved.
	Cadence string
	Every   time.Duration
}

// FlowStages is how many rows of the board stand at each stage. A row that
// waits for a person or is stuck is counted there and at no other stage.
// Outside (waits for something that is neither the hive nor the owner) and
// Checking (its facts are being read again) are shown to API readers; no rule
// uses them.
type FlowStages struct {
	Ready    int `json:"ready"`
	Working  int `json:"working"`
	CI       int `json:"ci"`
	Review   int `json:"review"`
	Merging  int `json:"merging"`
	Person   int `json:"person"`
	Stuck    int `json:"stuck"`
	Outside  int `json:"outside"`
	Checking int `json:"checking"`
}

// FlowBudget is the forge request budget: what is left of the requests the
// hive may make to its forge until the window starts over
// (hivecommons/hive#28747). It is nil when the forge reports none, and then
// nothing about it shows. Any forge can feed it; the GitHub reader does
// today, and an adapter on another forge that reports one feeds the same
// line.
type FlowBudget struct {
	Remaining int `json:"remaining"` // requests left in the window, when the forge counts them
	Limit     int `json:"limit"`     // the most in one window, when the forge says
	// ResetAt is when the window starts over; nil when the forge does not
	// say, like the payload's other optional times.
	ResetAt *time.Time `json:"reset_at,omitempty"`
	// Critical is set when the reader's own mode for the budget is critical.
	Critical bool `json:"critical,omitempty"`
}

// UsedUp reports whether the budget is spent: the reader's mode is critical,
// or nothing is left. A reset time already passed reads as available again,
// as the reader itself reads it: the window has started over, and the next
// request brings a fresh number.
func (b *FlowBudget) UsedUp(now time.Time) bool {
	if b == nil {
		return false
	}
	if b.ResetAt != nil && !now.Before(*b.ResetAt) {
		return false
	}
	return b.Critical || b.Remaining <= 0
}

// FlowBaseRedFix is the fix under way for a red base branch
// (hivecommons/hive#28743): the open `[shared-ci]` tracking issue the hive
// files for the failure, the open pull request detected as fixing main, or
// both. A zero field is left out of the JSON, so the panel shows only what
// stands.
type FlowBaseRedFix struct {
	Issue    int    `json:"issue,omitempty"` // the open tracking issue, 0 when none
	IssueURL string `json:"issue_url,omitempty"`
	PR       int    `json:"pr,omitempty"` // the open fix pull request, 0 when none
	PRURL    string `json:"pr_url,omitempty"`
}

// UnderWay reports whether a fix is already filed or opened: the panel's
// Start a fix button hides while one is.
func (f *FlowBaseRedFix) UnderWay() bool {
	return f != nil && (f.Issue != 0 || f.PR != 0)
}

// FlowBaseRed is what the panel knows about the primary repository's red
// base branch beyond the fact that it is red
// (hivecommons/hive#28743): which checks fail on it, since when the hive
// has seen one red there, the change that probably caused it and the fix
// under way. Every field but Repo is left out where the hive does not know
// it — the concept is "checks on the base branch", so a forge that reports
// nothing for a commit shows no suspect, no date and no fix, only the
// sentence itself.
type FlowBaseRed struct {
	// Repo is "owner/repo" of the primary repository the sentence is about.
	Repo string `json:"repo"`
	// Checks are the checks failing on the base, sorted.
	Checks []string `json:"checks,omitempty"`
	// Since is when the oldest of them was first seen red on the base, from
	// the first sweep that read it red.
	Since *time.Time `json:"since,omitempty"`
	// Suspect is the likely cause as the panel words it, "#123", and
	// SuspectURL where it is, "" when the cause is not known.
	Suspect    string `json:"suspect,omitempty"`
	SuspectURL string `json:"suspect_url,omitempty"`
	// Fix is what is under way; nil when nothing is.
	Fix *FlowBaseRedFix `json:"fix,omitempty"`
}

// The reasons the panel counts work as not moving
// (hivecommons/hive#28745), in the order a row is asked about them: a row
// counts once, under the first that fits. They key NotMoving.Refs.
const (
	FlowNotMovingReadyNotMerging = "ready-not-merging"
	FlowNotMovingAICreditLine    = "ai-credit-line"
	FlowNotMovingFailedChecks    = "failed-checks"
	FlowNotMovingConflicts       = "conflicts"
	FlowNotMovingDuplicates      = "duplicates"
	FlowNotMovingDisconnected    = "disconnected"
)

// FlowNotMoving is the work that is finished or nearly finished and does not
// move, by reason (hivecommons/hive#28745). Every count comes from the rows
// of the stage tracker's own answer, so the panel and the board cannot
// disagree; a reason with 0 is not shown, and with none the line is not
// there. The hive's automatic paths own every reason, so a number that stays
// up says one of them is failing.
type FlowNotMoving struct {
	// ReadyNotMerging: the hive's own verdict is ready — its one rule's next
	// step is the merge — and the change is still open after FlowReadyWait.
	// Not read from labels: `lgtm` and `approved` are one setup's way to
	// merge (hivecommons/hive#28600).
	ReadyNotMerging int `json:"ready_not_merging,omitempty"`
	// OldestReady is how long the oldest of those has been ready; 0 with none.
	OldestReady time.Duration `json:"oldest_ready,omitempty"`
	// AICreditLine: a commit credits an AI tool, so the squash sign-off check
	// fails; the fix lane rewrites the messages.
	AICreditLine int `json:"ai_credit_line,omitempty"`
	// FailedChecks: checks fail on the head. The hive re-runs a flaky one,
	// up to its limit (decisions.one_rule.limits.rerun_ci).
	FailedChecks int `json:"failed_checks,omitempty"`
	// Conflicts: the head conflicts with, or is behind, its base. The update
	// path rebases it, up to its limit (limits.rebase).
	Conflicts int `json:"conflicts,omitempty"`
	// Duplicates: two changes for one issue. The sweep suggests; a person
	// closes one.
	Duplicates int `json:"duplicates,omitempty"`
	// Disconnected: the workers' loop guard parked the issue — workers left
	// it without a pull request, the turns were spent and the hive asked the
	// owner (simpleKeepUnmoved, hivecommons/hive#28632).
	Disconnected int `json:"disconnected,omitempty"`
	// Refs names the rows each count is made of, per reason above, so a
	// number can open the activity monitor on them ("owner/repo#n", capped).
	Refs map[string][]string `json:"refs,omitempty"`
}

// FlowReadings is what the hive sees now.
type FlowReadings struct {
	Now           time.Time
	StartedAt     time.Time    // when this process started
	Restoring     bool         // the board still shows what it had before a restart
	Stale         bool         // the repository scan is not complete or current
	Drain         bool         // Drain mode holds the producers
	BaseRed       bool         // every open failure on some pull request is the base branch's own
	BaseRedDetail *FlowBaseRed // what the panel knows about that red base (hivecommons/hive#28743); nil when nothing beyond the fact
	Budget        *FlowBudget
	// NoHealth is true when the board carries no health line, so InWork was
	// not counted: the one rule is off and the summary that counts the rows
	// in work never ran (decisions.one_rule.mode=off). The 0 in InWork is a
	// placeholder then, and the rules hold rather than read an empty board.
	NoHealth bool

	MergedLastHour int
	// InWork is how many rows the hive can still move by itself: the health
	// line's Moving count. Held, blocked, stuck and waiting rows are not in it.
	InWork        int
	InWorkHourAgo *int // nil when nothing was sampled then
	// Open is every open issue and change, held and blocked ones too; it
	// feeds the hourly summary only. OpenHourAgo is nil when none was sampled.
	Open          int
	OpenHourAgo   *int
	PersonHourAgo *int
	ByProducers   int // issues opened in the last hour, by who opened them
	ByPeople      int
	Stages        FlowStages
	NotMoving     FlowNotMoving
	LastChange    time.Time // the last cadence change by anyone
	// Cooldown is how long a change holds the advice for; 0 means
	// FlowCooldown. Auto's bounds may set it (governor.flow_balance.bounds.
	// wait_after_change_s), and the same clock rules every holder.
	Cooldown time.Duration
	Cadences []FlowCadence
	// Upgrading is true while an upgrade of the hive itself is being applied.
	// The restart it causes is about to invalidate every reading, so the
	// sentence names it and the advice holds (hivecommons/hive#28744).
	Upgrading bool
	// NoSingleMode is true when the governor resolves its mode per repository,
	// or the mode in force is not one hive.yaml names: there is then no one
	// mode to move, and Cadences is empty for that reason, not because every
	// producer is paused, on a schedule or at the end of the ladder.
	NoSingleMode bool
	// Times is how long items stay at a stage, by its FlowLimit name,
	// RunnerWait how long a job waits for a runner and CISplit how a change's
	// time in checks divides, where Buzzsaw reports that. Not there when not
	// known.
	Times      map[string]FlowTime
	RunnerWait *FlowWait
	CISplit    *FlowCISplit
}

// Flow advice states.
const (
	FlowHold   = "hold"   // the readings cannot be acted on now
	FlowSteady = "steady" // nothing to change
	FlowSlower = "slower" // run producers less often
	FlowFaster = "faster" // run producers more often
)

// Limiting stages.
const (
	FlowLimitProduction = "production"
	FlowLimitClaims     = "claims"
	FlowLimitWork       = "work"
	FlowLimitCI         = "ci"
	FlowLimitReview     = "review"
	FlowLimitMerge      = "merge"
	// FlowLimitReadyNotMerging is the merge limit sharpened: the rows are not
	// merely waiting to merge, the hive's own verdict has been ready for a
	// while and nothing takes its turn (hivecommons/hive#28745). It stands
	// before Review and Merging, so it is the limit when it is the largest.
	FlowLimitReadyNotMerging = "ready-not-merging"
	FlowLimitPerson          = "person"
	FlowLimitStuck           = "stuck"
)

// FlowLimit is the stage that holds the most work, in words with its number.
type FlowLimit struct {
	Stage string `json:"stage"`
	Count int    `json:"count"`
	Line  string `json:"line"`
}

// FlowAdvice is what the panel shows.
type FlowAdvice struct {
	State string     `json:"state"`
	Line  string     `json:"line"`
	Limit *FlowLimit `json:"limit,omitempty"`
	// Changes are the cadences to move. Empty unless State is slower or faster.
	Changes []Change `json:"changes,omitempty"`
	// Until is when a hold with a known end is over.
	Until *time.Time `json:"until,omitempty"`
	// ID names this advice for the apply endpoint: the panel's one button
	// sends it, and an id the hive no longer remembers is refused as stale.
	// The caller stamps it (FlowAdviceID); it is empty when there is nothing
	// to apply.
	ID string `json:"id,omitempty"`
}

// FlowAdviceID names an advice by what it would change, so the same plan
// keeps one id across board builds and a different plan never reuses it.
func FlowAdviceID(changes []Change) string {
	var b strings.Builder
	for _, c := range changes {
		b.WriteString(c.Agent)
		b.WriteString(":")
		b.WriteString(c.Mode)
		b.WriteString(":")
		b.WriteString(c.From)
		b.WriteString(">")
		b.WriteString(c.To)
		b.WriteString(";")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:6])
}

// AdviseFlow is the whole rule table, in the order it is read:
//
//	restart, stale readings, an upgrade of the hive itself, Drain mode,
//	base branch red, forge request budget used up,
//	no count of the work in progress (the one rule is off),
//	change inside the cool-down                -> hold
//	too much in work, or too much waiting on a person,
//	and producers opened it                    -> one step slower
//	little in work, nothing ready, pipe drained,
//	merges below the range                     -> one step faster,
//	  unless changes are ready but not merging (hivecommons/hive#28745)
//	anything else                              -> steady
func AdviseFlow(r FlowReadings, t FlowTargets) FlowAdvice {
	limit := flowLimit(r, t)
	say := func(state, line string) FlowAdvice { return FlowAdvice{State: state, Line: line, Limit: limit} }
	if a, held := flowHeld(r); held {
		a.Limit = limit
		return a
	}
	if why := flowTooMuch(r, t); why != "" {
		if wait := flowSlowerWouldNotHelp(r, t); wait != "" {
			return say(FlowSteady, why+" "+wait)
		}
		changes := flowStep(r.Cadences, true, why)
		if len(changes) == 0 {
			return say(FlowSteady, why+" "+flowNoneMovable(r, "less", "slowest"))
		}
		a := say(FlowSlower, why+" Run the producers one step less often.")
		a.Changes = changes
		return a
	}
	if why := flowTooLittle(r, t); why != "" {
		// Work that is ready but not merging is the merge path's failure, not
		// a lack of work: piling more behind it would only hide it
		// (hivecommons/hive#28745).
		if limit != nil && limit.Stage == FlowLimitReadyNotMerging {
			return say(FlowSteady, why+" Changes are approved but not merging, so running the producers more often would not help.")
		}
		changes := flowStep(r.Cadences, false, why)
		if len(changes) == 0 {
			return say(FlowSteady, why+" "+flowNoneMovable(r, "more", "fastest"))
		}
		a := say(FlowFaster, why+" Run the producers one step more often.")
		a.Changes = changes
		return a
	}
	if t.MergesMin > 0 && r.MergedLastHour < t.MergesMin {
		return say(FlowSteady, fmt.Sprintf("Under target: %d merged in the last hour, the target is at least %d. More production would not help now.", r.MergedLastHour, t.MergesMin))
	}
	return say(FlowSteady, "Within the targets. Nothing to change.")
}

// flowHeld reports the reason not to act on these readings, if there is one.
func flowHeld(r FlowReadings) (FlowAdvice, bool) {
	hold := func(line string, until time.Time) (FlowAdvice, bool) {
		a := FlowAdvice{State: FlowHold, Line: line}
		if !until.IsZero() {
			a.Until = &until
		}
		return a, true
	}
	restartOver := r.StartedAt.Add(FlowRestartHold)
	switch {
	case !r.StartedAt.IsZero() && r.Now.Before(restartOver):
		return hold("The hive restarted a short while ago, so the numbers are not settled yet.", restartOver)
	case r.Restoring || r.Stale:
		return hold("The hive has not finished reading the repositories, so the numbers may be out of date.", time.Time{})
	case r.Upgrading:
		return hold("An upgrade of the hive is being applied, so the numbers are about to change.", time.Time{})
	case r.Drain:
		return hold("Drain mode is on, so the producers are paused.", time.Time{})
	case r.BaseRed:
		return hold("The base branch is failing its own checks. Fix that first: nothing can merge until it passes.", time.Time{})
	case r.Budget.UsedUp(r.Now):
		// The forge stops answering, so the readings stop being current and
		// merges stall; the advice holds until the window resets
		// (hivecommons/hive#28747), with no known end when the forge does
		// not say when that is.
		var reset time.Time
		if r.Budget.ResetAt != nil {
			reset = *r.Budget.ResetAt
		}
		return hold("The hive has used up its requests to the forge, so nothing is changed until it resets.", reset)
	case r.NoHealth:
		return hold("The one rule is off, so the work in progress is not counted.", time.Time{})
	case !r.LastChange.IsZero() && r.Now.Before(r.LastChange.Add(r.cooldown())):
		return hold("A cadence changed in the last "+flowWaitWords(r.cooldown())+". The effect takes that long to show.", r.LastChange.Add(r.cooldown()))
	}
	return FlowAdvice{}, false
}

// flowTooMuch says which ceiling is passed, or "".
func flowTooMuch(r FlowReadings, t FlowTargets) string {
	if t.InWorkMax > 0 && r.InWork > t.InWorkMax {
		return fmt.Sprintf("%d items are in work, the target is at most %d.", r.InWork, t.InWorkMax)
	}
	if t.PersonMax > 0 && r.Stages.Person > t.PersonMax {
		return fmt.Sprintf("%d items wait for a person, the target is at most %d.", r.Stages.Person, t.PersonMax)
	}
	return ""
}

// flowSlowerWouldNotHelp says why a passed ceiling is no reason to slow the
// producers: it is already coming down, or people filed the work.
func flowSlowerWouldNotHelp(r FlowReadings, t FlowTargets) string {
	now, before := r.InWork, r.InWorkHourAgo
	if t.InWorkMax <= 0 || r.InWork <= t.InWorkMax {
		now, before = r.Stages.Person, r.PersonHourAgo
	}
	switch {
	case before != nil && now < *before:
		return fmt.Sprintf("It was %d an hour ago and is coming down, so wait.", *before)
	case r.ByProducers == 0:
		return "The producers opened nothing in the last hour, so slowing them would not help."
	case r.ByPeople > r.ByProducers:
		return fmt.Sprintf("People opened %d of the new issues and the producers %d, so slowing the producers would not help much.", r.ByPeople, r.ByProducers)
	}
	return ""
}

// flowFloor is how little may be in work before more work is wanted.
func flowFloor(t FlowTargets) int { return t.InWorkMax * flowFloorPct / 100 }

// flowTooLittle says that the workers run out of work, or "". Every condition
// must hold: raising production into a backlog in CI or review, or while the
// work in progress is still climbing, only makes the next cut larger.
func flowTooLittle(r FlowReadings, t FlowTargets) string {
	floor := flowFloor(t)
	enough := t.MergesMin // merges an hour that need no more production
	if enough == 0 {
		enough = t.MergesMax
	}
	pipe, pipeMax := r.Stages.CI+r.Stages.Review+r.Stages.Merging, flowPipeDefault
	if enough > 0 {
		pipeMax = enough
	}
	switch {
	case r.InWork >= floor, r.Stages.Ready > flowReadyLow, pipe > pipeMax:
		return ""
	case r.InWorkHourAgo != nil && r.InWork > *r.InWorkHourAgo:
		return ""
	case t.PersonMax > 0 && r.Stages.Person >= t.PersonMax:
		return ""
	case enough > 0 && r.MergedLastHour >= enough:
		return ""
	}
	return fmt.Sprintf("Only %d items are in work, %d of them ready for a worker. Under %d, the workers run out of work.", r.InWork, r.Stages.Ready, floor)
}

// flowStep moves every movable producer one rung, so their shares stay as the
// operator set them.
func flowStep(cadences []FlowCadence, slower bool, why string) []Change {
	var out []Change
	for _, c := range cadences {
		to, ok := flowRung(c.Every, slower)
		if !ok {
			continue
		}
		out = append(out, Change{Agent: c.Agent, Mode: c.Mode, From: c.Cadence, To: flowCadence(to), Reason: why})
	}
	return out
}

// flowNoneMovable says why no producer can be moved one step: with no single
// governor mode in force there is no one mode to move, else every producer is
// paused, on a schedule or at the end of the ladder.
func flowNoneMovable(r FlowReadings, direction, end string) string {
	if r.NoSingleMode {
		return "There is no single governor mode in force, so no producer can be named to run " + direction + " often."
	}
	return "No producer can run " + direction + " often: each one is paused, on a schedule or at its " + end + "."
}

// flowRung is the next rung from every in the asked direction. ok is false at
// the end of the ladder and for a cadence that is not an interval.
func flowRung(every time.Duration, slower bool) (time.Duration, bool) {
	if every <= 0 {
		return 0, false
	}
	if slower {
		for _, rung := range flowLadder {
			if rung > every {
				return rung, true
			}
		}
		return 0, false
	}
	for i := len(flowLadder) - 1; i >= 0; i-- {
		if flowLadder[i] < every {
			return flowLadder[i], true
		}
	}
	return 0, false
}

// flowCadence writes a rung the way hive.yaml does.
func flowCadence(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}

// flowLimit names the stage that holds the flow back: production when the
// workers run out of work, else the stage with the most rows. The later stage
// wins a tie, because work there is closer to done. Work the hive itself calls
// ready that is not merging stands before all of them, Review and Merging
// included, and before production too: more work behind a merge path that
// does not take its turn is not what the flow needs
// (hivecommons/hive#28745). nil while the board is not read.
func flowLimit(r FlowReadings, t FlowTargets) *FlowLimit {
	if r.Restoring || r.Stale {
		return nil
	}
	s := r.Stages
	if ready := r.NotMoving.ReadyNotMerging; ready > 0 &&
		ready >= s.Ready && ready >= s.Working && ready >= s.CI && ready >= s.Review && ready >= s.Merging && ready >= s.Person && ready >= s.Stuck {
		return &FlowLimit{Stage: FlowLimitReadyNotMerging, Count: ready,
			Line: flowLimitNames[FlowLimitReadyNotMerging] + ": " + flowCount(ready, "change is", "changes are") + " approved but not merging."}
	}
	if s.Ready+s.Working+s.CI+s.Review+s.Merging+s.Person+s.Stuck == 0 || flowTooLittle(r, t) != "" {
		return &FlowLimit{Stage: FlowLimitProduction, Count: s.Ready, Line: "Production: " + flowCount(s.Ready, "issue is", "issues are") + " ready for a worker."}
	}
	var top *FlowLimit
	for _, c := range []FlowLimit{
		{FlowLimitMerge, s.Merging, flowCount(s.Merging, "change waits", "changes wait") + " to merge."},
		{FlowLimitReview, s.Review, flowCount(s.Review, "change is", "changes are") + " in review."},
		{FlowLimitCI, s.CI, flowCount(s.CI, "change waits", "changes wait") + " for checks."},
		{FlowLimitPerson, s.Person, flowCount(s.Person, "item waits", "items wait") + " for a person."},
		{FlowLimitStuck, s.Stuck, flowCount(s.Stuck, "item is", "items are") + " stuck."},
		{FlowLimitWork, s.Working, flowCount(s.Working, "item is", "items are") + " being worked on."},
		{FlowLimitClaims, s.Ready, flowCount(s.Ready, "issue waits", "issues wait") + " for a free worker."},
	} {
		if top == nil || c.Count > top.Count {
			top = &c
		}
	}
	top.Line = flowLimitNames[top.Stage] + ": " + top.Line
	return top
}

// flowLimitNames are the stages as the panel names them.
var flowLimitNames = map[string]string{
	FlowLimitMerge: "Merging", FlowLimitReview: "Review", FlowLimitCI: "Checks", FlowLimitPerson: "A person's answer",
	FlowLimitStuck: "Stuck work", FlowLimitWork: "Workers", FlowLimitClaims: "Picking up work",
	// The sharpened merge limit keeps the merge name: the sentence says what
	// the fix is, not which counter fired.
	FlowLimitReadyNotMerging: "Merging",
}

func flowCount(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
