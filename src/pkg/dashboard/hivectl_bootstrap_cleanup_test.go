package dashboard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// bootstrapStorePodman is bootstrapFakePodman with an image store: an image ID
// is the content of its file, a pull that moves a tag leaves the old image
// without a name, and rmi refuses an ID listed in $FAKE_IMAGES/in-use.
const bootstrapStorePodman = `#!/usr/bin/env bash
echo "podman $*" >>"$FAKE_IMAGES/calls"
store="$FAKE_IMAGES/local"
mkdir -p "$store"
key() { printf "%s" "${1##*:}"; }
has() { grep -qxF -- "$1" "$store"/* 2>/dev/null; }
case "$1 $2" in
  "image exists") has "$3" || exit 1 ;;
  "image inspect")
    file="$store/$(key "$5")"
    [ -f "$file" ] || exit 125
    case "$4" in *Digest*) echo "sha256:$(cat "$file")" ;; *) cat "$file" ;; esac ;;
  "images "*) sed "s/^/sha256:/" "$store"/* 2>/dev/null ;;
  "pull "*)
    tag="$(key "$2")"
    [ -f "$FAKE_IMAGES/remote/$tag" ] || exit 125
    if [ -f "$store/$tag" ]; then
      old="$(cat "$store/$tag")"
      rm "$store/$tag"
      has "$old" || echo "$old" >"$store/none-$old"
    fi
    cp "$FAKE_IMAGES/remote/$tag" "$store/$tag" ;;
  "rmi "*)
    has "$2" || exit 1
    grep -qxF -- "$2" "$FAKE_IMAGES/in-use" 2>/dev/null && exit 2
    grep -lxF -- "$2" "$store"/* | xargs rm ;;
  "create "*) for last; do :; done; key "$last" >"$FAKE_IMAGES/created" ;;
  "cp "*)
    [ -f "$FAKE_IMAGES/cp-fails" ] && exit 125
    rev="$(cat "$store/$(cat "$FAKE_IMAGES/created")")"
    printf "#!/usr/bin/env bash\necho \"hivectl commit: %s\"\n" "$rev" >"$3"
    chmod +x "$3" ;;
esac
`

func newBootstrapStore(t *testing.T, changedFile string) *bootstrapCheckout {
	t.Helper()
	c := newBootstrapCheckout(t, changedFile)
	c.write(t, filepath.Join(c.images, "bin", "podman"), bootstrapStorePodman)
	return c
}

// commit changes hivectl, tags the commit when tag is not empty, and returns
// its ID.
func (c *bootstrapCheckout) commit(t *testing.T, file, tag string) string {
	t.Helper()
	c.write(t, filepath.Join(c.dir, "src/pkg/hivectl", file), "package hivectl\n")
	c.git(t, "add", "src")
	c.git(t, "commit", "-q", "-m", file)
	if tag != "" {
		c.git(t, "tag", tag)
	}
	return c.git(t, "rev-parse", "HEAD")
}

func (c *bootstrapCheckout) mustRun(t *testing.T) {
	t.Helper()
	if out, err := c.run(t); err != nil {
		t.Fatalf("hivectl-bootstrap.sh version: %v\n%s", err, out)
	}
}

// stored lists the images on this machine as "tag" names.
func (c *bootstrapCheckout) stored(t *testing.T) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(c.images, "local"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, " ")
}

func TestHivectlBootstrapRemovesTheReleaseImageItReplaced(t *testing.T) {
	c := newBootstrapStore(t, "README.md")
	c.image(t, "local", "mine", "an-image-of-the-user\n")
	c.image(t, "remote", "v6.1.0", c.released+"\n")
	c.mustRun(t)
	c.mustRun(t)
	if got := c.stored(t); got != "mine v6.1.0" {
		t.Fatalf("images after the first release = %q, want %q", got, "mine v6.1.0")
	}

	next := c.commit(t, "b.go", "v6.2.0")
	c.image(t, "remote", "v6.2.0", next+"\n")
	c.mustRun(t)
	if got := c.stored(t); got != "mine v6.2.0" {
		t.Fatalf("images after the second release = %q, want %q", got, "mine v6.2.0")
	}
}

