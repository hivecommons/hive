package logscrub

import (
	"errors"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/internal/testutil"
)

// Fixture values are assembled at runtime so the literal strings never
// resemble a real credential to repository scanners.
var (
	fakeSlackWebhookURL = "https://hooks.slack.com/" + "services/T00000000/B00000000/" + "abcdefghijklmnopqrstuvwx"
	fakeSlackBotToken   = "xox" + "b-123456789012-abcdefghijklmnop"
	fakeSlackAppToken   = "xa" + "pp-123456789012-abcdefghijklmnop"
	fakeSlackUserToken  = "xox" + "p-123456789012-abcdefghijklmnop"
	fakeGitLabToken     = "glp" + "at-" + strings.Repeat("a", 20)
	fakeGoogleAPIKey    = "AIza" + strings.Repeat("A", 35) // AIza + exactly 35 chars
)

func TestScrubStringCredentialPatterns(t *testing.T) {
	cases := []string{
		"github ghp_abcdefghijklmnopqrstuvwxyz123456",
		"gitlab " + fakeGitLabToken,
		"google key gkey " + fakeGoogleAPIKey,
		"oauth gho_abcdefghijklmnopqrstuvwxyz123456",
		"oauth underscore gho_ab_cdEF1234",
		"server ghs_abcdefghijklmnopqrstuvwxyz123456",
		"jwt eyJaaaaaaaaaaaaaaaaaaaa.bbbbbbbbbbbbbbbbbbbb.cccccccccccccccccccc",
		"aws AKIA1234567890ABCDEF",
		"auth Bearer abcdefghijklmnopqrstuvwxyz0123456789",
		"pem -----BEGIN PRIVATE KEY-----\nabc123\n-----END PRIVATE KEY-----",
		"encrypted -----BEGIN ENCRYPTED PRIVATE KEY-----\nabc123\n-----END ENCRYPTED PRIVATE KEY-----",
		"pgp -----BEGIN PGP PRIVATE KEY BLOCK-----\nabc123\n-----END PGP PRIVATE KEY BLOCK-----",
		"canary HIVE-CANARY-0123456789abcdef0123456789abcdef0123456789abcdef",
		"slack hook " + fakeSlackWebhookURL,
		"discord hook https://discord.com/api/webhooks/123456789012345678/abcdefghijklmnopqrstuvwxyz_0123456789",
		"discord app hook https://discordapp.com/api/webhooks/123456789012345678/abcdefghijklmnopqrstuvwxyz_0123456789",
		"slack token " + fakeSlackBotToken,
		"slack app token " + fakeSlackAppToken,
	}
	for _, in := range cases {
		out := ScrubString(in)
		if !strings.Contains(out, redacted) {
			t.Fatalf("%q was not redacted: %q", in, out)
		}
		if strings.Contains(out, "abcdefghijklmnopqrstuvwxyz123456") || strings.Contains(out, "AKIA1234567890ABCDEF") || strings.Contains(out, "abc123") {
			t.Fatalf("secret material leaked after scrub: %q", out)
		}
	}
}

func TestScrubStringWebhookAndSlackPatterns(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "slack hook",
			in:   "url " + fakeSlackWebhookURL,
			want: "url " + redacted,
		},
		{
			name: "discord hook",
			in:   "url https://discord.com/api/webhooks/123456789012345678/abcdefghijklmnopqrstuvwxyz_0123456789",
			want: "url " + redacted,
		},
		{
			name: "discord app hook",
			in:   "url https://discordapp.com/api/webhooks/123456789012345678/abcdefghijklmnopqrstuvwxyz_0123456789",
			want: "url " + redacted,
		},
		{
			name: "slack token",
			in:   "token " + fakeSlackUserToken,
			want: "token " + redacted,
		},
		{
			name: "slack app token",
			in:   "token " + fakeSlackAppToken,
			want: "token " + redacted,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := ScrubString(tt.in); got != tt.want {
				t.Fatalf("ScrubString = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestScrubStringWebhookPatternsLeaveOrdinaryURLs(t *testing.T) {
	cases := []string{
		"https://hooks.slack.com/help",
		"https://hooks.slack.com/services",
		"https://example.com/api/webhooks/123456789012345678/abcdefghijklmnopqrstuvwxyz_0123456789",
		"https://discord.com/developers/docs/resources/webhook",
		"https://discord.com/api/webhooks/not-numeric/abcdefghijklmnopqrstuvwxyz_0123456789",
		"xoxo-ordinary-text",
		"xapp-short",
	}
	for _, in := range cases {
		t.Run(in, func(t *testing.T) {
			if got := ScrubString(in); got != in {
				t.Fatalf("ScrubString altered ordinary value: got %q", got)
			}
		})
	}
}

func TestScrubStringAPIKeyKeepsBoundary(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"short hive key", "sk-hive-qa", redacted},
		{"after space", "key sk-" + "abcdefghijkl", "key " + redacted},
		{"quoted", `KEY='sk-` + `abcdefghijkl'`, `KEY='` + redacted + `'`},
		{"inside identifier", "module task-sk-flow ok", "module task-sk-flow ok"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := ScrubString(tt.in); got != tt.want {
				t.Fatalf("ScrubString = %q, want %q", got, tt.want)
			}
		})
	}
	if got, want := ScrubString("key sk-hive-qa", WithMarkers()), "key <redacted:api-key>"; got != want {
		t.Fatalf("marked = %q, want %q", got, want)
	}
}

