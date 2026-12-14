package prgate

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// GitHub answered "Description doesn't accept 4-byte Unicode" (422) to every
// enforce-mode PR Type status on a 🐛 PR: the verdict summary carries the
// emoji. The posted description must name the type without it.
func TestPlanEnforcePRTypeHasNo4ByteRunes(t *testing.T) {
	for _, tc := range []struct{ title, want string }{
		{"🐛 fix the gate", "Found :bug: PR (bugfix)"},
		{"🌱 bump deps", "Found :seedling: PR (infra)"},
		{"🚀 release v5.1", "Found :rocket: PR (release)"},
		{"🏃 tidy", "Found :seedling: PR (infra)"},
		{"✨ add thing", "Found ✨ PR (feature)"},
		{"⚠ break thing", "Found ⚠ PR (breaking)"},
		{"📖 docs", "Found :book: PR (docs)"},
	} {
		var got string
		for _, st := range Plan(ModeEnforce, tc.title) {
			if !ValidStatusDescription(st.Description) {
				t.Errorf("%q: %s description %q is not one GitHub accepts", tc.title, st.Context, st.Description)
			}
			if st.Context == ContextPRType {
				got = st.Description
			}
		}
		if got != tc.want {
			t.Errorf("%q: PR Type description = %q, want %q", tc.title, got, tc.want)
		}
	}
}

func TestStatusDescriptionTruncatesLongVerdictToTheLimitWithAnEllipsis(t *testing.T) {
	long := "Found 🐛 PR (bugfix) " + strings.Repeat("é", 2*StatusDescriptionMax)
	got := StatusDescription(long)
	if n := utf8.RuneCountInString(got); n > StatusDescriptionMax {
		t.Fatalf("description has %d runes, want at most %d", n, StatusDescriptionMax)
	}
	if !strings.HasSuffix(got, statusEllipsis) || !strings.HasPrefix(got, "Found :bug: PR (bugfix) ") {
		t.Errorf("description = %q, want the shortcode prefix and an ellipsis", got)
	}
	if !ValidStatusDescription(got) {
		t.Errorf("description %q is not valid", got)
	}
	if again := StatusDescription(got); again != got {
		t.Errorf("not idempotent: %q then %q", got, again)
	}
}

func TestStatusDescriptionCases(t *testing.T) {
	exact := strings.Repeat("a", StatusDescriptionMax)
	for _, tc := range []struct{ name, in, want string }{
		{"short text is unchanged", "ok", "ok"},
		{"exactly the limit is unchanged", exact, exact},
		{"one over is cut with an ellipsis", exact + "b", strings.Repeat("a", StatusDescriptionMax-1) + statusEllipsis},
		{"an unknown 4-byte rune becomes U+FFFD", "a😀b", "a�b"},
		{"control characters become spaces", "a\nb\tc", "a b c"},
		{"invalid UTF-8 becomes U+FFFD", "a\xffb", "a�b"},
		{"BMP multi-byte runes count once", strings.Repeat("✨", StatusDescriptionMax), strings.Repeat("✨", StatusDescriptionMax)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StatusDescription(tc.in); got != tc.want {
				t.Errorf("StatusDescription(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if !ValidStatusDescription(StatusDescription(tc.in)) {
				t.Error("result is not a valid description")
			}
		})
	}
}

func TestValidStatusDescriptionRejectsWhatGitHubRejects(t *testing.T) {
	for _, s := range []string{"Found 🐛 PR (bugfix)", strings.Repeat("a", StatusDescriptionMax+1), "a\xffb"} {
		if ValidStatusDescription(s) {
			t.Errorf("ValidStatusDescription(%q) = true", s)
		}
	}
}

// Every verdict in the shared golden corpus, in every mode and in the
// unrecorded wrapper, must yield descriptions GitHub accepts.
func TestGoldenCorpusVerdictsYieldValidDescriptions(t *testing.T) {
	cases := loadCorpus(t)
	if len(cases) < minCorpusCases {
		t.Fatalf("corpus has %d cases, want at least %d", len(cases), minCorpusCases)
	}
	for _, c := range cases {
		for _, s := range []string{c.Type.Summary, c.Issue.Summary} {
			if d := StatusDescription(s); !ValidStatusDescription(d) {
				t.Errorf("title %q: summary %q gives invalid description %q", c.Title, s, d)
			}
		}
		for _, mode := range []Mode{ModeShadow, ModeEnforce} {
			for _, st := range Plan(mode, c.Title) {
				if !ValidStatusDescription(st.Description) {
					t.Errorf("title %q, %s %s: invalid description %q", c.Title, mode, st.Context, st.Description)
				}
			}
		}
	}
	w := unrecordedWrapper([]string{ContextPRType, ContextPRIssue})
	if !ValidStatusDescription(w.Description) {
		t.Errorf("unrecorded wrapper description %q is invalid", w.Description)
	}
}
