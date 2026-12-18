package config

import "testing"

// TestAppInstallURLRefusesCrossForgeApp pins requirement 3: an App identity
// that belongs to another forge never produces an install link into the wrong
// registry. A github.com hive handed the github.ibm.com App is the live bug —
// it emitted github.ibm.com/github-apps/.../installations/new to an org that
// exists only on github.com.
func TestAppInstallURLRefusesCrossForgeApp(t *testing.T) {
	tests := []struct {
		name string
		cfg  GitHubConfig
		want string
	}{
		{
			name: "public forge with enterprise app_id and slug",
			cfg: GitHubConfig{
				AppID:   EnterpriseGitHubAppID,
				AppSlug: EnterpriseGitHubAppSlug,
			},
			want: "",
		},
		{
			name: "enterprise forge with public app_id and slug",
			cfg: GitHubConfig{
				AppID:   PublicGitHubAppID,
				AppSlug: PublicGitHubAppSlug,
				BaseURL: EnterpriseGitHubBaseURL,
				APIURL:  EnterpriseGitHubAPIURL,
			},
			want: "",
		},
		{
			name: "public forge with only an enterprise slug",
			cfg: GitHubConfig{
				AppSlug: EnterpriseGitHubAppSlug,
			},
			want: "",
		},
		{
			name: "explicit public forge with enterprise urls is contradictory",
			cfg: GitHubConfig{
				Forge_:  ForgePublic,
				AppID:   EnterpriseGitHubAppID,
				AppSlug: EnterpriseGitHubAppSlug,
				BaseURL: EnterpriseGitHubBaseURL,
				APIURL:  EnterpriseGitHubAPIURL,
			},
			want: "",
		},
		{
			name: "correct public pairing is unchanged",
			cfg: GitHubConfig{
				AppID:   PublicGitHubAppID,
				AppSlug: PublicGitHubAppSlug,
			},
			want: "https://github.com/apps/" + PublicGitHubAppSlug + "/installations/new",
		},
		{
			name: "correct enterprise pairing is unchanged",
			cfg: GitHubConfig{
				AppID:   EnterpriseGitHubAppID,
				AppSlug: EnterpriseGitHubAppSlug,
				BaseURL: EnterpriseGitHubBaseURL,
				APIURL:  EnterpriseGitHubAPIURL,
			},
			want: "https://github.ibm.com/github-apps/" + EnterpriseGitHubAppSlug + "/installations/new",
		},
		{
			name: "unknown app on a third forge keeps its per-instance link",
			cfg: GitHubConfig{
				BaseURL: "https://github.example.com",
				AppSlug: "acme-hive",
			},
			want: "https://github.example.com/github-apps/acme-hive/installations/new",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.AppInstallURL(); got != tt.want {
				t.Errorf("AppInstallURL() = %q, want %q", got, tt.want)
			}
			gotMismatch := tt.cfg.AppInstallMismatch() != ""
			wantMismatch := tt.want == ""
			if gotMismatch != wantMismatch {
				t.Errorf("AppInstallMismatch() = %q, want mismatch=%v", tt.cfg.AppInstallMismatch(), wantMismatch)
			}
		})
	}
}

// TestNormalizedAppSlugFollowsForgeNotAppID pins requirement 1 in the config
// layer: app_id must never select the slug migration rule. A public-forge
// config carrying the enterprise App ID must not have its legacy enterprise
// slug rewritten to the canonical enterprise slug.
func TestNormalizedAppSlugFollowsForgeNotAppID(t *testing.T) {
	g := GitHubConfig{
		AppID:   EnterpriseGitHubAppID,
		AppSlug: LegacyEnterpriseGitHubAppSlug,
		// No URLs and no explicit forge: the forge is public github.com.
	}
	if got := g.NormalizedAppSlug(); got == EnterpriseGitHubAppSlug {
		t.Fatalf("NormalizedAppSlug() = %q — a public-forge hive was normalized onto the enterprise App slug", got)
	}
	// And the mismatch is still visible rather than normalized away.
	if issues := g.ForgeIdentityMismatches(); len(issues) == 0 {
		t.Fatal("ForgeIdentityMismatches() reported none for a public forge carrying the enterprise App")
	}
}

// TestForgeOfAppSlug covers the slug-side positive-evidence lookup used by both
// the install-link guard and the hub's cross-forge refusal.
func TestForgeOfAppSlug(t *testing.T) {
	cases := map[string]string{
		PublicGitHubAppSlug:           ForgePublic,
		LegacyGitHubAppSlug:           ForgePublic,
		EnterpriseGitHubAppSlug:       "github.ibm.com",
		LegacyEnterpriseGitHubAppSlug: "github.ibm.com",
		"acme-hive":                   "",
		"":                            "",
	}
	for slug, want := range cases {
		if got := ForgeOfAppSlug(slug); got != want {
			t.Errorf("ForgeOfAppSlug(%q) = %q, want %q", slug, got, want)
		}
	}
}
