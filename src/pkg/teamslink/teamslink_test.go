package teamslink

import (
	"strings"
	"testing"
)

// The recurring Teams link from an Outlook series invite: the thread id is
// percent-encoded (%40 = "@") and the ?context= is a percent-encoded JSON
// blob naming the organizer's tenant.
const recurringMeetupJoin = "https://teams.microsoft.com/l/meetup-join/19%3ameeting_YTc5ZWE0YjctYmVjNi00ZjlkLWJiOGQtNjM5NzVlM2Q4M2Fh%40thread.v2/0?context=%7b%22Tid%22%3a%2272f988bf-86f1-41af-91ab-2d7cd011db47%22%2c%22Oid%22%3a%22d1a2b3c4%22%7d"

func TestIsTeamsHost(t *testing.T) {
	yes := []string{
		"teams.microsoft.com",
		"teams.live.com",
		"gov.teams.microsoft.us",
		"dod.teams.microsoft.us",
		"contoso.teams.microsoft.com",
		"contoso.teams.live.com",
		"TEAMS.MICROSOFT.COM",
	}
	for _, h := range yes {
		if !IsTeamsHost(h) {
			t.Errorf("IsTeamsHost(%q) = false", h)
		}
	}
	no := []string{
		"eviltteams.live.com",
		"teams.microsoft.com.example",
		"evilmicrosooft.com",
		"zoom.us",
		"",
	}
	for _, h := range no {
		if IsTeamsHost(h) {
			t.Errorf("IsTeamsHost(%q) = true", h)
		}
	}
}

func TestCanonical(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		// One-off and recurring long links are already joinable and unchanged.
		{recurringMeetupJoin, recurringMeetupJoin, true},
		{"https://teams.microsoft.com/l/meetup-join/x", "https://teams.microsoft.com/l/meetup-join/x", true},
		// Short link, deep link and government hosts.
		{"https://teams.microsoft.com/meet/1234567890123?p=abc", "https://teams.microsoft.com/meet/1234567890123?p=abc", true},
		{"https://teams.live.com/meet/9876543210", "https://teams.live.com/meet/9876543210", true},
		{"https://teams.microsoft.com/v2/?meetingjoin=true#/meet/1234567890123?p=abc", "https://teams.microsoft.com/v2/?meetingjoin=true#/meet/1234567890123?p=abc", true},
		// The Outlook launcher page is rewritten to its embedded join link.
		{
			"https://teams.microsoft.com/dl/launcher/launcher.html?url=%2F_%23%2Fl%2Fmeetup-join%2F19%3Ameeting_AAAA%40thread.v2%2F0%3Fcontext%3D%7B%22Tid%22%3A%22t%22%7D&type=meetup-join&directDl=true&msLaunch=true",
			`https://teams.microsoft.com/l/meetup-join/19:meeting_AAAA@thread.v2/0?context={"Tid":"t"}`,
			true,
		},
		// A launcher page with no target has nothing to join.
		{"https://teams.microsoft.com/dl/launcher/launcher.html?type=meetup-join", "", false},
		// A launcher whose url is not a join path is not a meeting either.
		{"https://teams.microsoft.com/dl/launcher/launcher.html?url=%2FmeetingOptions%2F", "", false},
		// Not an https Teams link.
		{"http://teams.microsoft.com/l/meetup-join/x", "", false},
		{"https://meet.google.com/abc-defg-hij", "", false},
		{"https://user:pw@teams.microsoft.com/l/meetup-join/x", "", false},
		{"https://teams.microsoft.com:8443/l/meetup-join/x", "", false},
		{"not a url", "", false},
		{"https://teams.microsoft.com/" + strings.Repeat("a", maxLinkLen), "", false},
	}
	for _, c := range cases {
		got, ok := Canonical(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("Canonical(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}
