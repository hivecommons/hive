package adjudication

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/intent"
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
	Name  string     `json:"name"`
	State CheckState `json:"state"`
	// Queue marks the merge queue's own status, which stays pending until the
	// change is approved. Only its waiting is excused, never a failure.
	Queue bool `json:"queue"`
}

// Review is the hive's review of the judged commit.
type Review struct {
	// Finished is true when every perspective the commit is owed has answered.
	Finished bool `json:"finished"`
	// Approved is true when the review as a whole approved.
	Approved bool `json:"approved"`
	// Blocking names the perspectives that did not approve.
	Blocking []string `json:"blocking"`
	// Defects are the titles of the defects any perspective named, also one
	// that approved.
	Defects []string `json:"defects"`
}

// Facts is what the hive read about an item. The *Read fields, Revision, Open
// and AuthorTrusted refuse an approval when they are left unset, so a read that
// failed never lets one through.
type Facts struct {
	// Type is TypeChange or TypeIssue. An issue has a revision, a level and
	// the red-team mark; the rest is about changes.
	Type string `json:"type"`
	// Open and Revision are the item as it is now.
	Open     bool   `json:"open"`
	Revision string `json:"revision"`
	// Checks are every check on Revision; ChecksRead is false when they could
	// not be read.
	ChecksRead bool          `json:"checks_read"`
	Checks     []CheckResult `json:"checks"`
	// RequiredNotReported names the checks the target branch requires that
	// have not reported on Revision; RequiredRead is false when that list
	// could not be read. A check that never started leaves no trace in
	// Checks, so the fact check reads the branch's own list
	// (hivecommons/hive#28819).
	RequiredRead        bool     `json:"required_read"`
	RequiredNotReported []string `json:"required_not_reported"`
	Review              Review   `json:"review"`
	// ChangesRequestedBy are the people whose request for changes stands.
	ChangesRequestedBy []string `json:"changes_requested_by"`
	// CommitsRead is false when the commits could not all be read.
	// AICreditLines are the lines in them that credit an AI tool.
	CommitsRead   bool     `json:"commits_read"`
	AICreditLines []string `json:"ai_credit_lines"`
	// PathsRead is false when the changed files could not all be read.
	// ProtectedPaths are the globs this repository keeps for a person;
	// PipelinePaths are always added.
	PathsRead      bool     `json:"paths_read"`
	Paths          []string `json:"paths"`
	ProtectedPaths []string `json:"protected_paths"`
	// PersonMerges is why this repository's own rules keep the merge for a
	// person ("" when they do not): a breaking change, or a label that says so.
	PersonMerges string `json:"person_merges"`
	// SecurityAlert is why the change carries an open security alert, "" when
	// it carries none.
	SecurityAlert string `json:"security_alert"`
	// RedTeam is true for an item of the red-team lane.
	RedTeam bool `json:"red_team"`
	// Author opened the change; AuthorTrusted is the hive's own answer.
	Author        string `json:"author"`
	AuthorTrusted bool   `json:"author_trusted"`
	// Level is the ACMM level in force for this repository, and LevelNeeded
	// the lowest one at which the hive may do what an approval asks for.
	// MergeOff is true when the repository's own switch stops the hive from
	// merging.
	Level       int  `json:"level"`
	LevelNeeded int  `json:"level_needed"`
	MergeOff    bool `json:"merge_off"`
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
	FactProtectedPath    Fact = "protected_path"
	FactAdopters         Fact = "adopters_change"
	FactPersonMerges     Fact = "person_merges"
	FactSecurityAlert    Fact = "security_alert"
	FactRedTeam          Fact = "red_team_item"
	FactAuthorUntrusted  Fact = "author_not_trusted"
	FactLevel            Fact = "level_too_low"
	FactMergeOff         Fact = "merging_switched_off"
)

// Refusal is one fact that stops an approval, with a plain sentence.
type Refusal struct {
	Fact   Fact   `json:"fact"`
	Detail string `json:"detail"`
}

// PipelinePaths are the files that define a repository's CI on any forge. A
// change to one is merged by a person.
var PipelinePaths = []string{
	".github/workflows/**", ".github/actions/**", ".gitea/workflows/**", ".forgejo/workflows/**",
	".gitlab-ci.yml", ".gitlab/ci/**", ".circleci/**", ".travis.yml", ".woodpecker.yml", ".woodpecker/**", "Jenkinsfile",
}

// adoptersFile is the file, in any folder and any case, only a person changes.
const adoptersFile = "adopters.md"

// namesShown bounds how many names one sentence lists.
const namesShown = 5

// Check returns every fact that stops an approval of judged, the revision the
// adjudicator read. None means the approval may stand.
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
	if f.RedTeam {
		add(FactRedTeam, "This is a red-team item. Only a person approves those.")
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
	protected, adopters := personPaths(f)
	if len(protected) > 0 {
		add(FactProtectedPath, "This change edits files a person must approve: %s.", names(protected))
	}
	if len(adopters) > 0 {
		add(FactAdopters, "This change edits the list of adopters: %s. Only a person approves that.", names(adopters))
	}
	if f.PersonMerges != "" {
		add(FactPersonMerges, "A person must merge this change: %s.", f.PersonMerges)
	}
	if f.SecurityAlert != "" {
		add(FactSecurityAlert, "A security alert is open on this change: %s.", clip(strings.TrimRight(f.SecurityAlert, ". "), MaxCheckedRunes))
	}
	if !f.AuthorTrusted {
		if f.Author == "" {
			add(FactAuthorUntrusted, "Hive does not know who opened this change.")
		} else {
			add(FactAuthorUntrusted, "Hive does not trust changes from %s in this repository.", f.Author)
		}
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

// personPaths returns the changed files a person must approve, and the
// adopters files among the changed ones.
func personPaths(f Facts) (protected, adopters []string) {
	globs := slices.Concat(PipelinePaths, f.ProtectedPaths)
	for _, p := range f.Paths {
		switch {
		case strings.EqualFold(path.Base(p), adoptersFile):
			adopters = append(adopters, p)
		case intent.PathMatchesAny(p, globs):
			protected = append(protected, p)
		}
	}
	return protected, adopters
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
