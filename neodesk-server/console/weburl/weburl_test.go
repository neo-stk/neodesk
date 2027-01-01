package weburl

import "testing"

// Dot segments are resolved as the URL standard and browsers do, also
// after a segment that starts with a dot (BUGS.md SC10).
func TestParseResolvesDotSegmentsAfterADotName(t *testing.T) {
	for in, want := range map[string]string{
		"http://h/.well-known/../x":        "/x",
		"http://h/a/.b/./c":                "/a/.b/c",
		"http://h/a/.git/../../etc/passwd": "/etc/passwd",
		"http://h/.x/y/..":                 "/.x/",
		"http://h/.well-known/acme":        "/.well-known/acme",
		"https://h/a/b/../c?x=/../y#/../z": "/a/c",
	} {
		u, ok := Parse(in)
		if !ok || u.Pathname != want {
			t.Errorf("%s: %+v, want the path %s", in, u, want)
		}
	}
	if u, ok := Parse("http://h/.well-known/../x?q#f"); !ok || u.Href != "http://h/x?q#f" {
		t.Errorf("href: %+v", u)
	}
}
