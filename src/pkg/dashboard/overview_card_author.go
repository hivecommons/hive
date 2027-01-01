package dashboard

import (
	"github.com/hivecommons/hive/pkg/github"
)

// Author-kind classification for the overview card's PR rules, split out of
// overview_card.go so that file keeps shrinking (#29479).

// Author kinds the PR rules tell apart.
const (
	cardAuthorHive    = "hive"
	cardAuthorPerson  = "person"
	cardAuthorClanker = "clanker"
	cardAuthorBot     = "bot"
)

// cardPRAuthorKind classifies a PR's author: the hive's own (an agent role,
// App-authored or author/hive), a contributor's agent, a non-hive bot, or a
// person.
func cardPRAuthorKind(pr github.PullRequest) string {
	relayPushed := stageTrackerRelayPushed(pr)
	if !relayPushed && prAgentRole(pr) != "" {
		return cardAuthorHive
	}
	kind, _ := stageTrackerAuthorKind(pr.Labels, pr.Author, pr.AppAuthored, pr.HiveAttributed, relayPushed)
	switch kind {
	case authorKindHive:
		return cardAuthorHive
	case authorKindClanker:
		return cardAuthorClanker
	case authorKindHuman:
		return cardAuthorPerson
	}
	if stageTrackerBotAuthor(pr.Author, kind) {
		return cardAuthorBot
	}
	return cardAuthorPerson
}
