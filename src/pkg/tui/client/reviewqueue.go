package client

import (
	"context"
	"strconv"
	"strings"
)

// Review queue (hivecommons/hive#23377): the read-only list of open PRs that
// need operator attention, from GET /api/review/queue
// (src/pkg/dashboard/api_review_queue.go). The TUI reads one page, in the
// order the server ranked it, and never reorders or resolves anything.

const reviewQueuePath = "/api/review/queue"

// ReviewQueueMaxLimit mirrors the server's reviewQueueMaxLimit: the largest
// page it will serve. A larger ?limit is refused with a 400.
const ReviewQueueMaxLimit = 200

// ReviewQueueStage is the slice of an item's stage record the TUI reads.
type ReviewQueueStage struct {
	Stage         string `json:"stage"`
	WaitingOnHive bool   `json:"waiting_on_hive"`
	PastDwell     bool   `json:"past_dwell"`
}

// ReviewQueueSuperseded is set when the PR is announced to be closed as
// superseded once its grace window ends.
type ReviewQueueSuperseded struct {
	Reason    string `json:"reason"`
	CloserPR  int    `json:"closer_pr"`
	CloserURL string `json:"closer_url,omitempty"`
}

// ReviewQueueItem is one row of the queue, trimmed to what the TUI shows.
type ReviewQueueItem struct {
	Position       int                    `json:"position"`
	Repo           string                 `json:"repo"`
	Number         int                    `json:"number"`
	Title          string                 `json:"title"`
	URL            string                 `json:"url,omitempty"`
	Held           bool                   `json:"held,omitempty"`
	Reviewed       bool                   `json:"reviewed"`
	ConfidenceBand string                 `json:"confidence_band"`
	CIState        string                 `json:"ci_state"`
	Reasons        []string               `json:"reasons"`
	Superseded     *ReviewQueueSuperseded `json:"superseded,omitempty"`
	Stage          *ReviewQueueStage      `json:"stage,omitempty"`
	FixesMain      bool                   `json:"fixes_main,omitempty"`
}

// Ref is the item's identity, "owner/repo#N".
func (i ReviewQueueItem) Ref() string {
	return i.Repo + "#" + strconv.Itoa(i.Number)
}

// Action is what the operator has to do with the item. The API carries no
// such field, so it is derived from the item's own signals, most urgent first.
func (i ReviewQueueItem) Action() string {
	switch {
	case i.Superseded != nil:
		return "Decide: close as superseded or keep open"
	case i.Held:
		return "Resolve the hold"
	case i.Stage != nil && i.Stage.WaitingOnHive && i.Stage.PastDwell:
		return "Check the reviewer lane: the hive is holding this PR"
	case i.FixesMain:
		return "Review first: fixes the red default branch"
	case !i.Reviewed:
		return "Review: no verdict yet"
	default:
		return "Review the verdict and merge or send back"
	}
}

// Why is the server's own ranking reasons, joined for one line.
func (i ReviewQueueItem) Why() string {
	var reasons []string
	for _, r := range i.Reasons {
		if r = strings.TrimSpace(r); r != "" {
			reasons = append(reasons, r)
		}
	}
	if len(reasons) == 0 {
		return "no ranking reasons recorded"
	}
	return strings.Join(reasons, "; ")
}

// ReviewQueue is GET /api/review/queue. Items keep the server's order.
type ReviewQueue struct {
	Total    int               `json:"total"`
	HasMore  bool              `json:"has_more"`
	HiveHeld int               `json:"hive_held"`
	Items    []ReviewQueueItem `json:"items"`
}

// ReviewQueue reads the first page of the queue, as large as the server
// allows. A 403 or 5xx comes back as an *APIError.
func (c *Client) ReviewQueue(ctx context.Context) (ReviewQueue, error) {
	var out ReviewQueue
	if err := c.getJSON(ctx, reviewQueuePath+"?limit="+strconv.Itoa(ReviewQueueMaxLimit), &out); err != nil {
		return ReviewQueue{}, err
	}
	return out, nil
}
