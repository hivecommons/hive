package forge

import (
	"context"
	"fmt"
	"strconv"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/github"
)

// ChangeFacts is what a forge says about one change request right now: its
// head, every check on that head, its commits and its changed files. The Read
// fields are false when that part could not be read in full.
type ChangeFacts struct {
	Open   bool
	Head   string
	Author string
	Title  string
	Labels []string
	// Agent is the hive agent that wrote the change, when it says so.
	Agent string

	ChecksRead bool
	Checks     []adjudication.CheckResult

	// RequiredRead is false when the checks the target branch requires could
	// not be read; RequiredNotReported names those that have not reported on
	// the head. It is a neutral fact, not a check state: a required check
	// that never started leaves no trace in Checks
	// (hivecommons/hive#28819).
	RequiredRead        bool
	RequiredNotReported []string

	CommitsRead    bool
	CommitMessages []string

	PathsRead bool
	Paths     []string
}

// ChangeFactsReader is the OPTIONAL seam the recommendation check reads a
// change request through (hivecommons/hive#28793). id is the forge's own name
// for the change, as opaque text. Only the GitHub adapter implements it today.
// Without it every approval is refused, because no fact can be read.
type ChangeFactsReader interface {
	ReadChangeFacts(ctx context.Context, repo, id string) (ChangeFacts, error)
}

type gitHubChangeFacts struct{ client *github.Client }

// NewGitHubChangeFactsReader reads change facts through the hive's own GitHub
// client. It returns nil without one.
func NewGitHubChangeFactsReader(client *github.Client) ChangeFactsReader {
	if client == nil {
		return nil
	}
	return gitHubChangeFacts{client: client}
}

func (f gitHubChangeFacts) ReadChangeFacts(ctx context.Context, repo, id string) (ChangeFacts, error) {
	number, err := strconv.Atoi(id)
	if err != nil || number <= 0 {
		return ChangeFacts{}, fmt.Errorf("github: %q is not a pull request number", id)
	}
	ev, err := f.client.ReadHeadEvidence(ctx, repo, number)
	if err != nil {
		return ChangeFacts{}, err
	}
	out := ChangeFacts{
		Open: ev.Open, Head: ev.HeadSHA, Author: ev.Author, Title: ev.Title, Labels: ev.Labels, Agent: ev.Agent,
		ChecksRead: ev.ChecksRead, CommitsRead: ev.CommitsRead, CommitMessages: ev.CommitMessages,
		RequiredRead: ev.RequiredRead, RequiredNotReported: ev.RequiredNotReported,
		PathsRead: ev.PathsRead, Paths: ev.Paths,
	}
	for _, c := range ev.Checks {
		out.Checks = append(out.Checks, adjudication.CheckResult{Name: c.Name, State: gitHubCheckState(c), Queue: c.Queue})
	}
	return out, nil
}

func gitHubCheckState(c github.HeadCheck) adjudication.CheckState {
	if !c.Done {
		return adjudication.CheckRunning
	}
	switch c.Conclusion {
	case "success", github.CheckConclusionNeutral, github.CheckConclusionSkipped:
		return adjudication.CheckPassed
	case "cancelled":
		return adjudication.CheckCancelled
	}
	return adjudication.CheckFailed // an ending nobody knows is not a pass
}
