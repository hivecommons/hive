package issueshape

import "testing"

func TestFileReferenceBody(t *testing.T) {
	tests := []struct {
		body string
		want bool
	}{
		// The hivecommons/hive#20789 specimens.
		{"@reply-6119971561.md", true},
		{"@reply-6120639973.md", true},
		{"  @reply-1.md\n", true},
		{"@/tmp/reply.md", true},
		{"@out/reply", true},
		{"@./reply", true},
		// A mention, prose, or an empty body is not a file reference.
		{"@octocat", false},
		{"@octocat thanks, fixed in reply.md", false},
		{"see @reply.md", false},
		{"@reply.md\n\nand the rest of the answer", false},
		{"@", false},
		{"", false},
		{"reply.md", false},
	}
	for _, tt := range tests {
		if got := FileReferenceBody(tt.body); got != tt.want {
			t.Errorf("FileReferenceBody(%q) = %v, want %v", tt.body, got, tt.want)
		}
	}
}
