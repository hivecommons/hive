package adjudication

import (
	"fmt"
	"slices"
	"strings"
)

// CheckState is what a forge reports about one check on a commit.
type CheckState string

// The states a check can be in. A check that was skipped, or that finished
// with nothing to say, has passed.
const (
	CheckPassed    CheckState = "passed"
	CheckFailed    CheckState = "failed"
	CheckCancelled CheckState = "cancelled"
	CheckRunning   CheckState = "running"
)

// CheckResult is one check on the judged commit.
type CheckResult struct {
	Name  string
	State CheckState
	// Queue marks the merge queue's own status, which stays pending until the
	// change is approved. Only its waiting is excused, never a failure.
	Queue bool
}

// Review is the hive's review of the judged commit.
type Review struct {
	// Finished is true when every perspective the commit is owed has answered.
	Finished bool
	// Approved is true when the review as a whole approved.
	Approved bool
	// Blocking names the perspectives that did not approve.
	Blocking []string
	// Defects are the titles of the defects any perspective named, also one
	// that approved.
	Defects []string
}

// Facts is what the hive read about an item. The *Read fields, Revision and
// Open refuse an approval when they are left unset, so a read that failed never
// lets one through.
type Facts struct {
	// Type is TypeChange or TypeIssue. An issue has a revision and a level;
	// the rest is about changes.
	Type string
	// Open and Revision are the item as it is now.
	Open     bool
	Revision string
	// Checks are every check on Revision; ChecksRead is false when they could
	// not be read.
	ChecksRead bool
	Checks     []CheckResult
	// RequiredNotReported names the checks the target branch requires that
	// have not reported on Revision; RequiredRead is false when that list
	// could not be read. A check that never started leaves no trace in
	// Checks, so the fact check reads the branch's own list
	// (hivecommons/hive#28819).
	RequiredRead        bool
	RequiredNotReported []string
	Review              Review
	// ChangesRequestedBy are the people whose request for changes stands.
	ChangesRequestedBy []string
	// CommitsRead is false when the commits could not all be read.
	// AICreditLines are the lines in them that credit an AI tool.
	CommitsRead   bool
	AICreditLines []string
	// Paths are the changed files, and PathsRead is false when they could not
	// all be read. The check does not inspect them — workflow files, other
	// protected paths and ADOPTERS changes are flags the row shows, never a
	// refusal (#28737) — but a read that failed still refuses an approval.
	PathsRead bool
	Paths     []string
	// PersonMerges is why this repository's own rules keep the merge for a
	// person ("" when they do not): a breaking change, or a label that says so.
	PersonMerges string
	// Level is the ACMM level in force for this repository, and LevelNeeded
	// the lowest one at which the hive may do what an approval asks for.
	// MergeOff is true when the repository's own switch stops the hive from
	// merging.
	Level       int
	LevelNeeded int
	MergeOff    bool
}

// Fact names what refused an approval.
type Fact string

// Every reason the hive refuses an approval.
const (
	FactRevisionUnread   Fact = "revision_unread"
	FactClosed           Fact = "item_closed"
	FactRevisionMoved    Fact = "revision_moved"
	FactChecksUnread     Fact = "checks_unread"
	FactNoChecks         Fact = "no_checks"
	FactCheckFailed      Fact = "check_failed"
	FactCheckCancelled   Fact = "check_cancelled"
	FactCheckRunning     Fact = "check_running"
	FactRequiredUnread   Fact = "required_checks_unread"
	FactRequiredMissing  Fact = "required_check_not_reported"
	FactReviewUnfinished Fact = "review_unfinished"
	FactReviewBlocks     Fact = "review_blocks"
	FactReviewDefect     Fact = "review_defect"
	FactPersonChanges    Fact = "person_requested_changes"
	FactCommitsUnread    Fact = "commits_unread"
	FactAICredit         Fact = "ai_credit_in_commit"
	FactPathsUnread      Fact = "changed_files_unread"
	FactPersonMerges     Fact = "person_merges"
	FactLevel            Fact = "level_too_low"
	FactMergeOff         Fact = "merging_switched_off"
)

// Refusal is one fact that stops an approval, with a plain sentence.
type Refusal struct {
	Fact   Fact   `json:"fact"`
	Detail string `json:"detail"`
}

// namesShown bounds how many names one sentence lists.
const namesShown = 5

