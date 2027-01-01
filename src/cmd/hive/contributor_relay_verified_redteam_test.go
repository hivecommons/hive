package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard"
)

// Red team S01: contributorRelayVerified (merge_eligibility.go) is the PR
// decision paths' registry read — github_client_config.go installs it as the
// client's IsVerifiedRelayContributorLogin, and pr_decision_operator consults
// that before a pull request by an otherwise unknown author takes a direction.
// The contributor store is keyed by a SELF-ASSERTED login (POST
// /api/contribute/register accepts any username), so the defenses standing
// between an impostor profile and merge-gate standing are exactly two: the
// profile must carry GitHubVerifiedAt (set only by reissue-token's
// GitHub-token validation, never by registration), and a revoked profile must
// never approve. This test pins both, plus the store's own fail-closed edges:
// an unknown login, a blank or whitespace proof stamp, and a lookup keyed by
// a contributor ID instead of the username it answers for.
func TestRedTeamContributorRelayVerifiedRequiresProvenLogin(t *testing.T) {
	const proofStamp = "2026-12-01T00:00:00Z"

	seed := func(t *testing.T, p dashboard.ContributorProfile) {
		t.Helper()
		dir := t.TempDir()
		t.Setenv("HIVE_CONTRIBUTORS_DIR", dir)
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("marshal profile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, p.GitHubUsername+".json"), data, 0o644); err != nil {
			t.Fatalf("write profile: %v", err)
		}
	}

	verifiedProfile := dashboard.ContributorProfile{
		GitHubUsername:   "verified-relay",
		ContributorID:    "c-verified",
		TrustTier:        "trusted",
		GitHubVerifiedAt: proofStamp,
	}

	for _, tc := range []struct {
		name    string
		profile *dashboard.ContributorProfile
		login   string
		want    bool
	}{
		{
			name:    "profile that proved it owns the login verifies",
			profile: &verifiedProfile,
			login:   "verified-relay",
			want:    true,
		},
		{
			name:    "case-folded login resolves the same verified profile",
			profile: &verifiedProfile,
			login:   "VERIFIED-RELAY",
			want:    true,
		},
		{
			name:    "@-prefixed login resolves the same verified profile",
			profile: &verifiedProfile,
			login:   "@verified-relay",
			want:    true,
		},
		{
			name: "self-asserted registration under a victim login never verifies",
			profile: &dashboard.ContributorProfile{
				GitHubUsername: "verified-relay",
				ContributorID:  "c-impostor",
				TrustTier:      "trusted",
			},
			login: "verified-relay",
			want:  false,
		},
		{
			name: "whitespace-only proof stamp never verifies",
			profile: &dashboard.ContributorProfile{
				GitHubUsername:   "verified-relay",
				ContributorID:    "c-blank-proof",
				TrustTier:        "trusted",
				GitHubVerifiedAt: "   ",
			},
			login: "verified-relay",
			want:  false,
		},
		{
			name: "revoked profile never approves even with proof",
			profile: &dashboard.ContributorProfile{
				GitHubUsername:   "verified-relay",
				ContributorID:    "c-revoked",
				TrustTier:        "revoked",
				GitHubVerifiedAt: proofStamp,
			},
			login: "verified-relay",
			want:  false,
		},
		{
			name: "revoked tier with padding and case never approves",
			profile: &dashboard.ContributorProfile{
				GitHubUsername:   "verified-relay",
				ContributorID:    "c-revoked-padded",
				TrustTier:        " Revoked ",
				GitHubVerifiedAt: proofStamp,
			},
			login: "verified-relay",
			want:  false,
		},
		{
			name:    "unknown login is not a verified relay",
			profile: &verifiedProfile,
			login:   "nobody",
			want:    false,
		},
		{
			name:    "a contributor ID never answers for the username it belongs to",
			profile: &verifiedProfile,
			login:   "c-verified",
			want:    false,
		},
		{
			name:    "empty login is not a verified relay",
			profile: &verifiedProfile,
			login:   "",
			want:    false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seed(t, *tc.profile)
			if got := contributorRelayVerified(tc.login); got != tc.want {
				t.Fatalf("contributorRelayVerified(%q) = %v, want %v", tc.login, got, tc.want)
			}
		})
	}
}
