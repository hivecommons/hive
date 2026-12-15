package dupsweep

import (
	"strings"
	"testing"
)

// mediaWriterPorts reproduces hivecommons/hive#23767: two open PRs in one
// repo that cite the same advisory and port the same fix.
func mediaWriterPorts() []PR {
	const advisory = "GHSA-MC24-57RV-X778"
	return []PR{
		{
			Repo: "projectbluefin/media-writer", Number: 534, Title: "harden first-boot storage repair",
			Author: "Xarianne", CreatedAt: at(1), Files: []string{"src/storage.rs"},
			UpstreamRefs: []string{advisory},
		},
		{
			Repo: "projectbluefin/media-writer", Number: 535, Title: "Escape Hatch 0.10.3",
			Author: "dtg01100", CreatedAt: at(2), Files: []string{"src/storage.rs"},
			UpstreamRefs: []string{advisory},
		},
	}
}

func TestFindClustersPRsCitingTheSameAdvisory(t *testing.T) {
	got := Find(mediaWriterPorts(), Options{})
	if len(got) != 1 {
		t.Fatalf("want 1 shared-upstream-ref cluster, got %d", len(got))
	}
	c := got[0]
	if c.Confidence != ConfidenceSharedUpstreamRef {
		t.Errorf("confidence = %q, want %q", c.Confidence, ConfidenceSharedUpstreamRef)
	}
	if c.UpstreamRef != "GHSA-MC24-57RV-X778" {
		t.Errorf("upstream ref = %q, want GHSA-MC24-57RV-X778", c.UpstreamRef)
	}
	if len(c.Members()) != 2 || c.Members()[0].Number != 534 || c.Members()[1].Number != 535 {
		t.Errorf("members = %+v, want PRs 534 and 535", c.Members())
	}
}

func TestSharedUpstreamRefClustersAcrossDifferentFiles(t *testing.T) {
	prs := []PR{
		{Repo: "o/r", Number: 1, Author: "a", CreatedAt: at(1), Files: []string{"a.rs"}, UpstreamRefs: []string{"tuna-os/escape-hatch#206"}},
		{Repo: "o/r", Number: 2, Author: "b", CreatedAt: at(2), Files: []string{"b.rs"}, UpstreamRefs: []string{"tuna-os/escape-hatch#206"}},
	}
	got := Find(prs, Options{})
	if len(got) != 1 {
		t.Fatalf("a shared upstream ref must cluster even with disjoint files, got %d clusters", len(got))
	}
	if got[0].Confidence != ConfidenceSharedUpstreamRef {
		t.Errorf("confidence = %q, want %q", got[0].Confidence, ConfidenceSharedUpstreamRef)
	}
}

func TestSharedUpstreamRefTargetsBothPRs(t *testing.T) {
	c := Find(mediaWriterPorts(), Options{})[0]
	targets := c.Targets()
	if len(targets) != 2 {
		t.Fatalf("both authors need the link, want 2 targets, got %d", len(targets))
	}
	if targets[0].Number != 534 || targets[1].Number != 535 {
		t.Errorf("targets = %+v, want 534 and 535", targets)
	}
}

func TestDifferentUpstreamRefsDoNotCluster(t *testing.T) {
	prs := []PR{
		{Repo: "o/r", Number: 1, Author: "a", CreatedAt: at(1), Files: []string{"a.rs"}, UpstreamRefs: []string{"GHSA-aaaa-bbbb-cccc"}},
		{Repo: "o/r", Number: 2, Author: "b", CreatedAt: at(2), Files: []string{"b.rs"}, UpstreamRefs: []string{"GHSA-dddd-eeee-ffff"}},
	}
	if got := Find(prs, Options{}); len(got) != 0 {
		t.Fatalf("different advisories must not cluster, got %+v", got)
	}
}

func TestSharedUpstreamRefCaseFoldsIntoOneCluster(t *testing.T) {
	prs := []PR{
		{Repo: "o/r", Number: 1, Author: "a", CreatedAt: at(1), Files: []string{"a.rs"}, UpstreamRefs: []string{"GHSA-MC24-57RV-X778"}},
		{Repo: "o/r", Number: 2, Author: "b", CreatedAt: at(2), Files: []string{"a.rs"}, UpstreamRefs: []string{"ghsa-mc24-57rv-x778"}},
	}
	got := Find(prs, Options{})
	if len(got) != 1 {
		t.Fatalf("advisory casing must not split the cluster, got %d", len(got))
	}
}