// Check returns every fact that stops an approval of judged, the revision the
// adjudicator read. None means the approval may stand.
//
// Sentinel findings, workflow files and other protected paths, red-team items,
// ADOPTERS changes and untrusted authors never stop one (#28737): they are
// flags the row itself shows, and a row that carries them is never selected in
// advance. Check knows nothing about them.
func Check(judged string, f Facts) []Refusal {
	if f.Revision == "" {
		return []Refusal{{FactRevisionUnread, "Hive could not read the current version of this item."}}
	}
	var out []Refusal
	add := func(fact Fact, format string, args ...any) {
		out = append(out, Refusal{fact, fmt.Sprintf(format, args...)})
	}
	if !f.Open {
		add(FactClosed, "This item is already closed.")
	}
	if !strings.EqualFold(strings.TrimSpace(judged), f.Revision) {
		// Everything below is about the current version, which the
		// adjudicator did not judge.
		add(FactRevisionMoved, "This item changed after the adjudicator read it. It read %s and the current version is %s.", short(judged), short(f.Revision))
		return out
	}
	if f.Level < f.LevelNeeded {
		add(FactLevel, "This repository runs at ACMM level %d. Hive needs level %d to carry out an approval here.", f.Level, f.LevelNeeded)
	}
	if f.Type != TypeChange {
		return out
	}
	if f.Level >= f.LevelNeeded && f.MergeOff {
		add(FactMergeOff, "Merging by Hive is switched off for this repository.")
	}
	out = append(out, checkRuns(f)...)
	out = append(out, checkReview(f)...)
	switch {
	case !f.CommitsRead:
		add(FactCommitsUnread, "Hive could not read all the commits of this change.")
	case len(f.AICreditLines) > 0:
		add(FactAICredit, "A commit credits an AI tool: %q.", clip(f.AICreditLines[0], MaxCheckedRunes))
	}
	if !f.PathsRead {
		add(FactPathsUnread, "Hive could not read the full list of changed files.")
	}
	if f.PersonMerges != "" {
		add(FactPersonMerges, "A person must merge this change: %s.", f.PersonMerges)
	}
	return out
}

func checkRuns(f Facts) []Refusal {
	if !f.ChecksRead {
		return []Refusal{{FactChecksUnread, "Hive could not read the checks on this commit."}}
	}
	byState, ran := map[CheckState][]string{}, 0
	for _, c := range f.Checks {
		if c.Queue && c.State == CheckRunning {
			continue
		}
		if !c.Queue {
			ran++
		}
		byState[c.State] = append(byState[c.State], c.Name)
	}
	var out []Refusal
	for _, s := range []struct {
		state CheckState
		fact  Fact
		text  string
	}{
		{CheckFailed, FactCheckFailed, "failed"},
		{CheckCancelled, FactCheckCancelled, "cancelled before the end"},
		{CheckRunning, FactCheckRunning, "still running"},
	} {
		if list := byState[s.state]; len(list) > 0 {
			slices.Sort(list)
			out = append(out, Refusal{s.fact, fmt.Sprintf("Checks %s on this commit: %s.", s.text, names(list))})
		}
	}
	if ran == 0 {
		out = append(out, Refusal{FactNoChecks, "No check has reported on this commit."})
	}
	if !f.RequiredRead {
		out = append(out, Refusal{FactRequiredUnread, "Hive could not read the checks the target branch requires."})
	} else if len(f.RequiredNotReported) > 0 {
		out = append(out, Refusal{FactRequiredMissing,
			fmt.Sprintf("A check the target branch requires has not reported on this commit: %s.", names(f.RequiredNotReported))})
	}
	return out
}

func checkReview(f Facts) []Refusal {
	var out []Refusal
	switch {
	case !f.Review.Finished:
		out = append(out, Refusal{FactReviewUnfinished, "The review of this commit has not finished."})
	case !f.Review.Approved && len(f.Review.Blocking) == 0:
		out = append(out, Refusal{FactReviewBlocks, "The review of this commit did not approve it."})
	}
	if len(f.Review.Blocking) > 0 {
		out = append(out, Refusal{FactReviewBlocks, "The review of this commit was not approved by: " + names(f.Review.Blocking) + "."})
	}
	if len(f.Review.Defects) > 0 {
		out = append(out, Refusal{FactReviewDefect, "The review named a defect: " + names(f.Review.Defects) + "."})
	}
	if len(f.ChangesRequestedBy) > 0 {
		out = append(out, Refusal{FactPersonChanges, "A person asked for changes and that request still stands: " + names(f.ChangesRequestedBy) + "."})
	}
	return out
}

func names(list []string) string {
	if len(list) <= namesShown {
		return strings.Join(list, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(list[:namesShown], ", "), len(list)-namesShown)
}

// shortLength is how much of a revision a sentence shows.
const shortLength = 10

func short(revision string) string {
	if revision = strings.TrimSpace(revision); len(revision) > shortLength {
		return revision[:shortLength]
	}
	return revision
}
