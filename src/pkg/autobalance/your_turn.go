package autobalance

import (
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
)

// The "Your turn" list of the Flow panel (hivecommons/hive#28692): one row per
// item the board asks a person about, with what the adjudicator recommends. The
// board decides which items ask and when a recommendation stands
// (pkg/adjudication, specified in hivecommons/hive#28737): the row carries the
// record the board settled, so the one vocabulary governs every approval
// surface. This only says which rows may be approved together. It knows no
// forge: ids and revisions are opaque strings.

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

// Recommendation is what the adjudicator said about one revision of an item,
// as the panel shows it: the settled record (adjudication.Record) in short.
type Recommendation struct {
	// Recommendation is one of adjudication's words: approve, send-back,
	// hold, close or needs-owner.
	Recommendation adjudication.Recommendation `json:"recommendation"`
	// Says is the recommendation in words, when the record has them.
	Says string `json:"says,omitempty"`
	// Shadow: the hive only watches how the adjudicator does
	// (hub.adjudicator_shadow_mode), so nothing may be approved on its word.
	Shadow bool `json:"shadow,omitempty"`
	// Reason is one or two sentences.
	Reason string `json:"reason"`
	// Revision is what was judged: the head commit of a change. Empty when it
	// is not on record, which is never so for an approval.
	Revision string    `json:"revision,omitempty"`
	By       string    `json:"by,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

// TurnRow is one item that asks.
type TurnRow struct {
	// Key names the item that asks, as the activity monitor does. Under is the
	// issue it is drawn under, if any.
	Key   string `json:"key"`
	Under string `json:"under,omitempty"`
	Repo  string `json:"repo"`
	ID    string `json:"id"`
	// Type is adjudication.TypeIssue or adjudication.TypeChange, a pull
	// request or a merge request.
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
	return plainApprove && r.Type == adjudication.TypeChange && r.Revision != "" && r.Recommendation != nil &&
		!r.Recommendation.Shadow && r.Recommendation.Recommendation == adjudication.Approve && r.Recommendation.Revision == r.Revision
}
