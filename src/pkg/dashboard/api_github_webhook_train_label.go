package dashboard

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/github"
)

// trainAdmissionTimeout bounds the reads and the one label write that put a
// labelled pull request in line.
const trainAdmissionTimeout = 30 * time.Second

// admitLabelledToTrain puts a pull request in line for a merge train when
// somebody other than the hive labels it `lgtm` or `approved` on the forge and
// it now wears both (hivecommons/hive#28920). Tide merges on those labels
// within the minute; if it is faster than this, the pull request merges alone,
// as it did before. Reports whether the merge engine was asked.
func (s *Server) admitLabelledToTrain(event string, body []byte, res github.WebhookEventResult) bool {
	if event != "pull_request" || s == nil || s.deps == nil || s.deps.GHClient == nil {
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
	approval := func(name string) bool {
		return strings.EqualFold(name, stageTrackerProwLgtmLabel) || strings.EqualFold(name, stageTrackerProwApprovedLabel)
	}
	labels := make([]string, 0, len(p.PullRequest.Labels))
	for _, l := range p.PullRequest.Labels {
		labels = append(labels, l.GetName())
	}
	// The hive's own approvals ask before they label.
	if app := s.webhookAppLogin(); !approval(p.Label.GetName()) || (app != "" && strings.EqualFold(p.Sender.GetLogin(), app)) ||
		len(stageTrackerMergeQueueMissingLabels(labels)) > 0 {
		return false
	}
	repo := strings.TrimSpace(res.Repo)
	if repo == "" {
		repo = p.Repository.FullName
	}
	client, number := s.deps.GHClient, p.PullRequest.GetNumber()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), trainAdmissionTimeout)
		defer cancel()
		client.AdmitToTrain(ctx, repo, number)
	}()
	return true
}
