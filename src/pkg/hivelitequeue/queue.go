// Package hivelitequeue is the hive-lite half of the contributor MCP
// (hivecommons/hive#25283, #25290): how an external agent reads, claims,
// heartbeats, submits and releases work on a hive-lite spoke (the reef and
// school spokes) without stepping on hive-lite's own workers.
//
// # Two queues, one lease
//
// hive-lite pools the issues of its spoke repositories that carry the
// `hive-lite/actionable` label. It serves the full hive's contributor relay
// protocol on `/api/contribute/ws`, and a relay's claim is a lease in
// hive-lite's own store: while the lease stands, hive-lite's workers skip the
// item, and when it ends (task_complete, task_failed, task_declined, or no
// progress for 30 minutes) the item is offered again. That lease is the only
// claim hive-lite's workers honour, so it is the only claim this package
// takes. Nothing here writes the `hive-lite/actionable` label: removing it
// does take the item out of hive-lite's pool, but hive-lite records the item
// as closed and restarts it only about ten minutes after the label returns.
//
// # Reading the queue
//
// Offerable reads the spoke queue the way hive-lite does, from the labels
// and claim markers on the issues themselves, so list_tasks can show what a
// claim may actually get. An issue is offerable when it carries
// `hive-lite/actionable` and no hold, needs-human, blocked, claimed-stage or
// claimed-by label, and no live claim marker or assignee. The hive's own
// `stage/010-actionable` label is the same state in the full hive's
// vocabulary; where the two disagree on an issue, Offerable reports the
// drift instead of guessing, because hive-lite only leases what is in its
// pool.
//
// # Claiming through the lease
//
// Client speaks the relay protocol to hive-lite: auth_response, ready,
// task_assign, task_accepted. hive-lite hands out its longest-waiting item,
// so a claim names what it wants and declines anything else; the lease
// hive-lite records is what keeps its workers off the item. The lease
// survives the connection: every later call (Heartbeat, Submit, Release,
// Fail) reconnects, resumes the lease (task_accepted, then task_progress,
// since the two relay handlers in the field re-adopt on different frames)
// and sends its one frame, so an MCP tool call needs no long-lived socket.
//
// Submit reports the PR through task_complete. hive-lite verifies it (open,
// on the spoke's default branch, the contributor's own) and adopts it into
// its normal review and merge lanes; a PR that is never reported is never
// adopted, which is why submit_work must call Submit.
package hivelitequeue

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/issueclaim"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	// ActionableLabel puts an issue in hive-lite's pool. It is the only
	// label hive-lite's lease can take.
	ActionableLabel = "hive-lite/actionable"
	// NeedsHumanLabel is the plain form of StageNeedsHumanLabel.
	NeedsHumanLabel = "needs-human"
	// BlockedLabel is the full hive's workflow park: the label a blocked
	// verdict's relay applies and the hive's blocked sweep lifts when what
	// the issue waits on settles. A blocked issue keeps its actionable
	// label (the block does not move the stage), so the queue must read
	// this label itself or keep offering work no worker can do
	// (hivecommons/hive#29523). Keep the spelling in sync with
	// github.BlockedLabel and contributorqueue's BlockedLabel.
	BlockedLabel = "blocked"
	// ClaimedByPrefix opens the hive/claimed-by-<kind> labels.
	ClaimedByPrefix = "hive/claimed-by-"
	// StagePrefix opens every stage label.
	StagePrefix = stagelabels.Prefix
	// HoldLabelPrefix opens the full hive's hive-scoped hold labels,
	// hive-pause/<hive-id> (github.HiveHoldLabelPrefix).
	HoldLabelPrefix = "hive-pause/"
	// ProvenanceLabelPrefix opens the hive/<hive-id> provenance labels,
	// which name the hive that touched an issue and are never holds.
	ProvenanceLabelPrefix = "hive/"
	// ContributorClaimMarker opens the contributor MCP's own claim ledger
	// marker, `<!-- contributor-claim: <agent>:<expiry RFC3339> -->`, owned
	// by pkg/issueclaim so the writer (pkg/contributorqueue) and this reader
	// cannot drift (hivecommons/hive#29271).
	ContributorClaimMarker = issueclaim.ContributorMarkerPrefix

	// ClaimTTL is how long a hive-lite lease stands without a heartbeat. It
	// is the lease length only; hive claim markers on the issue keep their
	// own expiry, capped at HiveMarkerTTL. A contributor-MCP claim on a
	// spoke repository caps its own stage expiry at ClaimTTL
	// (contributorqueue's spokeTTL) and renews the lease before each stage
	// write, so a stage claim never outlives the lease that backs it.
	ClaimTTL = 30 * time.Minute
	// HiveMarkerTTL caps a `<!-- hive:claim -->` marker's explicit expiry
	// the way every other hive listing surface does (issueclaim.DefaultTTL,
	// 4h). Clamping markers to ClaimTTL instead would read an issue a hive
	// worker claimed 31 minutes ago as free.
	HiveMarkerTTL = issueclaim.DefaultTTL
)

