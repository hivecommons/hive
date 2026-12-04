package spoke

import (
	"strings"
	"testing"
)

// #20923: the pinned-tag rewrite (LastIndex ":") must not be reachable for a
// digest ref; it would produce repo@sha256:<short sha>.
func TestDigestRefRewriteWouldBeInvalid(t *testing.T) {
	cur := "ghcr.io/hivecommons/hive@sha256:" + strings.Repeat("b", 64)
	idx := strings.LastIndex(cur, ":")
	if err := validateImageRef(cur[:idx+1] + "4f58cd8"); err == nil {
		t.Fatal("spliced digest ref passed validation")
	}
}
