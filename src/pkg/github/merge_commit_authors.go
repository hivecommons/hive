package github

import (
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/prosefilter"
)

// withCommitAuthors appends a Co-authored-by trailer to a squash message for
// every human who wrote a branch commit and is not the PR author. GitHub adds
// these trailers itself only when it writes the message: once the hive sends
// its own (merge_signoff.go), they are lost, and the person whose commits were
// adopted into someone else's PR gets no credit for the landed change.
//
// A commit whose author GitHub cannot link to an account is skipped, because
// it may be the PR author under another address. So are bots, AI tools and
// anyone the message already credits, matched by address, login or name —
// the same creditedIdentities keys the issue-author credit uses. An empty
// message is left empty: GitHub writes that one, trailers included.
func withCommitAuthors(commits []*gh.RepositoryCommit, prAuthor, message string) string {
	prAuthor = strings.ToLower(strings.TrimSpace(prAuthor))
	if prAuthor == "" || strings.TrimSpace(message) == "" {
		return message
	}
	credited := map[string]bool{"login:" + prAuthor: true}
	for key := range creditedIdentities(message) {
		credited[key] = true
	}
	var added []IssueAuthorCredit
	for _, rc := range commits {
		if rc == nil || len(rc.Parents) > 1 || !isHumanIssueAuthor(rc.GetAuthor()) {
			continue
		}
		author := IssueAuthorCredit{Login: rc.GetAuthor().GetLogin(), ID: rc.GetAuthor().GetID()}
		login := strings.ToLower(strings.TrimSpace(author.Login))
		email := strings.ToLower(strings.TrimSpace(rc.GetCommit().GetAuthor().GetEmail()))
		if credited["login:"+login] || (email != "" && credited[email]) {
			continue
		}
		credited["login:"+login] = true
		// An AI tool is recognized by the name and address on its commit.
		asWritten := "Co-authored-by: " + rc.GetCommit().GetAuthor().GetName() + " <" + email + ">"
		if prosefilter.IsAIAttributionLine(asWritten) {
			continue
		}
		added = append(added, author)
	}
	if len(added) == 0 {
		return message
	}
	message = strings.TrimRight(message, "\n")
	sep := "\n\n"
	if last := message[strings.LastIndex(message, "\n")+1:]; coAuthoredByRE.MatchString(last) {
		sep = "\n"
	}
	return message + sep + creditTrailers(added)
}
