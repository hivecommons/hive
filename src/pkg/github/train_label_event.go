package github

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// trainAdmissionTimeout bounds the reads and the one label write that put a
// labelled pull request in line.
const trainAdmissionTimeout = 30 * time.Second

// AdmitLabelledToTrain puts a pull request in line for a merge train when
// somebody other than the hive labels it `lgtm` or `approved` on the forge and
// it now wears both (hivecommons/hive#28920). Tide merges on those labels
// within the minute; if it is faster than this, the pull request merges alone,
// as it did before. It works in the background and reports whether the merge
// engine is asked.
func (c *Client) AdmitLabelledToTrain(event string, body []byte, res WebhookEventResult) bool {
	if event != "pull_request" || c == nil || c.trainAdmission == nil {
		return false
	}
	var p struct {
		Action      string          `json:"action"`
		Label       *gh.Label       `json:"label"`
		Sender      *gh.User        `json:"sender"`
		PullRequest *gh.PullRequest `json:"pull_request"`
		Repository  struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil || p.Action != "labeled" || p.PullRequest.GetNumber() <= 0 || !strings.EqualFold(p.PullRequest.GetState(), "open") {
		return false
	}
	labels, name := labelNames(p.PullRequest.Labels), p.Label.GetName()
	if !strings.EqualFold(name, prowLgtmLabel) && !strings.EqualFold(name, prowApprovedLabel) {
		return false
	}
	// The hive's own approvals ask before they label.
	if app := strings.TrimSpace(c.AppBotLogin()); (app != "" && strings.EqualFold(p.Sender.GetLogin(), app)) ||
		!issueHasLabel(labels, prowLgtmLabel) || !issueHasLabel(labels, prowApprovedLabel) {
		return false
	}
	repo, number := strings.TrimSpace(res.Repo), p.PullRequest.GetNumber()
	if repo == "" {
		repo = p.Repository.FullName
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), trainAdmissionTimeout)
		defer cancel()
		c.AdmitToTrain(ctx, repo, number)
	}()
	return true
}
