package server

import "testing"

// TestNewerVersion 验证版本比较。
func TestNewerVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"v0.1.5", "0.1.4", true},
		{"v0.1.4", "v0.1.4", false},
		{"v0.1.3", "v0.1.4", false},
		{"v1.0.0", "v0.9.9", true},
		{"v0.2.0", "v0.1.9", true},
		{"0.1.5", "0.1.4", true},
		{"v0.1.5-rc1", "v0.1.4", true},
	}
	for _, c := range cases {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("newerVersion(%q, %q) = %v，期望 %v", c.a, c.b, got, c.want)
		}
	}
}
