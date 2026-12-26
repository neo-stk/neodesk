package ndcli

import (
	"strings"
	"testing"
)

// Every command with two or more path arguments puts each into its own
// place.
func TestSeveralPathArguments(t *testing.T) {
	table, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, cmd := range table.Commands {
		params := pathParams(cmd.Path())
		if len(params) < 2 {
			continue
		}
		checked++
		o := &options{flags: map[string][]string{}, file: "x"}
		want := cmd.Path()
		for n, param := range paramRe.FindAllString(want, -1) {
			value := string(rune('a'+n)) + "{1}"
			o.positional = append(o.positional, value)
			want = strings.Replace(want, param, string(rune('a'+n))+"%7B1%7D", 1)
		}
		// Only the path counts here; a missing flag is another error
		req, err := buildRequest(cmd, o, nil)
		if req.path != want {
			t.Errorf("%s: path %q, want %q (%v)", cmd.Name, req.path, want, err)
		}
	}
	if checked == 0 {
		t.Fatal("no command takes two path arguments")
	}
}
