package spekmarker

import "testing"

// TestFormatRoundTrips pins hivecommons/hive#23558: a marker Parse read is
// written back canonically and parses to the same fields.
func TestFormatRoundTrips(t *testing.T) {
	for _, m := range []Marker{
		{Name: "billing-retries", ArtifactID: "spk_01HX", Target: TargetGitHub},
		{Name: "billing-retries", ArtifactID: "hive/spec/x", Target: TargetGitHub, Task: "t3", RFC: "https://github.com/acme/app/issues/41"},
	} {
		out, ok := Format(m)
		if !ok {
			t.Fatalf("Format(%+v) refused a valid marker", m)
		}
		got, ok := Parse("body\n" + out)
		if !ok || got != m {
			t.Errorf("Parse(Format(%+v)) = %+v, %v; want the same marker", m, got, ok)
		}
	}
	want := "<!-- spek:publish name=a artifact_id=b target=github task=t1 -->"
	if out, _ := Format(Marker{Name: "a", ArtifactID: "b", Target: TargetGitHub, Task: "t1"}); out != want {
		t.Errorf("Format = %q; want %q", out, want)
	}
}

func TestFormatRefusesUnsafeOrIncompleteMarkers(t *testing.T) {
	for _, m := range []Marker{
		{ArtifactID: "b", Target: TargetGitHub},
		{Name: "a", Target: TargetGitHub},
		{Name: "a", ArtifactID: "b", Target: "gitlab"},
		{Name: "a<!--", ArtifactID: "b", Target: TargetGitHub},
		{Name: "a", ArtifactID: "b--", Target: TargetGitHub},
		{Name: "a", ArtifactID: "b", Target: TargetGitHub, Task: "x>y"},
		{Name: "a b", ArtifactID: "b", Target: TargetGitHub},
		{Name: "a", ArtifactID: "b", Target: TargetGitHub, Task: "té"},
	} {
		if out, ok := Format(m); ok {
			t.Errorf("Format(%+v) = %q; want it refused", m, out)
		}
	}
}
