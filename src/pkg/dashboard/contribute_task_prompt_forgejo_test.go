package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/worksource"
)

func TestForgejoTaskPromptUsesConfiguredInstanceAndScopedCredential(t *testing.T) {
	ref := worksource.Ref{Repo: "acme/widgets", Number: 42}
	prompt := buildTaskPromptForContributorWithIssue(ref, "Fix widgets", "", "v5", nil, true, "Write plainly. ", taskPromptRepoHints{Forge: config.ForgeForgejo, Host: "http://forge.example:3000"})
	for _, want := range []string{"http://forge.example:3000/acme/widgets", "/repos/acme/widgets/issues/42", "/repos/acme/widgets/pulls", "${HIVE_FORGEJO_TOKEN_CACHE}", "http.followRedirects=false", "x-access-token:", "v5", "Write plainly.", "HIVE_VERDICT: complete", "Closes #42", "Hive-Run: acme/widgets#42"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("Forgejo prompt missing %q", want)
		}
	}
	for _, unwanted := range []string{"github.com", "GitHub will", "GitHub closing", "gh pr create", "GH_TOKEN", "https://forge.example"} {
		if strings.Contains(prompt, unwanted) {
			t.Errorf("Forgejo prompt contains %q", unwanted)
		}
	}
}
