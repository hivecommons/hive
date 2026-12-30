package autobalance

import (
	"strings"
	"time"
)

// The "Your turn" list of the Flow panel (hivecommons/hive#28692): one row per
// item the board asks a person about, with what the adjudicator recommends. The
// board decides which items ask; this only says when a recommendation still
// stands and which rows may be approved together. It knows no forge: ids and
// revisions are opaque strings.

// What an adjudicator can recommend. The record is specified in
// hivecommons/hive#28737.
const (
	RecommendApprove  = "approve"
	RecommendSendBack = "send-back"
	RecommendHold     = "hold"
	RecommendOwner    = "needs-owner"
)

// Flags name what a person must see before approving. A flagged row is never
// selected in advance.
const (
	FlagSecurity  = "Security finding"
	FlagWorkflow  = "Workflow files"
	FlagProtected = "Protected files"
	FlagAdopters  = "ADOPTERS"
	FlagRedTeam   = "Red team"
	FlagUntrusted = "Author not trusted"
)

// Recommendation is what the adjudicator said about one revision of an item.
type Recommendation struct {
	Recommendation string `json:"recommendation"`
	// Reason is one or two sentences.
	Reason string `json:"reason"`
	// Revision is what was judged: the head commit of a change. Empty when it
	// is not on record, which is never so for RecommendApprove.
	Revision string    `json:"revision,omitempty"`
	By       string    `json:"by,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

// TurnFacts are what the hive itself knows about the item's current revision.
type TurnFacts struct {
	Revision string
	// ReviewFinished: the hive's review reached a verdict on this revision.
	ReviewFinished bool
	// ChangeRequest: a review names a defect or asks for changes.
	ChangeRequest bool
	ChecksGreen   bool
	// AICredit: a commit may carry an AI credit line.
	AICredit bool
}

// SettleRecommendation returns the recommendation as it stands now. ok is false when it is
// void: the item has another revision than the one judged. An approval the
// hive's own facts speak against is turned into "needs the owner", whatever
// the adjudicator wrote.
func SettleRecommendation(rec Recommendation, f TurnFacts) (settled Recommendation, ok bool) {
	if strings.TrimSpace(rec.Revision) == "" || rec.Revision != f.Revision {
		return Recommendation{}, false
	}
	switch rec.Recommendation {
	case RecommendSendBack, RecommendHold, RecommendOwner:
		return rec, true
	case RecommendApprove:
	default:
		return Recommendation{}, false
	}
	why := ""
	switch {
	case f.ChangeRequest:
		why = "A review asks for changes."
	case !f.ReviewFinished:
		why = "The review of this version is not finished."
	case f.AICredit:
		why = "A commit may carry an AI credit line."
	case !f.ChecksGreen:
		why = "The checks have not passed."
	}
	if why != "" {
		rec.Recommendation, rec.Reason = RecommendOwner, why
	}
	return rec, true
}

// TurnRow is one item that asks.
type TurnRow struct {
	// Key names the item that asks, as the activity monitor does. Under is the
	// issue it is drawn under, if any.
	Key   string `json:"key"`
	Under string `json:"under,omitempty"`
	Repo  string `json:"repo"`
	ID    string `json:"id"`
	// Type is "issue" or "change", a pull request or a merge request.
	Type          string     `json:"type"`
	Title         string     `json:"title"`
	URL           string     `json:"url,omitempty"`
	Author        string     `json:"author,omitempty"`
	AuthorTrusted bool       `json:"author_trusted"`
	Why           string     `json:"why,omitempty"`
	Since         *time.Time `json:"since,omitempty"`
	Revision      string     `json:"revision,omitempty"`
	Flags         []string   `json:"flags,omitempty"`
	// Recommendation is absent while the adjudicator has not said anything
	// about this revision.
	Recommendation *Recommendation `json:"recommendation,omitempty"`
	// Selectable: the row may be approved together with others.
	Selectable bool `json:"selectable,omitempty"`
}

// MayApproveTogether reports whether a bulk approval may include the row. Only
// a change can be pinned to what was judged, so an issue is decided on its own.
// plainApprove is false when approving the row means something else, such as
// letting its checks run.
func (r TurnRow) MayApproveTogether(plainApprove bool) bool {
	return plainApprove && r.Type == TurnChange && r.Revision != "" && r.Recommendation != nil &&
		r.Recommendation.Recommendation == RecommendApprove && r.Recommendation.Revision == r.Revision
}

// The two types of a TurnRow.
const (
	TurnIssue  = "issue"
	TurnChange = "change"
)
