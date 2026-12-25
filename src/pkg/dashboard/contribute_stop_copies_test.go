package dashboard

import (
	"path/filepath"
	"strings"
	"testing"
)

// `just contribute-stop <name>` stops only that instance. Copies started with
// `just contribute-relays` (<name>.2, <name>.3, ...) keep running, so the
// recipe must name them and give the command that stops them all.
func TestContributeStopNamesTheCopiesStillRunning(t *testing.T) {
	src := justfileSource(t)
	start := justRecipeStart(src, "contribute-stop")
	if start < 0 {
		t.Fatal("contribute-stop recipe not found in the Justfile")
	}
	recipe := src[start+1:]
	if end := strings.Index(recipe, "\n\n"); end >= 0 {
		recipe = recipe[:end]
	}
	_, body, _ := strings.Cut(recipe, "\n")

	repoDir, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// Both runtimes list the same containers, as with podman's docker shim.
	// bluefin-2 and bluefin.prod are other relays, bluefin.99 is past the
	// highest copy number, and none of them may be named.
	bin := t.TempDir()
	fake := `case "$1" in
  ps) printf '%s\n' hive-contributor-bluefin.10 hive-contributor-bluefin.3 hive-contributor-bluefin.2 \
        hive-contributor-bluefin-2 hive-contributor-bluefin.prod hive-contributor-bluefin.99 hive-contributor-acme ;;
  inspect) echo crun ;;
esac`
	writeFakeBin(t, bin, "docker", fake)
	writeFakeBin(t, bin, "podman", fake)

	for _, tc := range []struct{ instance, want string }{
		{"Bluefin", "Stopped instance Bluefin.\n" +
			"Copies still running: bluefin.2 bluefin.3 bluefin.10\n" +
			"Stop them all with: just contribute-relays bluefin 0\n"},
		{"bluefin.2", "Stopped instance bluefin.2.\n"},
		{"acme", "Stopped instance acme.\n"},
	} {
		script := strings.NewReplacer(
			`{{ "{{" }}`, "{{", `{{ "}}" }}`, "}}",
			"{{instance}}", tc.instance,
			"{{justfile_directory()}}", repoDir,
			"{{config_dir}}", t.TempDir(),
		).Replace(body)
		out, code := runLocalRelayLib(t, bin, script)
		if code != 0 || out != tc.want {
			t.Fatalf("contribute-stop %s printed %q (exit %d), want %q", tc.instance, out, code, tc.want)
		}
	}
}
