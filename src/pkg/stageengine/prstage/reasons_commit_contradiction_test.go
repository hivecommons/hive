package prstage

import "testing"

// A commit-message contradiction (hivecommons/hive#26452) is a closing-link
// reason with its own prefix, so the stage engine and the note to the author
// can tell it from the body-only contradiction.
func TestParseClosingLinkReasonCommitContradiction(t *testing.T) {
	const reason = "closing-contradiction-commit:#195"
	prefix, number, ok := ParseClosingLinkReason(reason)
	if prefix != "closing-contradiction-commit:" || number != 195 || !ok {
		t.Fatalf("ParseClosingLinkReason(%q) = %q, %d, %v; want %q, 195, true", reason, prefix, number, ok, "closing-contradiction-commit:")
	}
	// The body-only reason keeps its own prefix.
	if prefix, number, ok := ParseClosingLinkReason("closing-contradiction:#195"); prefix != ClosingContradictionReasonPrefix || number != 195 || !ok {
		t.Fatalf("ParseClosingLinkReason(closing-contradiction:#195) = %q, %d, %v; want %q, 195, true", prefix, number, ok, ClosingContradictionReasonPrefix)
	}
}
