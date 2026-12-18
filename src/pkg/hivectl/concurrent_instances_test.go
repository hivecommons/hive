package hivectl

import "testing"

// hivecommons/hive#24315: several profiles may target ONE hive as separate
// instances, each with its own backend, model and reasoning effort. Discovery
// must resolve such a hive to a usable profile instead of refusing, and the
// instance projection must carry the effort.
func TestFindPreferredHiveResolvesPerHiveInstances(t *testing.T) {
	set := &ProfileSet{
		Active: "acme-sonnet",
		Profiles: []Profile{
			{Name: "acme-opus", Hub: "wss://acme.example/contribute", Model: "opus", Effort: "high"},
			{Name: "acme-sonnet", Hub: "wss://acme.example/contribute", Model: "sonnet", Effort: "medium"},
			{Name: "other", Hub: "wss://other.example/contribute"},
		},
	}
	all, err := set.FindHives("wss://acme.example/contribute")
	if err != nil || len(all) != 2 {
		t.Fatalf("FindHives = %v, %v; want both instances", all, err)
	}
	if all[0].Name != "acme-opus" || all[1].Name != "acme-sonnet" {
		t.Fatalf("FindHives order = %q, %q; want name order", all[0].Name, all[1].Name)
	}
	got, err := set.FindPreferredHive("wss://acme.example/contribute")
	if err != nil || got == nil || got.Name != "acme-sonnet" {
		t.Fatalf("FindPreferredHive = %v, %v; want the active instance", got, err)
	}
	set.Active = ""
	got, err = set.FindPreferredHive("wss://acme.example/contribute")
	if err != nil || got == nil || got.Name != "acme-opus" {
		t.Fatalf("FindPreferredHive without an active match = %v, %v; want the first by name", got, err)
	}
	// The strict resolver still refuses to guess between two identities.
	if _, err := set.FindHive("wss://acme.example/contribute"); err == nil {
		t.Fatal("FindHive must still refuse an ambiguous origin")
	}
	if none, err := set.FindPreferredHive("wss://missing.example/contribute"); err != nil || none != nil {
		t.Fatalf("FindPreferredHive(unknown) = %v, %v; want nil, nil", none, err)
	}
}

func TestProjectProfileCarriesPerInstanceEffort(t *testing.T) {
	base := NewProfileStore(t.TempDir())
	set := &ProfileSet{
		Active: "acme-high",
		Profiles: []Profile{
			{Name: "acme-high", Hub: "wss://acme.example/contribute", Backend: "claude", Model: "opus", Effort: "high"},
			{Name: "acme-low", Hub: "wss://acme.example/contribute", Backend: "claude", Model: "opus", Effort: "low"},
		},
	}
	if err := base.Save(set); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"acme-high": "high", "acme-low": "low"} {
		dir, err := base.ProjectProfile(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		instance, err := readEnvFile(NewProfileStore(dir).EnvPath())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := instance.value("AGENT_REASONING_EFFORT"); got != want {
			t.Errorf("%s projection AGENT_REASONING_EFFORT = %q, want %q", name, got, want)
		}
	}
	// A profile with no effort drops the shared env's value rather than leaking it.
	set.Profiles[0].Effort = ""
	if err := base.Save(set); err != nil {
		t.Fatal(err)
	}
	dir, err := base.ProjectProfile("acme-high")
	if err != nil {
		t.Fatal(err)
	}
	instance, err := readEnvFile(NewProfileStore(dir).EnvPath())
	if err != nil {
		t.Fatal(err)
	}
	if got := instance.value("AGENT_REASONING_EFFORT"); got != "" {
		t.Errorf("cleared effort leaked %q into the instance", got)
	}
}
