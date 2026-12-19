package hub

import "testing"

func TestTunnelLimitEnv(t *testing.T) {
	const name = "HIVE_TEST_TUNNEL_LIMIT"
	for _, c := range []struct {
		val  string
		want int
	}{{"", 0}, {"8M", 0}, {" 4096 ", 4096}, {"-1", -1}} {
		t.Setenv(name, c.val)
		if got := tunnelLimitEnv(name); got != c.want {
			t.Errorf("%q: got %d, want %d", c.val, got, c.want)
		}
	}
}
