package hub

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// jobAdmissionPath is the Job policy's manifest, relative to this package
// (copyAdmissionPath names the copy policy's).
const jobAdmissionPath = "../../deploy/k8s/sandbox-job-admission.yaml"

// TestSandboxAdmissionPoliciesMatchCruxTestdata (#27734): the Jobs these
// policies admit are built by crux's kubejob package, and only that module's
// tests evaluate their CEL, against copies in kubejob/testdata. The copies must
// be byte-identical to the files hive ships, or crux tests a policy no cluster
// runs.
func TestSandboxAdmissionPoliciesMatchCruxTestdata(t *testing.T) {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/hivecommons/crux").Output()
	if err != nil {
		var stderr []byte
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
			stderr = exit.Stderr
		}
		t.Fatalf("locate the crux module: %v\n%s", err, stderr)
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		t.Fatal("go list reports no directory for the crux module; run go mod download in src/")
	}
	for _, path := range []string{jobAdmissionPath, copyAdmissionPath} {
		name := filepath.Base(path)
		shipped, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		tested, err := os.ReadFile(filepath.Join(dir, "kubejob", "testdata", name))
		if err != nil {
			t.Fatalf("read crux's copy of %s: %v", name, err)
		}
		if !bytes.Equal(shipped, tested) {
			t.Errorf("src/deploy/k8s/%s differs from crux kubejob/testdata/%s: change the policy in hivecommons/crux first, then bring it here with the src/go.mod pin bump", name, name)
		}
	}
}
