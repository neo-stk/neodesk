package permissions

import "testing"

// A role's name and description take no control characters; only a
// description has line breaks.
func TestRoleTextsTakeNoControlCharacters(t *testing.T) {
	for text, want := range map[string]struct{ label, description bool }{
		"Help desk":      {true, true},
		"Help\ndesk":     {false, true},
		"Help\tdesk":     {false, false},
		"Help\x1b[31m":   {false, false},
		"Help\u0085desk": {false, false},
	} {
		if _, err := checkLabel(text); (err == nil) != want.label {
			t.Errorf("name %q: %v", text, err)
		}
		if _, err := checkDescription(text); (err == nil) != want.description {
			t.Errorf("description %q: %v", text, err)
		}
	}
}
