package prstage

import (
	"fmt"
	"strconv"
	"strings"
)

// MergeTrainStackReasonPrefix starts the lane reason of a pull request that
// is tested in its merge train's stack on throwaway refs
// (hivecommons/hive#26315). It keeps the base-refresh: prefix every reader
// of a wait for the base already understands.
const MergeTrainStackReasonPrefix = "base-refresh:stack:"

// MergeTrainStack is that reason taken apart: where the member stands, what
// its ref was built on, and the check or cause the state names.
//
// Wire form: base-refresh:stack:<state>:<position>/<of>:<n>+<n>:<check>
type MergeTrainStack struct {
	State    string // a mergestack.State* value
	Position int    // 1-based; 0 when the member has no ref
	Of       int
	OnTopOf  []int
	Check    string
}

// Reason is the wire form.
func (s MergeTrainStack) Reason() string {
	on := make([]string, len(s.OnTopOf))
	for i, n := range s.OnTopOf {
		on[i] = strconv.Itoa(n)
	}
	return fmt.Sprintf("%s%s:%d/%d:%s:%s", MergeTrainStackReasonPrefix, s.State, s.Position, s.Of, strings.Join(on, "+"), s.Check)
}

// mergeTrainStackFields is how many colon-separated fields follow the prefix;
// the last one, the check, may itself contain colons.
const mergeTrainStackFields = 4

// ParseMergeTrainStack reads the wire form back.
func ParseMergeTrainStack(reason string) (MergeTrainStack, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(reason), MergeTrainStackReasonPrefix)
	if !ok {
		return MergeTrainStack{}, false
	}
	f := strings.SplitN(rest, ":", mergeTrainStackFields)
	if len(f) != mergeTrainStackFields {
		return MergeTrainStack{}, false
	}
	out := MergeTrainStack{State: f[0], Check: f[3]}
	pos, of, _ := strings.Cut(f[1], "/")
	var err error
	if out.Position, err = strconv.Atoi(pos); err != nil {
		return MergeTrainStack{}, false
	}
	if out.Of, err = strconv.Atoi(of); err != nil {
		return MergeTrainStack{}, false
	}
	if f[2] != "" {
		for _, part := range strings.Split(f[2], "+") {
			n, err := strconv.Atoi(part)
			if err != nil {
				return MergeTrainStack{}, false
			}
			out.OnTopOf = append(out.OnTopOf, n)
		}
	}
	return out, true
}
