package jobs

import "testing"

func TestShortManifestID(t *testing.T) {
	cases := []struct{ in, want string }{
		{"0123456789abcdef0123456789abcdef", "0123456789abc"},
		{"corto", "corto"},
		{"", "restore"},
	}
	for _, c := range cases {
		if got := shortManifestID(c.in); got != c.want {
			t.Fatalf("shortManifestID(%q) = %q; esperado %q", c.in, got, c.want)
		}
	}
}
