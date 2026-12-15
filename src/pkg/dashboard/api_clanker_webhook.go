package dashboard

import (
	"encoding/json"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// Webhook intake for the clanker-requested policy (hivecommons/hive#23935).
// A verified `pull_request` "opened" or "reopened" delivery hands the named PR
// to a bounded, de-duplicating worker that runs the same decision and
// executor the poll backstop uses, so a close lands within minutes instead of
// at the next poll. Other pull-request actions, and repositories where the
// policy is off, are ignored. The delivery never blocks the webhook response:
// the handler only enqueues.

// clankerPRActions are the pull_request actions the policy acts on: a new or
// reopened PR. A reopen is handled as a new PR, so it is queued too.
var clankerPRActions = map[string]bool{"opened": true, "reopened": true}

// clankerWebhookPayload is the subset of a pull_request delivery the policy
// needs. The worker re-reads the PR, so the payload only has to identify it
// and name the event and its actor.
type clankerWebhookPayload struct {
	Action     string `json:"action"`
	Number     int    `json:"number"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Sender *struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"sender"`
	PullRequest *struct {
		Number int `json:"number"`
		User   *struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"user"`
		AuthorAssociation string `json:"author_association"`
		Draft             bool   `json:"draft"`
	} `json:"pull_request"`
}

// observeClankerRequestedEvent feeds one verified webhook delivery to the
// clanker-requested policy. It returns "" when the delivery is not for this
// consumer, "scheduled" when the PR was queued, and "dropped" when the queue
// was full (a later poll covers it).
func (s *Server) observeClankerRequestedEvent(event string, body []byte) string {
	if s == nil || s.deps == nil || s.deps.Config == nil || s.deps.ClankerPREvent == nil {
		return ""
	}
	if event != "pull_request" {
		return ""
	}
	var p clankerWebhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return ""
	}
	if !clankerPRActions[strings.TrimSpace(p.Action)] || p.PullRequest == nil {
		return ""
	}
	repo := strings.TrimSpace(p.Repository.FullName)
	number := p.PullRequest.Number
	if number <= 0 {
		number = p.Number
	}
	if repo == "" || number <= 0 {
		return ""
	}
	// A repository where the policy is off is left alone; this keeps a hive
	// that never opted in from queueing anything.
	if s.deps.Config.ClankerRequestedPolicyForRepo(repo).Action == config.ClankerActionOff {
		return ""
	}
	sender := ""
	if p.Sender != nil {
		sender = strings.TrimSpace(p.Sender.Login)
	}
	if !s.deps.ClankerPREvent(repo, number, strings.TrimSpace(p.Action), sender) {
		return "dropped"
	}
	return "scheduled"
}
