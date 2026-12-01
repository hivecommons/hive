package gitidentity

import "testing"

func TestSignoffLaneCheckSignoff(t *testing.T) {
	lane := SignoffLane{Name: "scanner", Emails: []string{"scanner@example.com", "bot@example.com"}}
	for _, tc := range []struct {
		name, author, authorEmail, committer, committerEmail, message string
		merge                                                         bool
		want                                                          SignoffViolation
	}{
		{"own signed", "scanner", "scanner@example.com", "scanner", "scanner@example.com", "subject\n\nSigned-off-by: scanner <scanner@example.com>", false, SignoffOK},
		{"case and alternate address", " SCANNER ", " BOT@example.com ", "scanner", "scanner@example.com", "subject\n\nsigned-off-by: Scanner <bot@example.com>", false, SignoffOK},
		{"own missing", "scanner", "scanner@example.com", "scanner", "scanner@example.com", "subject\n\nSigned-off-by: someone <other@example.com>", false, SignoffMissing},
		{"foreign commit", "someone", "other@example.com", "someone", "other@example.com", "subject", false, SignoffOK},
		{"forged author", "someone", "other@example.com", "scanner", "scanner@example.com", "Signed-off-by: scanner <scanner@example.com>", false, SignoffForged},
		{"forged committer", "scanner", "scanner@example.com", "someone", "other@example.com", "Signed-off-by: scanner <scanner@example.com>", false, SignoffForged},
		{"merge exempt", "scanner", "scanner@example.com", "scanner", "scanner@example.com", "subject", true, SignoffOK},
		{"unmatched name", "other", "scanner@example.com", "scanner", "scanner@example.com", "Signed-off-by: scanner <scanner@example.com>", false, SignoffForged},
		{"unmatched email", "scanner", "other@example.com", "scanner", "scanner@example.com", "Signed-off-by: scanner <scanner@example.com>", false, SignoffForged},
		{"malformed trailer", "scanner", "scanner@example.com", "scanner", "scanner@example.com", "Signed-off-by: scanner scanner@example.com", false, SignoffMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := lane.CheckSignoff(tc.author, tc.authorEmail, tc.committer, tc.committerEmail, tc.message, tc.merge); got != tc.want {
				t.Errorf("CheckSignoff() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestExemptLaneIdentity(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "bots.example")
	lane := SignoffLane{Name: "scanner", Emails: []string{"scanner@example.com"}}
	for _, tc := range []struct {
		name, ident, email string
		want               bool
	}{
		{"own lane", "scanner", "scanner@example.com", true},
		{"sibling lane on bot domain", " Fixer ", " fixer@BOTS.example ", true},
		{"sibling name mismatch", "scanner", "fixer@bots.example", false},
		{"foreign domain", "fixer", "fixer@other.example", false},
		{"no at sign", "fixer", "fixer", false},
		{"unsafe local part", "a b", "a b@bots.example", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExemptLaneIdentity(lane, tc.ident, tc.email); got != tc.want {
				t.Errorf("ExemptLaneIdentity(%q, %q) = %v, want %v", tc.ident, tc.email, got, tc.want)
			}
		})
	}
}
