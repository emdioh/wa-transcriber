package main

import "testing"

func TestEnvBoolDefault(t *testing.T) {
	const key = "WAT_TEST_BOOL_DEFAULT"

	cases := []struct {
		name string
		val  string
		set  bool
		def  bool
		want bool
	}{
		{"unset defaults true", "", false, true, true},
		{"unset defaults false", "", false, false, false},
		{"empty defaults true", "", true, true, true},
		{"zero disables", "0", true, true, false},
		{"false disables", "FALSE", true, true, false},
		{"off disables", " off ", true, true, false},
		{"no disables", "no", true, true, false},
		{"one enables", "1", true, false, true},
		{"true enables", "true", true, false, true},
		{"yes enables", "yes", true, false, true},
		{"on enables", "on", true, false, true},
		{"garbage falls back to default", "maybe", true, true, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.set {
				t.Setenv(key, tc.val)
			}
			if got := envBoolDefault(key, tc.def); got != tc.want {
				t.Fatalf("envBoolDefault(%q, %v) with val=%q (set=%v) = %v, want %v",
					key, tc.def, tc.val, tc.set, got, tc.want)
			}
		})
	}
}

func TestParseListenPort(t *testing.T) {
	cases := map[string]int{
		"":               0,
		":80":            80,
		":8080":          8080,
		"127.0.0.1:9090": 9090,
		"[::1]:8443":     8443,
		":0":             0,
		":70000":         0,
		":http":          0,
	}
	for addr, want := range cases {
		if got := parseListenPort(addr); got != want {
			t.Errorf("parseListenPort(%q) = %d, want %d", addr, got, want)
		}
	}
}
