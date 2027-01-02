package httpx

import "testing"

// A cut text ends at a character's start.
func TestCutBytes(t *testing.T) {
	for _, c := range []struct {
		text string
		n    int
		want string
	}{{"abc", 5, "abc"}, {"abcdef", 3, "abc"}, {"aé", 2, "a"}, {"aé", 3, "aé"}, {"éé", 1, ""}} {
		if got := CutBytes(c.text, c.n); got != c.want {
			t.Errorf("CutBytes(%q, %d) = %q, want %q", c.text, c.n, got, c.want)
		}
	}
}
