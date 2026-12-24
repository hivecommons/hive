package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The contributor image doubles as the Agent Substrate sandbox image
// (hivecommons/hive#26155): the actor runs `crux substrate-bridge` as `dev`
// and pushes the workspace into /workspace, so the image must carry crux at
// the documented path and a writable /workspace.
func TestContributorDockerfileServesAsSubstrateSandboxImage(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "Dockerfile.contributor"))
	if err != nil {
		t.Fatalf("read Dockerfile.contributor: %v", err)
	}
	dockerfile := string(body)
	for _, want := range []string{
		"COPY --from=quota-publisher-builder /crux /usr/local/bin/crux",
		"mkdir -p /workspace && chown dev:dev /workspace",
	} {
		if !strings.Contains(dockerfile, want) {
			t.Fatalf("Dockerfile.contributor missing %q: the Substrate sandbox image needs crux and a dev-writable /workspace", want)
		}
	}
	if strings.Index(dockerfile, "chown dev:dev /workspace") > strings.LastIndex(dockerfile, "USER dev") {
		t.Fatal("/workspace must be created before the final USER dev")
	}
}
