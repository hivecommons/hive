package prstage

import (
	"strconv"
	"strings"
)

// The states a MergeTrainStack names: the ones of pkg/mergestack a row can wait
// in, and the lanes' own refusal at the merge call.
const (
	MergeTrainStackTesting  = "testing"
	MergeTrainStackProven   = "proven"
	MergeTrainStackNoProof  = "no-proof"
	MergeTrainStackWaiting  = "waiting"
	MergeTrainStackConflict = "conflict"
	MergeTrainStackStalled  = "stalled"
	MergeTrainStackRefused  = "refused"
)

// Words says where a pull request stands in a merge train
// tested as a stack on throwaway refs (hivecommons/hive#26315): its place,
// the members its ref was built on, and what its ref's checks say.
func (s MergeTrainStack) Words() string {
	clauses := []string{"merge train"}
	if s.Position > 0 {
		clauses = append(clauses, "position "+strconv.Itoa(s.Position)+" of "+strconv.Itoa(s.Of))
	}
	if len(s.OnTopOf) > 0 {
		on := make([]string, len(s.OnTopOf))
		for i, n := range s.OnTopOf {
			on[i] = "#" + strconv.Itoa(n)
		}
		clauses = append(clauses, "tested on top of "+strings.Join(on, ", "))
	} else if s.Position == 1 {
		clauses = append(clauses, "tested on the current base")
	}
	switch s.State {
	case MergeTrainStackTesting:
		clauses = append(clauses, "required checks running")
	case MergeTrainStackProven:
		clauses = append(clauses, "required checks passed, merges when the ones ahead have merged")
	case MergeTrainStackNoProof:
		clauses = append(clauses, "no proof yet: required check "+s.Check+" has not reported on its merge result")
	case MergeTrainStackWaiting:
		clauses = append(clauses, "ready, waiting for a place among the ones being tested")
	case MergeTrainStackConflict:
		clauses = append(clauses, "conflicts there; tried again when the base moves")
	case MergeTrainStackStalled:
		clauses = append(clauses, "tested but did not merge in time; the ones behind it go first for now")
	default:
		clauses = append(clauses, "tested again before it merges: "+strings.ReplaceAll(s.Check, "-", " "))
	}
	return strings.Join(clauses, " \u00b7 ")
}
