package devicegroups

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
)

// The bugs of BUGS.md that this package fixed, each with the behaviour the
// fix changed. The oracle tests list the Node vectors each fix changes.

// TestMergeLeavesBannedDevicesOut: a merge of every device leaves banned
// and deleted devices out of the book, as it takes them out of the stored
// peers, with their tags; the other devices come in as before (BUGS DGR1).
func TestMergeLeavesBannedDevicesOut(t *testing.T) {
	devices := list(t, []byte(`[
		{"id":"dev-1","tags":["lab"]},
		{"id":"dev-2","tags":["banned-tag"],"banned":true},
		{"id":"dev-3","tags":["deleted-tag"],"soft_deleted":1},
		{"id":"dev-4","tags":["new"],"hostname":"h4"}]`))
	data := `{"tags":["lab"],"peers":[{"id":"dev-1","tags":["lab"]},{"id":"dev-2","tags":["kept"]}]}`
	want := `{"tags":["lab","new"],"peers":[{"id":"dev-1","tags":["lab"]},{"id":"dev-4","hostname":"h4","tags":["new"]}]}`
	if got := MergeAddressBookData(data, MergeOptions{Devices: devices}); got != want {
		t.Errorf("merge of every device:\n got  %s\n want %s", got, want)
	}
	if got := MergeAddressBookData(data, MergeOptions{Devices: devices, KnownOnly: true}); got != `{"tags":["lab"],"peers":[{"id":"dev-1","tags":["lab"]}]}` {
		t.Errorf("merge of the known peers: %s", got)
	}
}

// TestRenameKeepsEveryTag: renaming a tag replaces it and keeps every
// other tag of the device, also past the 20th; a tag that then repeats
// goes as before (BUGS DGR4).
func TestRenameKeepsEveryTag(t *testing.T) {
	tags := make([]any, 25)
	want := make([]string, 25)
	for i := range tags {
		tags[i] = "t" + strconv.Itoa(i)
		want[i] = "t" + strconv.Itoa(i)
	}
	tags[22], want[22] = "old", "new"
	if got, changed := RewriteTagsRename(tags, "old", "new"); !changed || !reflect.DeepEqual(got, want) {
		t.Errorf("rename on a device with 25 tags: %q, %v", got, changed)
	}
	if got, changed := RewriteTagsRename(tags, "old", "t24"); !changed || len(got) != 24 || got[22] != "t24" {
		t.Errorf("rename into a tag the device has: %q, %v", got, changed)
	}
}

// TestGroupPayloadRefusesValuesThatAreNoText: a submitted device group
// names the first member that is read as text but is none (a list, an
// object, a number, a flag), so the routes can refuse it where it was
// read with String(); null and a missing member are no refusal, and the
// tag filter counts only for a tag group (BUGS DGR5).
func TestGroupPayloadRefusesValuesThatAreNoText(t *testing.T) {
	for _, c := range []struct {
		body string
		want string
	}{
		{`{"name":"Lab","guid":"g-1","note":"n","team_id":"t","source_type":"tag","tag_filter":"lab"}`, ""},
		{`{"name":"Lab","guid":null,"note":null,"team_id":null}`, ""},
		{`{"name":"Lab","tag_filter":5,"tag":[1]}`, ""},
		{`{"name":["a","b"]}`, "name"},
		{`{"name":{"a":1}}`, "name"},
		{`{"name":"Lab","guid":1e21}`, "guid"},
		{`{"name":"Lab","guid":false}`, "guid"},
		{`{"name":"Lab","note":true}`, "note"},
		{`{"name":"Lab","note":5,"team_id":[]}`, "note"},
		{`{"name":"Lab","team_id":0}`, "team_id"},
		{`{"name":"Lab","source_type":"tag","tag_filter":{"x":1}}`, "tag_filter"},
		{`{"name":"Lab","dynamic":true,"tag":7}`, "tag"},
		{`{"name":7,"guid":[]}`, "name"},
	} {
		var body map[string]any
		if err := json.Unmarshal([]byte(c.body), &body); err != nil {
			t.Fatal(err)
		}
		if got := NormalizeGroupPayload(body).NotText; got != c.want {
			t.Errorf("%s: NotText %q, want %q", c.body, got, c.want)
		}
	}
}

