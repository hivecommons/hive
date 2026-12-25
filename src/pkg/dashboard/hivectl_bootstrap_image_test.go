package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// bootstrapFakePodman stands in for podman. An image is a file whose content
// is the commit it was built from: $FAKE_IMAGES/local holds the images on this
// machine and $FAKE_IMAGES/remote the published ones. A pull copies one over.
const bootstrapFakePodman = `#!/usr/bin/env bash
echo "podman $*" >>"$FAKE_IMAGES/calls"
key() { printf "%s" "${1##*:}"; }
case "$1" in
  image)
    file="$FAKE_IMAGES/local/$(key "$5")"
    [ -f "$file" ] || exit 125
    case "$4" in *Labels*) cat "$file" ;; *) echo "sha256:$(cat "$file")" ;; esac ;;
  pull) cp "$FAKE_IMAGES/remote/$(key "$2")" "$FAKE_IMAGES/local/$(key "$2")" ;;
  create) for last; do :; done; key "$last" >"$FAKE_IMAGES/created" ;;
  cp)
    rev="$(cat "$FAKE_IMAGES/local/$(cat "$FAKE_IMAGES/created")")"
    printf "#!/usr/bin/env bash\necho \"hivectl commit: %s\"\n" "$rev" >"$3"
    chmod +x "$3" ;;
esac
`

// bootstrapCheckout is a v6 checkout with release v6.1.0 one commit behind
// HEAD, in which the real bin/hivectl-bootstrap.sh runs.
type bootstrapCheckout struct {
	dir, images      string
	released, latest string
}

func newBootstrapCheckout(t *testing.T, changedFile string) *bootstrapCheckout {
	t.Helper()
	c := &bootstrapCheckout{dir: t.TempDir(), images: t.TempDir()}
	for _, name := range []string{"hivectl-bootstrap.sh", "hive-podman-cleanup.sh"} {
		body, err := os.ReadFile(filepath.Join("../../../bin", name))
		if err != nil {
			t.Fatal(err)
		}
		c.write(t, filepath.Join(c.dir, "bin", name), string(body))
	}
	c.write(t, filepath.Join(c.images, "bin", "podman"), bootstrapFakePodman)
	c.write(t, filepath.Join(c.dir, "src/pkg/hivectl/a.go"), "package hivectl\n")
	c.git(t, "init", "-q")
	c.git(t, "checkout", "-q", "-b", "v6")
	c.git(t, "add", ".")
	c.git(t, "commit", "-q", "-m", "release")
	c.git(t, "tag", "v6.1.0")
	c.released = c.git(t, "rev-parse", "HEAD")
	c.write(t, filepath.Join(c.dir, changedFile), "package changed\n")
	c.git(t, "add", ".")
	c.git(t, "commit", "-q", "-m", "after the release")
	c.latest = c.git(t, "rev-parse", "HEAD")
	return c
}

func (c *bootstrapCheckout) write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (c *bootstrapCheckout) git(t *testing.T, args ...string) string {
	t.Helper()
	args = append([]string{"-C", c.dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// image records which commit an image was built from; where is "local" or
// "remote".
func (c *bootstrapCheckout) image(t *testing.T, where, tag, commit string) {
	t.Helper()
	c.write(t, filepath.Join(c.images, where, tag), commit)
}

// run runs "hivectl-bootstrap.sh version" and returns everything it printed.
func (c *bootstrapCheckout) run(t *testing.T) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", filepath.Join(c.dir, "bin/hivectl-bootstrap.sh"), "version")
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(),
		"HOME="+c.images, "PATH="+filepath.Join(c.images, "bin")+":/usr/bin:/bin", "FAKE_IMAGES="+c.images,
		"HIVECTL=", "HIVECTL_IMAGE=", "HIVECTL_BOOTSTRAP_IMAGE=")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (c *bootstrapCheckout) calls(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(c.images, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestHivectlBootstrapUsesTheBranchImageWhenTheReleaseIsOlder(t *testing.T) {
	c := newBootstrapCheckout(t, "src/pkg/hivectl/b.go")
	c.image(t, "local", "v6.1.0", c.released)
	c.image(t, "local", "candidate", c.released) // downloaded earlier, now old
	c.image(t, "remote", "candidate", c.latest)

	out, err := c.run(t)
	if err != nil || !strings.Contains(out, "hivectl commit: "+c.latest) {
		t.Fatalf("a v6 checkout with newer hivectl code did not run the candidate hivectl: %v\n%s", err, out)
	}
	// The next command finds the matching image on this machine.
	if out, err := c.run(t); err != nil {
		t.Fatalf("second run: %v\n%s", err, out)
	}
	if n := strings.Count(c.calls(t), "podman pull"); n != 1 {
		t.Fatalf("two runs pulled %d images, want 1:\n%s", n, c.calls(t))
	}
}

func TestHivectlBootstrapNamesTheReleaseWhenNoImageMatches(t *testing.T) {
	c := newBootstrapCheckout(t, "src/pkg/hivectl/b.go")
	c.image(t, "local", "v6.1.0", c.released)
	c.image(t, "remote", "candidate", c.released)

	out, err := c.run(t)
	if err == nil || !strings.Contains(out, "refusing to run a skewed hivectl") {
		t.Fatalf("an older hivectl was not refused: %v\n%s", err, out)
	}
	if !strings.Contains(out, "git checkout v6.1.0") {
		t.Fatalf("the refusal does not name the release to switch to:\n%s", out)
	}
}

func TestHivectlBootstrapKeepsAMatchingReleaseImage(t *testing.T) {
	c := newBootstrapCheckout(t, "README.md")
	c.image(t, "local", "v6.1.0", c.released)
	c.image(t, "remote", "candidate", c.latest)

	out, err := c.run(t)
	if err != nil || !strings.Contains(out, "hivectl commit: "+c.released) {
		t.Fatalf("the matching release image was not used: %v\n%s", err, out)
	}
	if strings.Contains(c.calls(t), "podman pull") {
		t.Fatalf("a matching release image still caused a download:\n%s", c.calls(t))
	}
}
