package domains

import "testing"

func TestCovers(t *testing.T) {
	cases := []struct {
		sans []string
		host string
		want bool
	}{
		{[]string{"example.com"}, "example.com", true},
		{[]string{"Example.COM"}, "example.com", true},
		{[]string{"example.com"}, "www.example.com", false},
		{[]string{"*.example.com"}, "api.example.com", true},
		{[]string{"*.example.com"}, "example.com", false},
		{[]string{"*.example.com"}, "a.b.example.com", false},
		{[]string{"*.example.com"}, "api.example.org", false},
		{[]string{"*.example.com", "example.com"}, "example.com", true},
		{[]string{"w*.example.com"}, "www.example.com", false},
		{[]string{"w*.example.com"}, "w*.example.com", true},
		{[]string{"*.*.example.com"}, "a.b.example.com", false},
		{[]string{"*."}, "a.", false},
		{[]string{"*.example.com"}, ".example.com", false},
		{[]string{"*.example.com"}, "api.example.com.", false},
		{[]string{"*.example.com"}, "..example.com", false},
		{[]string{"*.xn--bcher-kva.example"}, "xn--80ak6aa92e.xn--bcher-kva.example", true},
		{[]string{"*.xn--bcher-kva.example"}, "a.b.xn--bcher-kva.example", false},
		{nil, "example.com", false},
		{[]string{""}, "example.com", false},
		{[]string{"example.com"}, "", false},
		{[]string{"*.example.com"}, "*.example.com", true},
	}
	for _, c := range cases {
		if got := Covers(c.sans, c.host); got != c.want {
			t.Errorf("Covers(%q, %q) = %v, want %v", c.sans, c.host, got, c.want)
		}
	}
}
