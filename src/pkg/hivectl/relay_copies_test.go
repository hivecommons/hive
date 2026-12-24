package hivectl

import "testing"

// A copy is not saved: it projects the saved relay or hive settings under its
// own instance name and its own hive session.
func TestProjectProfileOfARelayCopy(t *testing.T) {
	base := NewProfileStore(t.TempDir())
	set := relayFixture()
	if err := set.AddRelay("acme", Relay{Name: "acme-opus", Backend: "claude", Model: "claude-opus-4-6", Effort: "high"}); err != nil {
		t.Fatal(err)
	}
	if err := base.Commit(set); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]map[string]string{
		"acme-opus.2": {"AGENT_MODEL": "claude-opus-4-6", "AGENT_REASONING_EFFORT": "high", "HIVE_SESSION": "acme-opus.2"},
		"acme.2":      {"AGENT_MODEL": "base-model", "AGENT_REASONING_EFFORT": "", "HIVE_SESSION": "acme.2"},
	} {
		dir, err := base.ProjectProfile(name)
		if err != nil {
			t.Fatalf("ProjectProfile of a copy: %v", err)
		}
		if dir != base.InstanceDir(name) {
			t.Fatalf("instance dir = %s, want %s", dir, base.InstanceDir(name))
		}
		env, err := readEnvFile(NewProfileStore(dir).EnvPath())
		if err != nil {
			t.Fatal(err)
		}
		for key, value := range want {
			if got := env.value(key); got != value {
				t.Errorf("%s: %s = %q, want %q", name, key, got, value)
			}
		}
	}
	for _, name := range []string{"acme-opus.1", "acme-opus.02", "acme-opus.33", "nope.2"} {
		if _, err := base.ProjectProfile(name); err == nil {
			t.Errorf("ProjectProfile(%s) succeeded, want an unknown name", name)
		}
	}
}