func TestScrubStringSlackTokenWithoutDigitIsProse(t *testing.T) {
	for _, in := range []string{"xoxb-abcdefghijklmnop", "xapp-abcdefghijklmnop"} {
		if got := ScrubString(in); got != in {
			t.Fatalf("ScrubString(%q) = %q, want unchanged", in, got)
		}
	}
}

// A Google API key is AIza plus exactly 35 token characters — the shape
// pkg/ioscan masks as secret.google_api_key and the parity pin in
// src/pkg/ioscan/secret_rules_test.go holds to this table. The exact bound
// cuts both ways: prose mentions and shorter fragments are not keys, and a
// longer run is not that shape either (both sides use the same regex).
func TestScrubStringGoogleAPIKeyShape(t *testing.T) {
	if got, want := ScrubString("gkey "+fakeGoogleAPIKey), "gkey "+redacted; got != want {
		t.Fatalf("ScrubString = %q, want %q", got, want)
	}
	if got, want := ScrubString("gkey "+fakeGoogleAPIKey, WithMarkers()), "gkey <redacted:google-api-key>"; got != want {
		t.Fatalf("ScrubString marked = %q, want %q", got, want)
	}
	for _, in := range []string{
		"AIza in prose",
		"AIza" + strings.Repeat("A", 20),
		"AIza" + strings.Repeat("A", 40),
	} {
		t.Run(in, func(t *testing.T) {
			if got := ScrubString(in); got != in {
				t.Fatalf("ScrubString(%q) = %q, want unchanged", in, got)
			}
			if got := ScrubString(in, WithMarkers()); got != in {
				t.Fatalf("ScrubString marked(%q) = %q, want unchanged", in, got)
			}
		})
	}
}

