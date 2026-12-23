package github

import "testing"

func TestGitTransportLines(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want bool
	}{
		{"connect failure", []string{"fatal: unable to access 'https://github.com/hivecommons/hive/': Failed to connect to github.com port 443 after 46 ms: Could not connect to server"}, true},
		{"rpc failed", []string{"error: RPC failed; curl 56 GnuTLS recv error (-110): The TLS connection was non-properly terminated."}, true},
		{"early eof", []string{"fatal: early EOF"}, true},
		{"test failure", []string{"--- FAIL: TestX (0.01s)"}, false},
		{"aggregator", []string{"Failing shard(s): test-sliced"}, false},
		{"empty", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := make([]string, 0, len(tt.in))
			for _, l := range tt.in {
				lines = append(lines, DependencyBotRedNormalizeLine(l))
			}
			if got := gitTransportLines(lines); got != tt.want {
				t.Fatalf("gitTransportLines(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}