func TestSharedUpstreamRefMarkerIsStable(t *testing.T) {
	a := Find(mediaWriterPorts(), Options{})[0]
	b := Find(mediaWriterPorts(), Options{})[0]
	if MarkerFor(a) != MarkerFor(b) {
		t.Fatalf("marker is not deterministic: %q vs %q", MarkerFor(a), MarkerFor(b))
	}
	if !strings.Contains(MarkerFor(a), "upstream:") {
		t.Errorf("marker %q does not carry the upstream-ref key", MarkerFor(a))
	}
}

// Bot bodies routinely quote upstream changelog PRs and advisory ids, so a
// shared ref alone must not turn one bot's independent dependency bumps into
// duplicates. Disjoint files isolate the upstream-ref pass: only that pass
// could cluster these, and the same-bot guard must stop it.
func TestSameBotIndependentJobsSharingUpstreamRefDoNotCluster(t *testing.T) {
	prs := []PR{
		{Repo: "o/r", Number: 1, Title: "chore(deps): update dependency foo to v2", Author: "dependabot[bot]", CreatedAt: at(1), Files: []string{"go.mod"}, UpstreamRefs: []string{"GHSA-MC24-57RV-X778", "upstream/lib#42"}},
		{Repo: "o/r", Number: 2, Title: "chore(deps): update dependency bar to v3", Author: "dependabot[bot]", CreatedAt: at(2), Files: []string{"package.json"}, UpstreamRefs: []string{"GHSA-MC24-57RV-X778", "upstream/lib#42"}},
	}
	if got := Find(prs, Options{}); len(got) != 0 {
		t.Fatalf("same bot, different jobs sharing an upstream ref must not cluster: %+v", got)
	}
}

// The bot guard is the ordinary one, not a blanket upstream-ref ban: the same
// bot re-running the same job (titles differ only by version) still clusters
// as a series when it cites the same upstream ref.
func TestSameBotSameJobSharingUpstreamRefStillClusters(t *testing.T) {
	prs := []PR{
		{Repo: "o/r", Number: 1, Title: "chore(deps): update dependency foo to v2.0.0", Author: "dependabot[bot]", CreatedAt: at(1), Files: []string{"go.mod"}, UpstreamRefs: []string{"GHSA-MC24-57RV-X778"}},
		{Repo: "o/r", Number: 2, Title: "chore(deps): update dependency foo to v2.0.1", Author: "dependabot[bot]", CreatedAt: at(2), Files: []string{"go.mod"}, DiffHash: "other", UpstreamRefs: []string{"GHSA-MC24-57RV-X778"}},
	}
	got := Find(prs, Options{})
	if len(got) != 1 {
		t.Fatalf("same bot, same job sharing an upstream ref should cluster as a series, got %+v", got)
	}
	if got[0].Confidence != ConfidenceSharedUpstreamRef {
		t.Errorf("confidence = %q, want %q", got[0].Confidence, ConfidenceSharedUpstreamRef)
	}
}

func TestSharedUpstreamRefRenderLinksBothAndNamesNoWinner(t *testing.T) {
	c := Find(mediaWriterPorts(), Options{})[0]
	body := Render(c, c.Targets()[0])
	for _, want := range []string{"GHSA-MC24-57RV-X778", "#534", "#535", "maintainer", "pick one", "Possible duplicate - shared upstream reference", "**Evidence - shared upstream reference"} {
		if !strings.Contains(body, want) {
			t.Errorf("rendered body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "survivor (suggested)") || strings.Contains(body, "which was opened first") {
		t.Errorf("rendered body picks a winner; #23767 leaves that to a maintainer:\n%s", body)
	}
	if !strings.HasPrefix(body, MarkerFor(c)) {
		t.Errorf("rendered body must start with its marker so later sweeps edit in place")
	}
}
