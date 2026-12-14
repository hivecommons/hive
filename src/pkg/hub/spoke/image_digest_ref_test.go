package spoke

import (
	"strings"
	"testing"
)

// #20923: a digest ref must carry a full sha256 digest; a short git SHA in the
// digest slot is unresolvable and must never be written.
func TestValidateImageRefDigest(t *testing.T) {
	const repo = "ghcr.io/hivecommons/hive@"
	if err := validateImageRef(repo + "sha256:" + strings.Repeat("a", 64)); err != nil {
		t.Fatalf("full digest refused: %v", err)
	}
	for _, bad := range []string{"sha256:4f58cd8", "sha256:" + strings.Repeat("a", 63), "4f58cd8"} {
		if err := validateImageRef(repo + bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
