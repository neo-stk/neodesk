package users

import "testing"

// A name is taken out whole, also where a full stop, a hyphen or another
// joint of the sentence touches it, and never out of a longer name.
func TestNamesAreFoundAtTheEdgeOfASentence(t *testing.T) {
	m := newNameMatcher("bob", "bob@example.test")
	for text, want := range map[string]string{
		"Asked bob.":                     "Asked " + erasedName + ".",
		"Asked bob...":                   "Asked " + erasedName + "...",
		"bob-":                           erasedName + "-",
		"-bob said":                      "-" + erasedName + " said",
		"see .bob, then @bob: yes":       "see ." + erasedName + ", then @" + erasedName + ": yes",
		"Mailed Bob@example.test.":       "Mailed " + erasedName + ".",
		"bob. bob. bob.":                 erasedName + ". " + erasedName + ". " + erasedName + ".",
		"bob.smith, jim-bob and bob_2":   "bob.smith, jim-bob and bob_2",
		"x@bob, bob@other.test, bobby.":  "x@bob, bob@other.test, bobby.",
		"nbob@example.test, a.bob@x.org": "nbob@example.test, a.bob@x.org",
	} {
		if got := m.replace(text); got != want {
			t.Errorf("replace(%q) = %q, want %q", text, got, want)
		}
	}
}
