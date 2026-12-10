package api

import (
	"net/http/httptest"
	"testing"
)

func TestDescribeClient(t *testing.T) {
	for name, c := range map[string]struct {
		xff  []string
		want string
	}{
		"direct":                {nil, "10.0.0.9:5555"},
		"behind proxy":          {[]string{"194.36.65.187"}, "10.0.0.9:5555 (forwarded for 194.36.65.187)"},
		"spoofed then appended": {[]string{"6.6.6.6, 194.36.65.187"}, "10.0.0.9:5555 (forwarded for 194.36.65.187)"},
		"garbage is not logged": {[]string{"<script>"}, "10.0.0.9:5555"},
		"ipv6":                  {[]string{"2001:db8::1"}, "10.0.0.9:5555 (forwarded for 2001:db8::1)"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = "10.0.0.9:5555"
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := describeClient(r); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}
