package policies

import (
	"bytes"
	"io/fs"
	"path"
	"strings"
	"testing"
)

// Every shipped policy that files issues must tell the agent to emit the
// machine-readable fix-repository declaration when the finding is filed
// outside its fix target (hivecommons/hive#29468). The per-task push token is
// minted single-repo from the declaration in the issue body
// (fixRepoDeclarationKeyPattern / fixRepositoryFromBody in pkg/dashboard);
// prose that names the target is not read, so a cross-repo finding filed
// without the line burns its first assignment on a scope refusal
// (hivecommons/hive#29459). The wording is the same in every lane so no
// lane's routing depends on its own phrasing, mirroring the
// --needs-decision parking rule guard.
func TestIssueFilingPoliciesDeclareCrossRepoFixRepository(t *testing.T) {
	t.Parallel()

	rule := []byte("**Declare where a cross-repo fix belongs.** When the fix belongs in a managed\n" +
		"repository other than the one you file the issue in")
	declaration := []byte("`Fix repository: <owner>/<repo>` line of its own to the issue body")

	entries, err := fs.ReadDir(DefaultPolicies, "defaults")
	if err != nil {
		t.Fatalf("read embedded defaults: %v", err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		data, err := DefaultPolicies.ReadFile(path.Join("defaults", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		// `hive-open-issue comment` only posts a note on an existing item;
		// it files nothing, so it does not make a policy issue-filing.
		filing := bytes.ReplaceAll(data, []byte("hive-open-issue comment"), nil)
		if !bytes.Contains(filing, []byte("\ngh issue create")) && !bytes.Contains(filing, []byte("hive-open-issue")) {
			continue
		}
		checked++
		if !bytes.Contains(data, rule) {
			t.Errorf("%s files issues but lacks the cross-repo fix-repository declaration rule", e.Name())
		} else if !bytes.Contains(data, declaration) {
			t.Errorf("%s names the rule but not the `Fix repository: <owner>/<repo>` declaration line it requires", e.Name())
		}
	}
	if checked == 0 {
		t.Fatal("no issue-filing policies found; the guard would pass vacuously")
	}
}
