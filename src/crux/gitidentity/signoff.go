package gitidentity

import (
	"regexp"
	"strings"
)

var signedOffByRE = regexp.MustCompile(`(?mi)^Signed-off-by:\s*(.*?)\s*<([^<>]+)>\s*$`)

// SignoffLane identifies the names and email addresses a lane may use.
type SignoffLane struct {
	Name   string
	Emails []string
}

// Matches reports whether an identity belongs to the lane.
func (l SignoffLane) Matches(name, email string) bool {
	if !strings.EqualFold(strings.TrimSpace(name), strings.TrimSpace(l.Name)) {
		return false
	}
	for _, want := range l.Emails {
		if strings.EqualFold(strings.TrimSpace(email), strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}

// ExemptLaneIdentity reports whether an identity belongs to the pushing lane
// or to another lane using its agent name and bot-domain email address.
func ExemptLaneIdentity(lane SignoffLane, name, email string) bool {
	if lane.Matches(name, email) {
		return true
	}
	local, domain, ok := strings.Cut(strings.TrimSpace(email), "@")
	if !ok || !strings.EqualFold(domain, BotEmailDomain()) {
		return false
	}
	agent, laneEmail, ok := AgentIdentity(local)
	return ok && strings.EqualFold(strings.TrimSpace(name), agent) && strings.EqualFold(strings.TrimSpace(email), laneEmail)
}

// SignoffViolation is the result of checking a commit against the lane.
type SignoffViolation int

const (
	SignoffOK SignoffViolation = iota
	SignoffMissing
	SignoffForged
)

// CheckSignoff skips merge commits and requires the lane's sign-off exactly
// when it both authored and committed a non-merge commit.
func (l SignoffLane) CheckSignoff(authorName, authorEmail, committerName, committerEmail, message string, merge bool) SignoffViolation {
	if merge {
		return SignoffOK
	}
	own := l.Matches(authorName, authorEmail) && l.Matches(committerName, committerEmail)
	for _, match := range signedOffByRE.FindAllStringSubmatch(message, -1) {
		if l.Matches(match[1], match[2]) {
			if !own {
				return SignoffForged
			}
			return SignoffOK
		}
	}
	if own {
		return SignoffMissing
	}
	return SignoffOK
}
