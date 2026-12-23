package dashboard

import (
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/mergestack"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// mergeTrainStackCaption says where a pull request stands in a merge train
// tested as a stack on throwaway refs (hivecommons/hive#26315): its place,
// the members its ref was built on, and what its ref's checks say.
func mergeTrainStackCaption(s stageengineprstage.MergeTrainStack) string {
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
	case mergestack.StateTesting:
		clauses = append(clauses, "required checks running")
	case mergestack.StateProven:
		clauses = append(clauses, "required checks passed, merges when the ones ahead have merged")
	case mergestack.StateNoProof:
		clauses = append(clauses, "no proof yet: required check "+s.Check+" has not reported on its merge result")
	case mergestack.StateWaiting:
		clauses = append(clauses, "ready, waiting for a place among the ones being tested")
	case mergestack.StateConflict:
		clauses = append(clauses, "conflicts there; tried again when the base moves")
	case mergestack.StateStalled:
		clauses = append(clauses, "tested but did not merge in time; the ones behind it go first for now")
	default:
		clauses = append(clauses, "tested again before it merges: "+strings.ReplaceAll(s.Check, "-", " "))
	}
	return strings.Join(clauses, " \u00b7 ")
}
