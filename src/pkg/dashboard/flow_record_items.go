package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

// The long record's items (hivecommons/hive#28911): what the board's rows
// become in the record the Flow card is narrowed with. The record is opened
// beside the history in flow_history.go; this file only maps a board into its
// items.

// flowDefaultWorkflow names the workflow of a repository bound to none.
var flowDefaultWorkflow = sync.OnceValue(func() string {
	p := hivedefault.Profile()
	return p.Name + "@" + p.Version
})

// flowRecordKey names an item in the long record.
func flowRecordKey(kind, repo string, number int) string {
	return strings.ToLower(repo) + "/" + kind + "#" + strconv.Itoa(number)
}

// flowRecordItems are the board's open items as the long record keeps them: an
// item drawn on another item's row has no stage of its own. A change that
// closes an end user's issue is for that end user too.
func flowRecordItems(resp *StageTrackerResponse) []autobalance.FlowItem {
	workflow := func(repo string) string {
		if resp.Workflows != nil {
			if w, ok := resp.Workflows.Repos[repo]; ok && w.Error == "" {
				return w.Name + "@" + w.Version
			}
		}
		return flowDefaultWorkflow()
	}
	key := flowRecordKey
	// The column of a workflow of its own. The monitor's are in Simple.Stage.
	column := func(it StageTrackerItem) string {
		if resp.Workflows == nil {
			return ""
		}
		w := resp.Workflows.Repos[it.Repo]
		if w.Error != "" || w.Hash == resp.Workflows.Default.Hash {
			return ""
		}
		for _, c := range w.Columns {
			if slices.Contains(c.Numbers, it.Stage) {
				return c.Label
			}
		}
		return ""
	}
	created := map[string]time.Time{}
	for _, it := range resp.Items {
		if it.Kind == "issue" && it.CreatedAt != nil {
			created[key("issue", it.Repo, it.Number)] = *it.CreatedAt
		}
	}
	// A change counts from when the issue it belongs to was opened.
	opened := func(it StageTrackerItem) time.Time {
		if at, ok := created[key("issue", it.Repo, it.NestedUnder)]; ok && it.Kind == "pr" {
			return at
		}
		if it.CreatedAt == nil {
			return time.Time{}
		}
		return *it.CreatedAt
	}
	endUser := map[string]bool{}
	for _, it := range resp.Items {
		if it.Kind == "issue" && it.EndUserIssue {
			endUser[key("issue", it.Repo, it.Number)] = true
		}
	}
	rows := map[int]bool{}
	for _, i := range stageTrackerRowIndices(resp.Items) {
		rows[i] = true
	}
	out := make([]autobalance.FlowItem, 0, len(resp.Items))
	for i, it := range resp.Items {
		item := autobalance.FlowItem{Key: key(it.Kind, it.Repo, it.Number), Tags: autobalance.FlowTags{Repo: it.Repo, Workflow: workflow(it.Repo), EndUser: endUser[key("issue", it.Repo, it.Number)] && it.Kind == "issue"}}
		if it.Kind == "pr" {
			item.Tags.EndUser = it.NestedUnder > 0 && endUser[key("issue", it.Repo, it.NestedUnder)]
			for _, issue := range it.LinkedIssues {
				item.Tags.EndUser = item.Tags.EndUser || endUser[key("issue", it.Repo, issue.Number)]
			}
		}
		item.Tags.Author = flowRecordAuthor(it)
		item.Opened = opened(it)
		if rows[i] {
			item.Working = it.HealthGroup == askpolicy.GroupMoving
			if it.Simple != nil {
				item.Stage = it.Simple.Stage
			}
			item.Column = column(it)
		}
		out = append(out, item)
	}
	return out
}

// flowRecordAuthor tells the hive's own items from a contributor's. A producer
// may open an issue under a person's account, so an issue goes by the origin
// its labels name; one filed for a person through the dashboard or the intake
// is that person's. An issue of a bot without an origin is not known to be the
// hive's.
func flowRecordAuthor(it StageTrackerItem) string {
	bot := strings.HasSuffix(strings.ToLower(it.Author), botLoginSuffix)
	switch {
	case it.Kind == "issue" && (it.Origin == config.OriginSourceDashboard || it.Origin == config.OriginSourceIntake):
		return autobalance.FlowAuthorContributor
	case it.Kind == "issue" && it.Origin != "", it.Kind == "pr" && it.AuthorKind == authorKindHive:
		return autobalance.FlowAuthorHive
	case !bot && (it.AuthorKind == authorKindHuman || it.AuthorKind == authorKindClanker):
		return autobalance.FlowAuthorContributor
	}
	return ""
}
