package dashboard

import (
	"encoding/json"
	"math"
)

// Per-role token usage on terminal task reports (hivecommons/hive#22331,
// #22349). The relay reads the token-count fields its CLI's own session
// transcript already exposes (the same files model auto-detection reads,
// #4117) and reports them per role on task_complete / task_failed; the hub
// normalizes, bounds and stores them on the run record. Token counts only,
// never cost: pricing depends on tables the hub owns (pkg/tokens), so cost is
// derived where it is rendered and local models stay comparable on tokens.

// maxRunUsageTokens is the largest per-field token count the hub stores. No
// real run comes near it (a four-hour run at ten thousand tokens a second
// would be 144M); the bound exists so a compromised or buggy relay cannot
// store absurd values, exactly like maxRecordedRunDuration bounds duration_s.
const maxRunUsageTokens = 1_000_000_000

// parseBoundedRunTokenCount parses one wire token count: a non-negative
// integer within maxRunUsageTokens, else not ok (dropped, never stored).
func parseBoundedRunTokenCount(raw json.RawMessage) (int64, bool) {
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, false // non-numeric values are dropped
	}
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value != math.Trunc(value) || value > maxRunUsageTokens {
		return 0, false
	}
	return int64(value), true
}

// RunRoleUsage is one role's token usage as a relay reported it. Fields are
// omitted when the transcript did not expose them; a role the relay never
// mentioned is a nil pointer on RunUsage, so "unknown" never reads as 0.
type RunRoleUsage struct {
	Input      int64 `json:"input_tokens,omitempty"`
	Output     int64 `json:"output_tokens,omitempty"`
	CacheRead  int64 `json:"cache_read_tokens,omitempty"`
	CacheWrite int64 `json:"cache_write_tokens,omitempty"`
}

// RunUsage is the per-role token usage on a terminal task report: the
// executor, the prewalk planner and the advisor. Nil roles (or a nil Usage on
// TaskRunRecord) mean unknown, never zero, so consumers can render "unknown"
// for runs whose relay or backend exposed no token counts. Records written
// before the field existed simply lack it.
type RunUsage struct {
	Executor *RunRoleUsage `json:"executor,omitempty"`
	Prewalk  *RunRoleUsage `json:"prewalk,omitempty"`
	Advisor  *RunRoleUsage `json:"advisor,omitempty"`
}

// known reports whether any role carried at least one count.
func (u *RunUsage) known() bool {
	if u == nil {
		return false
	}
	return u.Executor != nil || u.Prewalk != nil || u.Advisor != nil
}

// totalTokens sums every count the report carried, for a run's grand total.
func (u *RunUsage) totalTokens() int64 {
	if u == nil {
		return 0
	}
	sum := func(r *RunRoleUsage) int64 {
		if r == nil {
			return 0
		}
		return r.Input + r.Output + r.CacheRead + r.CacheWrite
	}
	return sum(u.Executor) + sum(u.Prewalk) + sum(u.Advisor)
}

// maxRunRoleTotalTokens bounds one role's total on the derived token_usage
// report: four count fields, each already bounded by maxRunUsageTokens.
const maxRunRoleTotalTokens = 4 * maxRunUsageTokens

// Totals is the per-role token totals the detailed report carries, in the
// shape the run record's token_usage field (#22335) and rank_by=cost read.
func (u *RunUsage) Totals() RunTokenUsage {
	if u == nil {
		return RunTokenUsage{}
	}
	role := func(r *RunRoleUsage) int64 {
		if r == nil {
			return 0
		}
		return r.Input + r.Output + r.CacheRead + r.CacheWrite
	}
	return RunTokenUsage{Executor: role(u.Executor), Prewalk: role(u.Prewalk), Advisor: role(u.Advisor)}
}

// runTokenUsageOf resolves the per-role totals stored on a run record: an
// explicit token_usage report wins, else the totals derived from the
// detailed usage object. Both forms are bounded - a negative or absurd role
// total is dropped, and a report with nothing usable reads as unknown
// (nil), never zeros - so the values rank_by=cost divides by are always
// ones a relay could plausibly have counted.
func runTokenUsageOf(totals *RunTokenUsage, detail *RunUsage) *RunTokenUsage {
	if totals != nil {
		bounded := RunTokenUsage{
			Executor: boundRunRoleTotal(totals.Executor),
			Prewalk:  boundRunRoleTotal(totals.Prewalk),
			Advisor:  boundRunRoleTotal(totals.Advisor),
		}
		if bounded != (RunTokenUsage{}) {
			return &bounded
		}
		return nil
	}
	if !detail.known() {
		return nil
	}
	derived := detail.Totals()
	bounded := RunTokenUsage{
		Executor: boundRunRoleTotal(derived.Executor),
		Prewalk:  boundRunRoleTotal(derived.Prewalk),
		Advisor:  boundRunRoleTotal(derived.Advisor),
	}
	if bounded == (RunTokenUsage{}) {
		return nil
	}
	return &bounded
}

