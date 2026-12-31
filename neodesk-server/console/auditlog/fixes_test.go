package auditlog

import (
	"strings"
	"testing"
)

// TestRedactURLPasswordWithAt: a URL the parser refuses loses its whole
// user part up to the last "@" before the path, also a password with "@"
// in it (BUGS.md AL3).
func TestRedactURLPasswordWithAt(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"http://user:p@ss@exa mple.com/", "http://***@exa mple.com/"},
		{"http://u:a@b@c@h:65536/x", "http://***@h:65536/x"},
		{"//u:p@@host/x@y", "//***@host/x@y"},
		{"http://u:@@@exa mple.com", "http://***@exa mple.com"},
		// An empty user part has nothing to mask
		{"//@h", "//@h"},
	} {
		got := RedactURL(c.in)
		if got != c.want {
			t.Errorf("RedactURL(%q) = %q, want %q", c.in, got, c.want)
		}
		if strings.Contains(got, "ss@") || strings.Contains(got, "b@c") || strings.Contains(got, "@@") {
			t.Errorf("RedactURL(%q) = %q keeps part of the password", c.in, got)
		}
	}
}

// TestRedactDetailsEndsTheNameAtPunctuation: the name after the label of a
// sign-in entry ends before ";", so it is shortened whole (BUGS.md S19).
func TestRedactDetailsEndsTheNameAtPunctuation(t *testing.T) {
	for in, want := range map[string]string{
		"Username: alice; ip=127.0.0.1; ua=x":        "Username: a***e; ip=127.0.0.1; ua=x",
		"Username: john.doe@example.com; ip=1.2.3.4": "Username: j***m; ip=1.2.3.4",
		"User: bob":            "User: b***b",
		"username:carol;":      "username: c***l;",
		"Username: a,,b; ip=1": "Username: a***b; ip=1",
	} {
		if got := RedactDetails(in); got != want {
			t.Errorf("RedactDetails(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestRedactDetailsKeepsAccountNamesOfUserManagement: a label later in
// the text is no label, so the entries of the user management keep the
// account an administrator created, changed, deleted or reset (BUGS.md
// AL1).
func TestRedactDetailsKeepsAccountNamesOfUserManagement(t *testing.T) {
	for _, in := range []string{
		"Created user: frank (operator)",
		"Updated user: erin",
		"Deleted user: frank",
		"Reset password for user: grace",
		"Renamed user frank -> frida",
	} {
		if got := RedactDetails(in); got != in {
			t.Errorf("RedactDetails(%q) = %q, want it as it is", in, got)
		}
	}
}

// TestRedactDetailsEndsASecretAtALineBreak: a secret's value ends at a line
// break as well as at white space, so the next line stays, and a key at
// the start of a line is masked too (BUGS.md AL2).
func TestRedactDetailsEndsASecretAtALineBreak(t *testing.T) {
	for in, want := range map[string]string{
		"token=abc\r\nnext line":          `token=***\n\nnext line`,
		"password: s3cret\nmore text":     `password: ***\nmore text`,
		"lost my password:\nplease reset": `lost my password:\nplease reset`,
		"token=x\ntoken=y":                `token=***\ntoken=***`,
		"secret=x y":                      `secret=***\ny`,
	} {
		if got := RedactDetails(in); got != want {
			t.Errorf("RedactDetails(%q) = %q, want %q", in, got, want)
		}
	}
}
