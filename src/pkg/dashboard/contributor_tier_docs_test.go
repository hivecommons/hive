package dashboard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestContributorTierDocsReachableAndAccurate keeps the contributor trust
// tiers findable from the pages a new ClankeR contributor reads first, and
// keeps the documented auto-promotion threshold equal to the one the hub
// enforces (contributorAutoPromoteAt).
func TestContributorTierDocsReachableAndAccurate(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "..", "docs", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const link = "(contributor-trust-and-roles.md#contributor-trust-tiers)"

	trust := read("contributor-trust-and-roles.md")
	if !strings.Contains(trust, "\n## Contributor trust tiers\n") {
		t.Fatal("contributor-trust-and-roles.md lost its Contributor trust tiers heading")
	}
	want := fmt.Sprintf("auto-promoted after %d completed tasks with PRs", contributorAutoPromoteAt)
	if !strings.Contains(trust, want) {
		t.Fatalf("contributor-trust-and-roles.md does not say %q", want)
	}

	relay := read("contributor-relay.md")
	firstRun, _, ok := strings.Cut(relay, "\n## Operator reference\n")
	if !ok {
		t.Fatal("contributor-relay.md lost its Operator reference heading")
	}
	if !strings.Contains(firstRun, link) {
		t.Fatal("contributor-relay.md first-run sections do not link the trust tiers")
	}
	if !strings.Contains(firstRun, fmt.Sprintf("`newcomer` to `contributor` after %d", contributorAutoPromoteAt)) {
		t.Fatal("contributor-relay.md promotion threshold differs from contributorAutoPromoteAt")
	}

	intro := read("what-is-hive.md")
	_, contribute, ok := strings.Cut(intro, "### Contribute to a Hive")
	if !ok {
		t.Fatal("what-is-hive.md lost its Contribute to a Hive section")
	}
	contribute, _, _ = strings.Cut(contribute, "\n## ")
	if !strings.Contains(contribute, link) {
		t.Fatal("what-is-hive.md Contribute to a Hive does not link the trust tiers")
	}
	if !strings.Contains(contribute, fmt.Sprintf("after %d tasks that opened a PR", contributorAutoPromoteAt)) {
		t.Fatal("what-is-hive.md promotion threshold differs from contributorAutoPromoteAt")
	}
}
