package dashboard

import (
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// StageTrackerWithheld is the ONE admission ladder's refusal projected onto a
// board row (hivecommons/hive#25647): the hive withholds this issue from
// every contributor right now, and this is why — while the row's own stage
// still reads as workable, because the stage labels lag the ledger.
type StageTrackerWithheld struct {
	// Reason is the ladder's refusal code (open_pr_claim, issue_claim,
	// tracker, in_flight, cooldown, …) — the same vocabulary the Withheld
	// panel and the role-work lane carry.
	Reason string `json:"reason"`
	// Filtered is the task_unavailable.filtered key the relay prints for the
	// same refusal ("claimed_by_pr", "excluded", "in_flight", …).
	Filtered string `json:"filtered"`
	// Short is the scannable phrase the row shows beside "Unassigned":
	// "covered by #152", "tracker", "claimed by @Karibhou".
	Short string `json:"short"`
	// Detail is the ladder's full one-line English for the refusal.
	Detail string `json:"detail,omitempty"`
}

// stageTrackerApplyWithheld runs the ONE admission ladder over the tracker's
// actionable issue rows and records each refusal on the row
// (hivecommons/hive#25647). Measured live: a contributor-claimed issue and an
// issue covered by an open PR sat at stage/010-actionable reading "waiting
// for the scanner" while the dispatcher refused both — the operator read the
// board as available work and could not tell why the scanners idled.
//
// The ladder is the same classification the ready-work queue and the
// role-work lanes run (contribute_offerability.go), so the three surfaces
// cannot disagree about what is offerable. A row that already tells its own
// story — a hold pill, a needs-human gate, an enumeration bucket, an advisory
// — keeps it; the withheld badge is for rows that would otherwise claim
// workability.
func (s *Server) stageTrackerApplyWithheld(items []StageTrackerItem, status *StatusPayload, qualify func(string) string) {
	if s == nil || status == nil || len(items) == 0 {
		return
	}
	hub := s.laneAdmissionHub()
	ladder := hub.newAdmissionLadder(time.Now(), status.Repos)
	refusals := map[string]AdmissionWithheldItem{}
	for _, repo := range status.Repos {
		if len(repo.ActionableIssues) == 0 {
			continue
		}
		refusal := ladder.repoRefusal(repo)
		forEachActionableIssue(nil, "", repo.Full, repo.ActionableIssues, func(issue map[string]any, ref worksource.Ref) {
			var w AdmissionWithheldItem
			if refusal != nil {
				// The whole repository is withheld; every issue says so.
				w = withheldCooldownItem(withheldCandidateFrom(repo.Full, ref, issue), refusal.Reason, refusal.Until)
			} else {
				res := ladder.classifyIssue(repo, issue, ref)
				if res.withheld == nil {
					return
				}
				w = *res.withheld
			}
			refusals[strings.ToLower(repo.Full)+"#"+strconv.Itoa(ref.Number)] = w
			if name := strings.ToLower(strings.TrimSpace(repo.Name)); name != "" && name != strings.ToLower(repo.Full) {
				refusals[name+"#"+strconv.Itoa(ref.Number)] = w
			}
		})
	}
	if len(refusals) == 0 {
		return
	}
	for i := range items {
		it := &items[i]
		if it.Kind != "issue" || it.Number <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(it.Repo)) + "#" + strconv.Itoa(it.Number)
		w, ok := refusals[key]
		if !ok && qualify != nil {
			w, ok = refusals[strings.ToLower(strings.TrimSpace(qualify(it.Repo)))+"#"+strconv.Itoa(it.Number)]
		}
		if !ok {
			continue
		}
		// A row that already says why it is parked keeps its own story: the
		// hold pill, the human gate, the enumeration bucket and the advisory
		// note are each a stronger, row-specific signal than the ladder's.
		if it.Hold != nil || it.NeedsHuman || it.OnHold || it.Bucket != "" || it.Advisory != nil {
			continue
		}
		it.Withheld = &StageTrackerWithheld{
			Reason:   w.Reason,
			Filtered: withheldFilteredKey(w.Reason),
			Short:    withheldShortPhrase(w),
			Detail:   w.Detail,
		}
		// The actionable caption is the one that claims workability
		// ("waiting for the scanner to pick it up"): with the ladder
		// refusing the item it must not. The stage itself is untouched —
		// display only, exactly like Umbrella / OwnerOnly.
		if it.Stage == stagelabels.Actionable.Number() {
			it.Caption = "Not offerable right now — " + it.Withheld.Short
			it.Actor = ""
		}
	}
}

// stageTrackerCoveredIssueWord names the issues a PR row's own "Unassigned"
// chevron is holding back: "covers #25244, #25245". The operator reading
// "Unassigned · next: …" beside a non-empty role-work lane concluded the work
// was available; naming the covered issues says why it is not (#25647).
// "" when the PR closes no listed issues.
func stageTrackerCoveredIssueWord(it *StageTrackerItem) string {
	if it == nil || len(it.LinkedIssues) == 0 {
		return ""
	}
	const maxNamed = 2
	numbers := make([]string, 0, len(it.LinkedIssues))
	for _, li := range it.LinkedIssues {
		if li.Number <= 0 || li.State == "closed" {
			continue
		}
		numbers = append(numbers, "#"+strconv.Itoa(li.Number))
	}
	switch {
	case len(numbers) == 0:
		return ""
	case len(numbers) <= maxNamed:
		return "covers " + strings.Join(numbers, ", ")
	default:
		return "covers " + strings.Join(numbers[:maxNamed], ", ") + " +" + strconv.Itoa(len(numbers)-maxNamed)
	}
}
