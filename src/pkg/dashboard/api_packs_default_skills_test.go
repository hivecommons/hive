package dashboard

import (
	"slices"
	"testing"
)

// A pack agent carries no skills (config.PackAgent has no skills field), so an
// agent a level raise creates only gets skills through skills.default. The
// apply must keep that hive-wide list, and the created agent's effective
// skills must include it.
func TestApplyPackCreatedAgentGetsDefaultSkills(t *testing.T) {
	srv := newFullServer(t)
	srv.deps.Config.Data.AgentsDir = t.TempDir()
	srv.deps.Config.Skills.Default = []string{"company-context"}
	delete(srv.deps.Config.Agents, "reviewer")

	if _, err := srv.ApplyPack(5); err != nil {
		t.Fatalf("ApplyPack(5): %v", err)
	}

	created, ok := srv.deps.Config.Agents["reviewer"]
	if !ok {
		t.Fatal("L5 pack did not create `reviewer`")
	}
	if got := srv.deps.Config.Skills.Default; !slices.Equal(got, []string{"company-context"}) {
		t.Fatalf("skills.default after ApplyPack = %v, want [company-context]", got)
	}
	effective := srv.deps.Config.Skills.EffectiveSkills(created.Skills)
	if !slices.Contains(effective, "company-context") {
		t.Errorf("pack-created reviewer effective skills = %v, want company-context", effective)
	}
}