// boundRunRoleTotal keeps one role's total only when it is a non-negative
// count within maxRunRoleTotalTokens.
func boundRunRoleTotal(v int64) int64 {
	if v < 0 || v > maxRunRoleTotalTokens {
		return 0
	}
	return v
}

// runUsageRoleSlot holds one parsed role object per wire role key while
// UnmarshalJSON decides which roles carry at least one usable count.
type runUsageRoleSlot struct {
	executor, prewalk, advisor *RunRoleUsage
}

// UnmarshalJSON parses a relay-reported usage object defensively: only the
// three known role keys and the four token-count fields are kept, and a field
// survives only when it is a non-negative integer within maxRunUsageTokens.
// Everything else - unknown roles, negative, fractional, non-numeric or
// absurd values - is dropped rather than rejected, so a junk usage object
// never fails the frame carrying it (#22331 acceptance).
func (u *RunUsage) UnmarshalJSON(data []byte) error {
	*u = RunUsage{}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil // an unparseable usage object reads as "not reported"
	}
	slot := runUsageRoleSlot{executor: &RunRoleUsage{}, prewalk: &RunRoleUsage{}, advisor: &RunRoleUsage{}}
	for role, roleRaw := range raw {
		var roleFields map[string]json.RawMessage
		if err := json.Unmarshal(roleRaw, &roleFields); err != nil {
			continue
		}
		var target *RunRoleUsage
		switch role {
		case "executor":
			target = slot.executor
		case "prewalk":
			target = slot.prewalk
		case "advisor":
			target = slot.advisor
		default:
			continue // unknown role keys are dropped, never stored
		}
		for field, fieldRaw := range roleFields {
			n, ok := parseBoundedRunTokenCount(fieldRaw)
			if !ok {
				continue
			}
			switch field {
			case "input_tokens":
				target.Input = n
			case "output_tokens":
				target.Output = n
			case "cache_read_tokens":
				target.CacheRead = n
			case "cache_write_tokens":
				target.CacheWrite = n
			}
		}
	}
	if !slot.knownAny() {
		return nil
	}
	u.Executor = nonEmptyRole(slot.executor)
	u.Prewalk = nonEmptyRole(slot.prewalk)
	u.Advisor = nonEmptyRole(slot.advisor)
	return nil
}

// runUsageFromEvalRoles converts the wire usage map a terminal frame carries
// (EvalUsage, the role-keyed shape the eval family introduced in #22336)
// into the run record's detailed RunUsage (#22331): only the three known
// roles are kept, values are already bounded at parse time, and a map with
// nothing usable yields nil - unknown, never zeros.
func runUsageFromEvalRoles(roles map[string]*EvalRoleUsage) *RunUsage {
	if len(roles) == 0 {
		return nil
	}
	convert := func(r *EvalRoleUsage) *RunRoleUsage {
		if r == nil || *r == (EvalRoleUsage{}) {
			return nil // a role whose every count was dropped is not reported
		}
		return &RunRoleUsage{
			Input:      r.InputTokens,
			Output:     r.OutputTokens,
			CacheRead:  r.CacheReadTokens,
			CacheWrite: r.CacheWriteTokens,
		}
	}
	out := &RunUsage{
		Executor: convert(roles["executor"]),
		Prewalk:  convert(roles["prewalk"]),
		Advisor:  convert(roles["advisor"]),
	}
	if !out.known() {
		return nil
	}
	return out
}

// knownAny reports whether any slot received a count.
func (s runUsageRoleSlot) knownAny() bool {
	return roleKnown(s.executor) || roleKnown(s.prewalk) || roleKnown(s.advisor)
}

func roleKnown(r *RunRoleUsage) bool {
	return r != nil && *r != (RunRoleUsage{})
}

// nonEmptyRole returns the role only when it carries at least one count, so
// a role the relay mentioned without any usable field is absent, not zero.
func nonEmptyRole(r *RunRoleUsage) *RunRoleUsage {
	if !roleKnown(r) {
		return nil
	}
	return r
}
