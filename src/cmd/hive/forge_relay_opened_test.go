package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testForgeInstance is the normalised base URL of forgejoOnlyConfig's forge.
const testForgeInstance = "https://fj.example"

// placeOpenedRecordAs replaces the record at path with a symlink to a valid
// record ("symlink") or a directory ("dir"); "" leaves it alone.
func placeOpenedRecordAs(t *testing.T, path, as string) {
	t.Helper()
	switch as {
	case "":
		return
	case "symlink":
		target := filepath.Join(t.TempDir(), "real-opened.json")
		if err := os.Rename(path, target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	case "dir":
		_ = os.Remove(path)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown record placement %q", as)
	}
}

func TestNormalizeForgeInstance(t *testing.T) {
	for raw, want := range map[string]string{
		"https://fj.example":            "https://fj.example",
		"https://FJ.Example/":           "https://fj.example",
		" HTTPS://fj.example:443/ ":     "https://fj.example",
		"http://fj.example:80":          "http://fj.example",
		"https://fj.example:3000":       "https://fj.example:3000",
		"https://fj.example/forgejo///": "https://fj.example/forgejo",
		"https://[2001:db8::1]/":        "https://[2001:db8::1]",
		"https://[2001:db8::1]:8443":    "https://[2001:db8::1]:8443",
		"":                              "",
		"fj.example":                    "",
		"ssh://git@fj.example":          "",
		"https://":                      "",
		"://bad":                        "",
	} {
		if got := normalizeForgeInstance(raw); got != want {
			t.Errorf("normalizeForgeInstance(%q) = %q, want %q", raw, got, want)
		}
	}
}

// A record written for a qualified repo is found when the gate checks the
// bare name (and the other way round), on the same forge instance only.
func TestForgeOpenedKeyBareAndQualifiedRepo(t *testing.T) {
	cfg := forgejoOnlyConfig("https://FJ.example/")
	path := filepath.Join(t.TempDir(), "opened.json")
	if err := recordForgeOpened(path, forgeOpenedKey(cfg, "acme/widgets", 7, "topic")); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"widgets", "acme/widgets", "Acme/Widgets", " widgets "} {
		ok, err := forgeOpenedByHive(path, forgeOpenedKey(cfg, repo, 7, "refs/heads/topic"))
		if err != nil || !ok {
			t.Errorf("forgeOpenedByHive(%q) = %v, %v; want true", repo, ok, err)
		}
	}
	moved := forgejoOnlyConfig("https://other.example")
	if ok, err := forgeOpenedByHive(path, forgeOpenedKey(moved, "widgets", 7, "topic")); err != nil || ok {
		t.Errorf("a record from another forge instance matched: %v, %v", ok, err)
	}
}

// A key with no forge instance is never recorded and never matches, not
// even an entry that also lacks one (written before the key existed).
func TestForgeOpenedWithoutInstanceFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opened.json")
	legacy := []forgeOpenedChangeRequest{{Repo: "acme/widgets", Number: 7, Head: "topic"}}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := forgeOpenedByHive(path, legacy[0]); err != nil || ok {
		t.Fatalf("an entry without a forge instance matched: %v, %v", ok, err)
	}
	if err := recordForgeOpened(path, legacy[0]); err == nil {
		t.Fatal("a record without a forge instance was written")
	}
	unresolved := forgeOpenedKey(forgejoOnlyConfig(""), "widgets", 7, "topic")
	if unresolved.Forge != "" {
		t.Fatalf("precondition: forge instance = %q, want empty", unresolved.Forge)
	}
	if ok, err := forgeOpenedByHive(path, unresolved); err != nil || ok {
		t.Fatalf("a key without a forge instance matched: %v, %v", ok, err)
	}
}

// The record is opened once without following a symlink; a symlink or a
// directory at the path is an error (fail closed), never an empty record.
func TestReadForgeOpenedRefusesNonRegular(t *testing.T) {
	valid := []forgeOpenedChangeRequest{{Forge: testForgeInstance, Repo: "acme/widgets", Number: 7, Head: "topic"}}
	b, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	for _, as := range []string{"symlink", "dir"} {
		t.Run(as, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "opened.json")
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			placeOpenedRecordAs(t, path, as)
			got, err := readForgeOpened(path)
			if err == nil || got != nil {
				t.Fatalf("readForgeOpened = %+v, %v; want an error", got, err)
			}
			if !strings.Contains(err.Error(), "not a hive-owned record") {
				t.Errorf("error %q should say the record is not trusted", err)
			}
			if ok, err := forgeOpenedByHive(path, valid[0]); err == nil || ok {
				t.Errorf("forgeOpenedByHive = %v, %v; want an error", ok, err)
			}
			if err := recordForgeOpened(path, valid[0]); err == nil {
				t.Error("a record was written over an untrusted path")
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		got, err := readForgeOpened(filepath.Join(t.TempDir(), "absent.json"))
		if err != nil || got != nil {
			t.Fatalf("readForgeOpened(missing) = %+v, %v; want empty", got, err)
		}
	})
}

// The record never grows past the read cap: the oldest entries are dropped,
// so long branch names cannot wedge every later read and write.
func TestRecordForgeOpenedStaysUnderReadCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opened.json")
	cfg := forgejoOnlyConfig(testForgeInstance)
	longHead := strings.Repeat("h", forgeRelayOpenedMaxBytes/8)
	const entries = 16
	for i := 1; i <= entries; i++ {
		if err := recordForgeOpened(path, forgeOpenedKey(cfg, "widgets", i, longHead)); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > forgeRelayOpenedMaxBytes {
		t.Fatalf("record is %d bytes, over the %d byte read cap", fi.Size(), forgeRelayOpenedMaxBytes)
	}
	if ok, err := forgeOpenedByHive(path, forgeOpenedKey(cfg, "widgets", entries, longHead)); err != nil || !ok {
		t.Fatalf("the newest entry was lost: %v, %v", ok, err)
	}
	if ok, err := forgeOpenedByHive(path, forgeOpenedKey(cfg, "widgets", 1, longHead)); err != nil || ok {
		t.Fatalf("the oldest entry survived trimming: %v, %v", ok, err)
	}
	huge := forgeOpenedKey(cfg, "widgets", entries+1, strings.Repeat("h", forgeRelayOpenedMaxBytes+1))
	if err := recordForgeOpened(path, huge); err == nil {
		t.Fatal("an entry larger than the read cap was recorded")
	}
}
