package hubbackup

import (
	"fmt"
	"strings"
)

// backupKeyShape describes a rejected backup key without echoing any of it:
// how many characters it has and whether they are all hex digits. That is
// enough for an operator to tell a truncated copy (63 hex characters) from a
// wrong-format value (base64, quoted, pasted with prose) — the two mistakes
// the bare "must be 64 hex characters" refusal left indistinguishable
// (#21215). Whitespace was already stripped by the resolution layer, so a
// count that is merely line-wrap padding never reaches here.
//
// Kept in its own file so backup.go stays under the file-size ratchet's
// 800-line limit for non-test Go files (#20019).
func backupKeyShape(raw string) string {
	hexOnly := true
	for _, r := range raw {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			hexOnly = false
			break
		}
	}
	switch {
	case hexOnly && len(raw)%2 == 1:
		return fmt.Sprintf("found %d hex characters (an odd count usually means a truncated copy)", len(raw))
	case hexOnly:
		return fmt.Sprintf("found %d hex characters", len(raw))
	default:
		return fmt.Sprintf("found %d characters, not all hex digits (0-9, a-f)", len(raw))
	}
}
