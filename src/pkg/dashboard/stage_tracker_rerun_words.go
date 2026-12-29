package dashboard

import (
	"fmt"
	"strings"
	"time"
)

// What the row of a pull request that holds its base's refresh slot says. It
// read "refreshing onto v6", and the owner asked what that means
// (hivecommons/hive#28018): the hive has merged the latest base into the
// branch and the checks are running once more before it merges. The words say
// that, how far the checks are, and when they take longer than they usually
// do.

// rerunPendingShown is how many of the checks still running a slow re-run's
// hover names.
const rerunPendingShown = 3

// stageTrackerRerunWords is the fact on the chevron and the sentence on its
// hover. Every fact contains " latest ", which the page knows it by.
func stageTrackerRerunWords(it StageTrackerItem, ci StageTrackerActivity) (fact, why string) {
	base := strings.TrimSpace(it.BaseRef)
	p := it.Preparation
	if !p.Refreshing {
		return "getting the latest " + base, "The hive is merging the latest " + base + " into the branch. Its checks then run once more, and it merges."
	}
	started := "The hive merged the latest " + base + " into the branch " + rerunMinutes(p.running) + " ago."
	done := ci.ChecksPassed + ci.ChecksFailed
	if ci.ChecksTotal > 0 && done >= ci.ChecksTotal {
		fact, why = "CI done on latest "+base, started+" Its checks have finished"
		if ci.ChecksFailed > 0 {
			return fact, why + fmt.Sprintf(", and %d of them failed.", ci.ChecksFailed)
		}
		return fact, why + ", and the hive merges it on its next pass."
	}
	fact, why = "CI re-running on latest "+base, started+" Its checks are running once more, and then it merges."
	switch {
	case p.usual > 0 && p.running > p.usual:
		fact += ", longer than usual"
		why += " That is longer than the " + rerunMinutes(p.usual) + " CI usually takes here."
		if names := ci.ChecksPending; len(names) > 0 {
			why += " Still running: " + strings.Join(names[:min(len(names), rerunPendingShown)], ", ")
			if more := len(names) - rerunPendingShown; more > 0 {
				why += fmt.Sprintf(" and %d more", more)
			}
			why += "."
		}
	case p.usual > 0:
		why += " CI usually takes up to " + rerunMinutes(p.usual) + " here."
	}
	if ci.ChecksTotal > 0 {
		fact += fmt.Sprintf(" (%d of %d checks done)", done, ci.ChecksTotal)
	}
	return fact, why
}

// rerunMinutes is a duration in whole minutes, at least one.
func rerunMinutes(d time.Duration) string {
	return fmt.Sprintf("%d min", max(1, int(d.Round(time.Minute)/time.Minute)))
}
