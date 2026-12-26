package config

import (
	"regexp"
	"strings"
	"testing"
)

// The contributor launchers accept `openhands` in container mode, but the
// image did not ship it. It must be pinned and checksummed like the other
// CLIs, and start in a UTF-8 locale: without one openhands cannot read its own
// tmux sessions and every command it runs fails.
func TestContributorDockerfileInstallsOpenHandsPinnedAndChecksummed(t *testing.T) {
	dockerfile := readContributorDockerfile(t)
	for _, want := range []string{
		"https://github.com/OpenHands/OpenHands-CLI/releases/download/${OPENHANDS_VERSION}/${OPENHANDS_ASSET}",
		`echo "${OPENHANDS_SHA256}  /tmp/openhands" | sha256sum -c -`,
		"install -D -m 0755 /tmp/openhands /opt/hive/openhands/openhands",
		`export LANG="${LANG:-C.UTF-8}"`,
		"&& openhands --version",
	} {
		if !strings.Contains(dockerfile, want) {
			t.Fatalf("Dockerfile.contributor missing %q: the contributor image does not ship a working openhands", want)
		}
	}
	if v := dockerfileArg(t, dockerfile, "OPENHANDS_VERSION"); !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(v) {
		t.Errorf("OPENHANDS_VERSION = %q, want a pinned version", v)
	}
	for _, name := range []string{"OPENHANDS_SHA256_AMD64", "OPENHANDS_SHA256_ARM64"} {
		if v := dockerfileArg(t, dockerfile, name); !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(v) {
			t.Errorf("%s = %q, want a lowercase 64-hex SHA-256", name, v)
		}
	}
	verify := strings.Index(dockerfile, `/tmp/openhands" | sha256sum -c -`)
	install := strings.Index(dockerfile, "install -D -m 0755 /tmp/openhands")
	if verify > install {
		t.Error("openhands is installed before its checksum is verified")
	}
}