func TestScrubStringMarkedMode(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "github token",
			in:   "token ghs_abcdefghijklmnopqrstuvwxyz123456",
			want: "token <redacted:github-token>",
		},
		{
			name: "bearer token",
			in:   "header Authorization: Bearer test-token-1234567890",
			want: "header Authorization: <redacted:bearer-token>",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := ScrubString(tt.in, WithMarkers()); got != tt.want {
				t.Fatalf("ScrubString marked = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBearerPatternKeepsExistingTokenCharacterCoverage(t *testing.T) {
	cases := []string{
		"Authorization: Bearer _abcdefghijklmnop",
		"Authorization: Bearer -abcdefghijklmnop",
		"Authorization: Bearer .abcdefghijklmnop",
	}
	for _, in := range cases {
		t.Run(in, func(t *testing.T) {
			if got := ScrubString(in, WithMarkers()); got != "Authorization: <redacted:bearer-token>" {
				t.Fatalf("ScrubString marked = %q, want bearer marker", got)
			}
		})
	}
}

func TestScrubStringDefaultKeepsLogRedactionShape(t *testing.T) {
	in := "header Authorization: Bearer test-token-1234567890"
	want := "header Authorization: " + redacted
	if got := ScrubString(in); got != want {
		t.Fatalf("ScrubString default = %q, want %q", got, want)
	}
}

func TestBearerPatternLeavesPlaceholdersUnchanged(t *testing.T) {
	cases := []string{
		`stdin_config="$(printf 'header = "Authorization: Bearer %s"\n' "$LLMMAN_TOKEN_VALUE")"`,
		`header = "Authorization: Bearer %q"`,
		`header = "Authorization: Bearer %v"`,
		`header = "Authorization: Bearer $TOKEN"`,
		`header = "Authorization: Bearer ${TOKEN}"`,
		`header = "Authorization: Bearer {{ .Token }}"`,
	}
	for _, in := range cases {
		t.Run(in, func(t *testing.T) {
			if got := ScrubString(in); got != in {
				t.Fatalf("ScrubString default altered placeholder: got %q", got)
			}
			if got := ScrubString(in, WithMarkers()); got != in {
				t.Fatalf("ScrubString marked altered placeholder: got %q", got)
			}
		})
	}
}

func TestBearerRegressionMarkedMode(t *testing.T) {
	formatLine := `stdin_config="$(printf 'header = "Authorization: Bearer %s"\n' "$LLMMAN_TOKEN_VALUE")"`
	if got := ScrubString(formatLine, WithMarkers()); got != formatLine {
		t.Fatalf("format placeholder line was scrubbed: %q", got)
	}

	fixtureLine := `grep -q 'Authorization: Bearer test-token-1234567890' curl.stdin`
	want := `grep -q 'Authorization: <redacted:bearer-token>' curl.stdin`
	if got := ScrubString(fixtureLine, WithMarkers()); got != want {
		t.Fatalf("fixture bearer token marked = %q, want %q", got, want)
	}
}

func TestScrubStringLeavesOrdinaryHyphenatedWords(t *testing.T) {
	cases := []string{
		"risk-free planning",
		"desk-top notes",
		"task-list item",
		"sk-learn example",
	}
	for _, in := range cases {
		t.Run(in, func(t *testing.T) {
			if got := ScrubString(in, WithMarkers()); got != in {
				t.Fatalf("ScrubString marked altered prose: got %q", got)
			}
			if got := ScrubString(in); got != in {
				t.Fatalf("ScrubString default altered prose: got %q", got)
			}
		})
	}
}

func TestRelayAndGoSecretPatternCategoriesAgree(t *testing.T) {
	// The relay lives in the hive root module, outside src/crux. When this
	// package is built standalone (the published hivecommons/crux copy,
	// #14138) the file is absent and the parity it asserts is hive's to keep,
	// so skip rather than fail there; inside hive the behavioural flag turns
	// a missing file back into a failure.
	const relayPath = "../../../bin/contributor-relay.js"
	body, err := os.ReadFile(relayPath)
	if errors.Is(err, fs.ErrNotExist) {
		testutil.SkipUnlessRequired(t, "relay script "+relayPath+" is not part of the crux module (standalone build)")
	}
	if err != nil {
		t.Fatalf("read relay secret patterns from %s: %v", relayPath, err)
	}

	blockRE := regexp.MustCompile(`(?s)const RELAY_SECRET_PATTERNS = \[(.*?)\n\];`)
	block := blockRE.FindSubmatch(body)
	if block == nil {
		t.Fatalf("RELAY_SECRET_PATTERNS declaration not found in %s", relayPath)
	}
	categoryRE := regexp.MustCompile(`category:\s*'([^']+)'`)
	relayMatches := categoryRE.FindAllSubmatch(block[1], -1)
	if len(relayMatches) == 0 {
		t.Fatalf("RELAY_SECRET_PATTERNS in %s contains no named categories", relayPath)
	}

	goSet := make(map[string]bool, len(secretPatterns))
	var problems []string
	for _, pattern := range secretPatterns {
		if goSet[pattern.category] {
			problems = append(problems, "duplicate pkg/logscrub category "+pattern.category)
		}
		goSet[pattern.category] = true
	}
	relaySet := make(map[string]bool, len(relayMatches))
	for _, match := range relayMatches {
		category := string(match[1])
		if relaySet[category] {
			problems = append(problems, "duplicate relay category "+category)
		}
		relaySet[category] = true
	}

	logscrubRelayParityExempt := map[string]bool{
		"slack-webhook-url":   true,
		"discord-webhook-url": true,
		"slack-token":         true,
		"slack-app-token":     true,
	}

	for category := range goSet {
		if logscrubRelayParityExempt[category] {
			continue
		}
		if !relaySet[category] {
			problems = append(problems, "pkg/logscrub has category "+category+" but the relay does not")
		}
	}
	for category := range relaySet {
		if !goSet[category] {
			problems = append(problems, "relay has category "+category+" but pkg/logscrub does not")
		}
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		t.Fatalf("relay and Go secret-pattern categories have drifted:\n  %s", strings.Join(problems, "\n  "))
	}
}