func TestHivectlBootstrapRemovesTheBranchImageItReplaced(t *testing.T) {
	c := newBootstrapStore(t, "src/pkg/hivectl/b.go")
	c.image(t, "local", "v6.1.0", c.released+"\n")
	c.image(t, "remote", "candidate", c.latest+"\n")
	c.mustRun(t)

	next := c.commit(t, "c.go", "")
	c.image(t, "remote", "candidate", next+"\n")
	c.mustRun(t)
	if got := c.stored(t); got != "candidate v6.1.0" {
		t.Fatalf("images after the branch image moved = %q, want %q", got, "candidate v6.1.0")
	}
}

func TestHivectlBootstrapRemovesAnImageOnceNothingUsesIt(t *testing.T) {
	c := newBootstrapStore(t, "README.md")
	c.image(t, "remote", "v6.1.0", c.released+"\n")
	c.mustRun(t)

	next := c.commit(t, "b.go", "v6.2.0")
	c.image(t, "remote", "v6.2.0", next+"\n")
	inUse := filepath.Join(c.images, "in-use")
	c.write(t, inUse, c.released+"\n")
	c.mustRun(t)
	if got := c.stored(t); got != "v6.1.0 v6.2.0" {
		t.Fatalf("images while a container uses the old one = %q, want %q", got, "v6.1.0 v6.2.0")
	}

	if err := os.Remove(inUse); err != nil {
		t.Fatal(err)
	}
	c.mustRun(t)
	if got := c.stored(t); got != "v6.2.0" {
		t.Fatalf("images after the container is gone = %q, want %q", got, "v6.2.0")
	}
}

func TestHivectlBootstrapKeepsAnImageItDidNotPull(t *testing.T) {
	c := newBootstrapStore(t, "README.md")
	c.image(t, "local", "v6.1.0", c.released+"\n")
	c.mustRun(t)

	next := c.commit(t, "b.go", "v6.2.0")
	c.image(t, "remote", "v6.2.0", next+"\n")
	c.mustRun(t)
	if got := c.stored(t); got != "v6.1.0 v6.2.0" {
		t.Fatalf("images = %q, want %q", got, "v6.1.0 v6.2.0")
	}
}

func TestHivectlBootstrapLeavesNoWorkFolder(t *testing.T) {
	c := newBootstrapStore(t, "README.md")
	c.image(t, "local", "v6.1.0", c.released+"\n")
	old := filepath.Join(c.dir, "bin", ".hivectl-bootstrap.old")
	running := filepath.Join(c.dir, "bin", ".hivectl-bootstrap.running")
	c.write(t, filepath.Join(old, "hivectl"), "left by an earlier version")
	c.write(t, filepath.Join(running, "hivectl"), "of a bootstrap that runs now")
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}

	c.mustRun(t)
	left, err := filepath.Glob(filepath.Join(c.dir, "bin", ".hivectl-bootstrap.*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0] != running {
		t.Fatalf("%d work folders are left in bin, want only .hivectl-bootstrap.running", len(left))
	}
}

func TestHivectlBootstrapRemovesItsContainerAfterAFailedCopy(t *testing.T) {
	c := newBootstrapStore(t, "README.md")
	c.image(t, "local", "v6.1.0", c.released+"\n")
	c.write(t, filepath.Join(c.images, "cp-fails"), "")

	if out, err := c.run(t); err == nil {
		t.Fatalf("a failed copy was not reported:\n%s", out)
	}
	if !strings.Contains(c.calls(t), "podman rm hive-hivectl-bootstrap-") {
		t.Fatal("the extraction container was not removed after a failed copy")
	}
}