// TestSanitizeTagTrimsAfterTheCut: a long tag whose 50th character is
// white space ends without it after the cut, where it kept the space
// (BUGS DGR6, seed c1feb613a164759d of FuzzAddressBook).
func TestSanitizeTagTrimsAfterTheCut(t *testing.T) {
	a := strings.Repeat("a", 49)
	for in, want := range map[string]string{
		a + " b":         a,
		" " + a + " bc ": a,
		a[:48] + " \tx":  a[:48],
		a + "b c":        a + "b",
	} {
		if got := SanitizeTag(in); got != want {
			t.Errorf("SanitizeTag(%q) = %q, want %q", in, got, want)
		}
	}
	if got := NormalizeTags([]any{a + " b", a}); len(got) != 1 || got[0] != a {
		t.Errorf("NormalizeTags of two tags equal after the cut: %q", got)
	}
}

// TestAccessListsOfMoreThan100: a submitted access list of more than 100
// different usernames or user groups is named, so the routes refuse it
// instead of keeping the first 100; repeats and blanks do not count
// (BUGS PA10).
func TestAccessListsOfMoreThan100(t *testing.T) {
	names := func(n int, prefix string) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = prefix + strconv.Itoa(i)
		}
		return out
	}
	repeated := append(names(100, "u"), "u1", " u2 ", "", nil)
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"name": "G", "allowed_users": names(100, "u"), "allowed_groups": names(100, "g")}, ""},
		{map[string]any{"name": "G", "allowed_users": repeated}, ""},
		{map[string]any{"name": "G", "allowed_users": names(101, "u")}, "allowed_users"},
		{map[string]any{"name": "G", "allowed_users": strings.Repeat("x,", 100) + "y,z"}, ""},
		{map[string]any{"name": "G", "allowed_groups": names(101, "g")}, "allowed_groups"},
		{map[string]any{"name": "G", "allowed_user_groups": names(101, "g")}, "allowed_groups"},
		{map[string]any{"name": "G", "user_group_guids": names(101, "g")}, "allowed_groups"},
	} {
		if got := NormalizeGroupPayload(c.body).TooLong; got != c.want {
			t.Errorf("%v: TooLong %q, want %q", c.body, got, c.want)
		}
	}
	if got := AccessListTooLong(names(101, "u"), nil); got != "allowed_users" {
		t.Errorf("AccessListTooLong of 101 names: %q", got)
	}
	if got := AccessListTooLong(nil, strings.TrimSuffix(strings.Repeat("g,", 101), ",")); got != "" {
		t.Errorf("AccessListTooLong of one guid 101 times: %q", got)
	}
}

// TestCutKeepsWholeCharacters: a tag, and the fields of a device group,
// cut to a length in UTF-16 units stop before a character outside the
// Basic Multilingual Plane that does not fit whole, where half of it was
// kept as U+FFFD (BUGS DGR2).
func TestCutKeepsWholeCharacters(t *testing.T) {
	a := func(n int) string { return strings.Repeat("a", n) }
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{a(49) + "😀", 50, a(49)},
		{a(49) + "😀b", 50, a(49)},
		{a(48) + "😀b", 50, a(48) + "😀"},
		{"😀😀", 3, "😀"},
		{"é😀", 2, "é"},
		{a(50), 50, a(50)},
	} {
		if got := jsbind.Cut(c.in, c.n); got != c.want {
			t.Errorf("cut(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
	if got := SanitizeTag(a(49) + "😀"); got != a(49) {
		t.Errorf("SanitizeTag of 49 letters and an emoji: %q", got)
	}
	if got := NormalizeTags([]any{a(49) + "😀", a(49)}); len(got) != 1 || got[0] != a(49) {
		t.Errorf("NormalizeTags of two tags equal after the cut: %q", got)
	}
	p := NormalizeGroupPayload(map[string]any{"name": a(79) + "😀", "source_type": "tag", "tag_filter": a(49) + "😀", "note": a(511) + "😀"})
	if p.Name != a(79) || p.TagFilter != a(49) || p.Note == nil || *p.Note != a(511) {
		t.Errorf("group payload: name %q, tag filter %q, note %v", p.Name, p.TagFilter, p.Note)
	}
}
