package mailin

import (
	"strings"
	"testing"
)

func TestJoinPlatform(t *testing.T) {
	cases := map[string]string{
		"https://meet.google.com/abc-defg-hij":                PlatformGoogleMeet,
		"https://teams.microsoft.com/l/meetup-join/x":         PlatformTeams,
		"https://teams.live.com/meet/9876543210":              PlatformTeams,
		"https://gov.teams.microsoft.us/l/meetup-join/x":      PlatformTeams,
		"https://contoso.teams.microsoft.com/meet/9876543210": PlatformTeams,
		"https://zoom.us/j/123456789":                         PlatformZoom,
		"https://acme.zoom.us/j/123456789?pwd=x":              PlatformZoom,
		"https://zoom.us:443/j/1":                             PlatformZoom,
		"http://meet.google.com/abc-defg-hij":                 "",
		"https://meet.google.com.evil.example/x":              "",
		"https://evilzoom.us/j/1":                             "",
		"https://user:pw@zoom.us/j/1":                         "",
		"https://zoom.us:8443/j/1":                            "",
		"https://":                                            "",
		"https://teams.microsoft.com.example/l/x":             "",
		"https://" + strings.Repeat("a", maxURLLen):           "",
		"https://exa mple.com/%zz":                            "",
	}
	for in, want := range cases {
		if got := joinPlatform(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestFindJoinFallbacks(t *testing.T) {
	// LOCATION wins over DESCRIPTION; a conference field wins over both.
	d := findJoin([]string{"", "not a link"}, "Room 4 / https://meet.google.com/aaa-bbbb-ccc", "https://zoom.us/j/111111111")
	if d.Platform != PlatformGoogleMeet || d.NativeMeetingID != "aaa-bbbb-ccc" {
		t.Fatalf("location: %+v", d)
	}
	d = findJoin([]string{" https://zoom.us/j/222222222?pwd=abc. "}, "https://meet.google.com/aaa-bbbb-ccc", "")
	if d.Platform != PlatformZoom || d.NativeMeetingID != "222222222" || d.Passcode != "abc" {
		t.Fatalf("field: %+v", d)
	}
	// Zoom personal link without an id in the path: id and passcode come
	// from the description lines.
	d = findJoin(nil, "", "Join <https://acme.zoom.us/my/linus>\nMeeting ID: 812 3456 7890\nPasscode: 654321\n")
	if d.URL != "https://acme.zoom.us/my/linus" || d.NativeMeetingID != "81234567890" || d.Passcode != "654321" {
		t.Fatalf("description lines: %+v", d)
	}
	// Google Meet never reads description lines.
	d = findJoin(nil, "", "https://meet.google.com/lookup/xyz\nMeeting ID: 123 456 789\nPassword: secret\n")
	if d.Platform != PlatformGoogleMeet || d.NativeMeetingID != "" || d.Passcode != "" {
		t.Fatalf("meet: %+v", d)
	}
	// Nothing recognisable.
	if d := findJoin(nil, "https://example.com", "call me"); d.URL != "" || d.Platform != "" {
		t.Fatalf("no link: %+v", d)
	}
	// Over-long ids and passcodes are clipped.
	d = findJoin(nil, "", "https://zoom.us/j/123456789?pwd="+strings.Repeat("p", 2*maxSecretLen))
	if len(d.Passcode) != maxSecretLen {
		t.Fatalf("passcode not clipped: %d", len(d.Passcode))
	}
}

// A recurring series carries the same long Teams join link as a one-off: the
// encoded "@" in the thread id and the ?context= JSON must not stop it.
func TestFindJoinRecurringTeams(t *testing.T) {
	link := "https://teams.microsoft.com/l/meetup-join/19%3ameeting_YTc5ZWE0YjctYmVjNi00ZjlkLWJiOGQtNjM5NzVlM2Q4M2Fh%40thread.v2/0?context=%7b%22Tid%22%3a%2272f988bf%22%2c%22Oid%22%3a%22d1a2b3c4%22%7d"
	d := findJoin(nil, "Microsoft Teams Meeting", "Join the meeting now\n<"+link+">\nMeeting ID: 254 545 384 891\nPasscode: x7Yz9Q\n")
	if d.URL != link || d.Platform != PlatformTeams {
		t.Fatalf("recurring teams: %+v", d)
	}
	if d.NativeMeetingID != "254545384891" || d.Passcode != "x7Yz9Q" {
		t.Fatalf("recurring teams id/passcode: %+v", d)
	}
	// The government cloud host is joinable too.
	gov := "https://gov.teams.microsoft.us/l/meetup-join/19%3ameeting_AAAA%40thread.v2/0?context=%7b%7d"
	if d := findJoin(nil, "", gov); d.URL != gov || d.Platform != PlatformTeams {
		t.Fatalf("gov teams: %+v", d)
	}
}

// Outlook sometimes writes its launcher page into DESCRIPTION; its url
// parameter is the real join link and must be what the hive stores.
func TestFindJoinNormalizesTeamsLauncher(t *testing.T) {
	launcher := "https://teams.microsoft.com/dl/launcher/launcher.html?url=%2F_%23%2Fl%2Fmeetup-join%2F19%3Ameeting_AAAA%40thread.v2%2F0%3Fcontext%3D%7B%22Tid%22%3A%22t%22%7D&type=meetup-join&directDl=true&msLaunch=true"
	d := findJoin(nil, "", "Join Microsoft Teams Meeting\n"+launcher+"\n")
	if d.Platform != PlatformTeams {
		t.Fatalf("launcher platform: %+v", d)
	}
	if d.URL != `https://teams.microsoft.com/l/meetup-join/19:meeting_AAAA@thread.v2/0?context={"Tid":"t"}` {
		t.Fatalf("launcher not normalized: %q", d.URL)
	}
	// A launcher with no join link is skipped: a later joinable link wins.
	broken := "https://teams.microsoft.com/dl/launcher/launcher.html?type=meetup-join"
	d = findJoin(nil, "", broken+"\nhttps://teams.microsoft.com/l/meetup-join/x")
	if d.URL != "https://teams.microsoft.com/l/meetup-join/x" {
		t.Fatalf("broken launcher not skipped: %+v", d)
	}
	// Nothing else joinable leaves no link at all, never the launcher page.
	if d := findJoin(nil, "", broken); d.URL != "" || d.Platform != "" {
		t.Fatalf("broken launcher kept: %+v", d)
	}
}
