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

// The egress proxy's cases (crux/proxy push_person_pr_exempt_test.go before
// #20751), against the default bot email domain and the "scanner" lane the
// proxy builds with AgentIdentity.
func TestExemptLaneIdentityDefaultDomain(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	name, email, ok := AgentIdentity("scanner")
	if !ok {
		t.Fatal("no lane identity for scanner")
	}
	lane := SignoffLane{Name: name, Emails: []string{email}}
	for _, tc := range []struct {
		name, ident, email string
		want               bool
	}{
		{"pushing lane", "scanner", "scanner@hive.kubestellar.io", true},
		{"other lane", "reviewer", "reviewer@hive.kubestellar.io", true},
		{"person", "Andy", "andy@example.com", false},
		{"lane name at a foreign domain", "reviewer", "reviewer@example.com", false},
		{"name not the address's lane", "other", "reviewer@hive.kubestellar.io", false},
		{"empty local part", "x", "@hive.kubestellar.io", false},
		{"no at sign", "x", "no-at-sign", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExemptLaneIdentity(lane, tc.ident, tc.email); got != tc.want {
				t.Errorf("ExemptLaneIdentity(%q, %q) = %v, want %v", tc.ident, tc.email, got, tc.want)
			}
		})
	}
}