// The full hive's stage labels hive-lite reads, derived from the stage table
// (pkg/stagelabels owns the family; the consumer contract test pins the
// derivation). They are vars, not consts, because the spelling is a function
// of the table.
var (
	// StageActionableLabel is the full hive's name for the same state.
	StageActionableLabel = stagelabels.Actionable.Label()
	// StageClaimedLabel marks an issue another contributor already holds.
	StageClaimedLabel = stagelabels.Claimed.Label()
	// StageNeedsHumanLabel parks an issue for a person: stage/090, spelled
	// `stage/090-ready-for-human-merge` since the stage table renamed it (the
	// retired `stage/090-needs-human` spelling still parks an issue too —
	// labelExclusion reads it through stagelabels.StageOfLabel, which knows
	// the Renames entry).
	StageNeedsHumanLabel = stagelabels.ReadyForHumanMerge.Label()
)

// holdLabels are the full hive's hold labels (github.HoldLabels), matched
// exactly: `threshold-tuning` is not a hold.
var holdLabels = map[string]bool{"hold": true, "on-hold": true, "hold/review": true}

// Exclusion reasons, one per rule in Offerable.
const (
	ExcludeNotPooled    = "not-pooled"     // no hive-lite/actionable label
	ExcludeHold         = "hold"           // a hold, on-hold, hold/review, do-not-merge/ or hive-pause/ label
	ExcludeNeedsHuman   = "needs-human"    // needs-human or the stage/090 park (current or retired spelling)
	ExcludeBlocked      = "blocked-label"  // the full hive's blocked park: the issue waits on something no worker can move
	ExcludeClaimedLabel = "claimed-label"  // stage/020-claimed or hive/claimed-by-*
	ExcludeStage        = "stage-advanced" // any stage label other than 010: the state machine moved on
	ExcludeClaimed      = "claimed"        // a live claim marker or an assignee
)

// Issue is what Offerable needs to know about one spoke-repository issue.
type Issue struct {
	Repo      string
	Number    int
	Title     string
	URL       string
	Labels    []string
	Assignees []string
	// Bodies are the issue body and its comments, oldest first, read for
	// claim and release markers.
	Bodies    []string
	UpdatedAt time.Time
}

// Ref names one issue on a spoke repository.
type Ref struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

// String renders the reference as owner/repo#N.
func (r Ref) String() string { return fmt.Sprintf("%s#%d", r.Repo, r.Number) }

// IsZero reports whether the reference names nothing.
func (r Ref) IsZero() bool { return r.Repo == "" && r.Number == 0 }

// Task is one item a claim may take.
type Task struct {
	Ref
	Title  string   `json:"title"`
	URL    string   `json:"url"`
	Labels []string `json:"labels,omitempty"`
}

// Exclusion is one issue Offerable left out and why.
type Exclusion struct {
	Ref
	Reason string `json:"reason"`
	// Detail names the label, marker holder or assignee that excluded it.
	Detail string `json:"detail,omitempty"`
}

// Drift is one issue where the hive-lite and full-hive actionable labels
// disagree. It is a report, not a task: hive-lite leases only what its own
// label pools, and the hive's stage labels are its state machine, so neither
// side is silently corrected here.
type Drift struct {
	Ref
	// Has is the actionable label the issue carries.
	Has string `json:"has"`
	// Missing is the one it does not.
	Missing string `json:"missing"`
}

// Queue is Offerable's reading of one spoke queue.
type Queue struct {
	Tasks      []Task      `json:"tasks"`
	Exclusions []Exclusion `json:"exclusions,omitempty"`
	Drift      []Drift     `json:"drift,omitempty"`
}

// Offerable reads the spoke queue from the issues as hive-lite would offer
// it: pooled, not held, not parked for a person, not blocked, not claimed.
// Tasks keep the caller's order; hive-lite itself offers longest-waiting
// first, which the labels do not record.
func Offerable(issues []Issue, now time.Time) Queue {
	var q Queue
	for _, is := range issues {
		ref := Ref{Repo: is.Repo, Number: is.Number}
		pooled, stage010 := false, false
		for _, l := range is.Labels {
			switch {
			case strings.EqualFold(l, ActionableLabel):
				pooled = true
			case strings.EqualFold(l, StageActionableLabel):
				stage010 = true
			}
		}
		if pooled != stage010 {
			has, missing := ActionableLabel, StageActionableLabel
			if stage010 {
				has, missing = StageActionableLabel, ActionableLabel
			}
			q.Drift = append(q.Drift, Drift{Ref: ref, Has: has, Missing: missing})
		}
		if !pooled {
			q.Exclusions = append(q.Exclusions, Exclusion{Ref: ref, Reason: ExcludeNotPooled})
			continue
		}
		if reason, detail := labelExclusion(is.Labels); reason != "" {
			q.Exclusions = append(q.Exclusions, Exclusion{Ref: ref, Reason: reason, Detail: detail})
			continue
		}
		if holder, ok := liveClaim(is, now); ok {
			q.Exclusions = append(q.Exclusions, Exclusion{Ref: ref, Reason: ExcludeClaimed, Detail: holder})
			continue
		}
		labels := append([]string(nil), is.Labels...)
		sort.Strings(labels)
		q.Tasks = append(q.Tasks, Task{Ref: ref, Title: is.Title, URL: is.URL, Labels: labels})
	}
	return q
}

