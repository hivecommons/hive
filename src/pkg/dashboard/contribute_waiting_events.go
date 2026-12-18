package dashboard

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// contributorWaitLookup reports whether login is a registered, unrevoked
// contributor. A variable so tests need no profile files.
var contributorWaitLookup = func(login string) bool {
	p, err := loadContributorProfile(login)
	return err == nil && p != nil && p.TrustTier != contributorTierRevoked
}

type contributorWaitPayload struct {
	Action     string `json:"action"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Issue *struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	} `json:"issue"`
	PullRequest *struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	} `json:"pull_request"`
	RequestedReviewer *struct {
		Login string `json:"login"`
	} `json:"requested_reviewer"`
	Review *struct {
		User *struct {
			Login string `json:"login"`
		} `json:"user"`
	} `json:"review"`
	Comment *struct {
		User *struct {
			Login string `json:"login"`
		} `json:"user"`
	} `json:"comment"`
	Label *struct {
		Name string `json:"name"`
	} `json:"label"`
}

// observeContributorWaitEvent applies one verified webhook delivery to the
// contributor waiting list (hivecommons/hive#25003). It returns "" when the
// delivery changes nothing, "opened" for a new review wait, or "answered:<n>".
func (s *Server) observeContributorWaitEvent(event string, body []byte) string {
	if s == nil {
		return ""
	}
	switch event {
	case "pull_request", "pull_request_review", "issue_comment", "issues":
	default:
		return ""
	}
	var p contributorWaitPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return ""
	}
	repo := strings.TrimSpace(p.Repository.FullName)
	number, url := 0, ""
	switch {
	case p.PullRequest != nil:
		number, url = p.PullRequest.Number, p.PullRequest.HTMLURL
	case p.Issue != nil:
		number, url = p.Issue.Number, p.Issue.HTMLURL
	}
	if repo == "" || number <= 0 {
		return ""
	}
	itemIs := func(r contributorWaitRecord) bool {
		return strings.EqualFold(r.Repo, repo) && r.Number == number
	}
	now := time.Now()
	answered := func(match func(contributorWaitRecord) bool) string {
		if n := s.contributorWaits().answer(match, now); n > 0 {
			return "answered:" + strconv.Itoa(n)
		}
		return ""
	}
	switch event {
	case "pull_request":
		reviewer := ""
		if p.RequestedReviewer != nil {
			reviewer = strings.TrimSpace(p.RequestedReviewer.Login)
		}
		switch p.Action {
		case "review_requested":
			if reviewer == "" || !contributorWaitLookup(reviewer) {
				return ""
			}
			s.openContributorWait(contribWaitKindReview, reviewer, repo, number, url, now)
			return "opened"
		case "review_request_removed":
			return answered(func(r contributorWaitRecord) bool {
				return itemIs(r) && r.Kind == contribWaitKindReview && strings.EqualFold(r.Contributor, reviewer)
			})
		case "closed":
			return answered(itemIs)
		}
	case "pull_request_review":
		if p.Action != "submitted" || p.Review == nil || p.Review.User == nil {
			return ""
		}
		who := strings.TrimSpace(p.Review.User.Login)
		return answered(func(r contributorWaitRecord) bool {
			return itemIs(r) && r.Kind == contribWaitKindReview && strings.EqualFold(r.Contributor, who)
		})
	case "issue_comment":
		if p.Action != "created" || p.Comment == nil || p.Comment.User == nil {
			return ""
		}
		who := strings.TrimSpace(p.Comment.User.Login)
		return answered(func(r contributorWaitRecord) bool {
			return itemIs(r) && strings.EqualFold(r.Contributor, who)
		})
	case "issues":
		switch p.Action {
		case "closed":
			return answered(itemIs)
		case "unlabeled":
			label := (&ContributeWSHub{server: s}).configuredNeedsDecisionLabel()
			if p.Label == nil || !strings.EqualFold(strings.TrimSpace(p.Label.Name), label) {
				return ""
			}
			return answered(func(r contributorWaitRecord) bool {
				return itemIs(r) && r.Kind == contribWaitKindQuestion
			})
		}
	}
	return ""
}
