package netutil

import "testing"

func TestIsLoopbackHost(t *testing.T) {
	cases := map[string]bool{
		"localhost":             true,
		"LOCALHOST":             true,
		"LocalHost:3000":        true,
		"localhost.":            true,
		"x.localhost":           true,
		"API.Localhost:8080":    true,
		"a.b.localhost":         true,
		"127.0.0.1":             true,
		"127.0.0.1:8080":        true,
		"127.0.0.53":            true,
		"::1":                   true,
		"[::1]":                 true,
		"[::1]:3000":            true,
		"::ffff:127.0.0.1":      true,
		"[::ffff:127.0.0.1]:80": true,
		"example.com":           false,
		"example.com:80":        false,
		"10.0.0.5:3000":         false,
		"::ffff:10.0.0.5":       false,
		"":                      false,
		"localhost.evil.x":      false,
		"notlocalhost":          false,
		"evil-localhost":        false,
		"localhost.com":         false,
	}
	for in, want := range cases {
		if got := IsLoopbackHost(in); got != want {
			t.Errorf("IsLoopbackHost(%q) = %v, want %v", in, got, want)
		}
	}
}