// labelExclusion applies the label rules in order of how final they are: a
// hold outranks a park, a park for a person outranks the blocked park, a
// claim outranks a stage.
func labelExclusion(labels []string) (reason, detail string) {
	var needsHuman, blocked, claimed, stage string
	for _, l := range labels {
		low := strings.ToLower(strings.TrimSpace(l))
		switch {
		case isHoldLabel(low):
			return ExcludeHold, l
		case low == NeedsHumanLabel || isStageNeedsHuman(low):
			needsHuman = l
		case low == BlockedLabel:
			blocked = l
		case low == StageClaimedLabel || strings.HasPrefix(low, ClaimedByPrefix):
			claimed = l
		case strings.HasPrefix(low, StagePrefix) && low != StageActionableLabel:
			stage = l
		}
	}
	switch {
	case needsHuman != "":
		return ExcludeNeedsHuman, needsHuman
	case blocked != "":
		return ExcludeBlocked, blocked
	case claimed != "":
		return ExcludeClaimedLabel, claimed
	case stage != "":
		return ExcludeStage, stage
	}
	return "", ""
}

// isStageNeedsHuman reports whether low spells the stage/090 park, current or
// retired: stagelabels.StageOfLabel reads the Renames entry, so an issue
// wearing the retired spelling still parks for a person.
func isStageNeedsHuman(low string) bool {
	s, ok := stagelabels.StageOfLabel(low)
	return ok && s == stagelabels.ReadyForHumanMerge
}

// isHoldLabel mirrors github.HasHoldLabel's rules for the labels this
// package meets: the hold label set, prow's do-not-merge/ labels and the
// hive-scoped hive-pause/<hive-id> label, while a hive/<id> provenance
// label is never a hold whatever the hive ID contains (a hive ID with
// `placeHOLDer` in it once parked 69 items on one spoke).
func isHoldLabel(low string) bool {
	if strings.HasPrefix(low, ProvenanceLabelPrefix) {
		return false
	}
	return holdLabels[low] || strings.HasPrefix(low, stagelabels.DoNotMergeLabel) || strings.HasPrefix(low, HoldLabelPrefix)
}

// liveClaim reports who holds the issue at now: the latest live
// `<!-- hive:claim -->` marker (issueclaim.Resolve with HiveMarkerTTL;
// hive-lite's own leases post this marker for commenting tiers), a live
// `<!-- contributor-claim: <agent>:<expiry> -->` marker, or an assignee. An
// assignee parks the issue for that person for as long as the assignment
// stands, however old it is; only a marker carries an expiry.
//
// Both markers are advisory body text: anyone who can comment can post or
// forge one and so hide an item from this listing. hive-lite's lease is the
// authority on who holds an item; a marker only shapes what list_tasks shows.
func liveClaim(is Issue, now time.Time) (string, bool) {
	if c, ok := issueclaim.Resolve(is.Bodies, is.Assignees, is.UpdatedAt, HiveMarkerTTL, now); ok {
		return c.Identity, true
	}
	for i := len(is.Bodies) - 1; i >= 0; i-- {
		agent, expiry, ok := ParseContributorClaim(is.Bodies[i])
		if !ok {
			continue
		}
		if now.Before(expiry) {
			return agent, true
		}
		break
	}
	for _, login := range is.Assignees {
		if login = strings.TrimSpace(login); login != "" {
			return login, true
		}
	}
	return "", false
}

// ParseContributorClaim reads the contributor MCP's claim ledger marker,
// `<!-- contributor-claim: <agent>:<expiry RFC3339> -->`, with the one parser
// the writer also uses (issueclaim.ParseContributorMarker): the agent identity
// is `<sponsor>/<name>`; the expiry follows the first colon.
func ParseContributorClaim(body string) (agent string, expiry time.Time, ok bool) {
	return issueclaim.ParseContributorMarker(body)
}

// ContributorClaimMarkerFor renders the contributor MCP's claim ledger
// marker for ParseContributorClaim to read back.
func ContributorClaimMarkerFor(agent string, expiry time.Time) string {
	return issueclaim.ContributorMarker(agent, expiry)
}
