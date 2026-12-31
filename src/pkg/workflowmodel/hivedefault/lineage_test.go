package hivedefault_test

import (
	"testing"

	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

// hive-default says it was made for GitHub and what it leans on there. Every
// assumption is a fact the GitHub adapter reports, so binding it on GitHub
// warns about nothing.
func TestLineageHoldsOnGitHub(t *testing.T) {
	l := hivedefault.Model().Metadata.Lineage
	if l == nil || l.Forge.Kind != string(forge.KindGitHub) || l.Made == nil || l.Made.How != workflowmodel.LineageHowGenerated {
		t.Fatalf("lineage = %+v", l)
	}
	if len(l.Assumptions) == 0 {
		t.Fatal("hive-default names no assumptions")
	}
	for _, a := range l.Assumptions {
		if !forge.ReportsFact(forge.KindGitHub, forge.Fact(a.Fact)) {
			t.Errorf("assumption %s: the GitHub adapter does not report %q", a.ID, a.Fact)
		}
		if a.Elsewhere == "" {
			t.Errorf("assumption %s does not say what another forge needs", a.ID)
		}
	}
}
