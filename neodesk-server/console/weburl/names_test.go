package weburl

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"golang.org/x/net/idna"
)

// idnaRun is one entry of a sweep: the characters From to To, and what
// Node made of a label with one of them in it. Kind "x": refused. Kind
// "v": kept as it is. Kind "m": the answer is given.
type idnaRun struct {
	From, To rune
	Kind     string
	Answer   string
}

func (r *idnaRun) UnmarshalJSON(data []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if len(raw) != 4 {
		return fmt.Errorf("run with %d fields", len(raw))
	}
	if err := json.Unmarshal(raw[0], &r.From); err != nil {
		return err
	}
	if err := json.Unmarshal(raw[1], &r.To); err != nil {
		return err
	}
	if err := json.Unmarshal(raw[2], &r.Kind); err != nil {
		return err
	}
	var answer *string
	if err := json.Unmarshal(raw[3], &answer); err != nil {
		return err
	}
	if answer != nil {
		r.Answer = *answer
	}
	return nil
}

type idnaVectors struct {
	Inside []idnaRun `json:"inside"`
	First  []idnaRun `json:"first"`
	Names  []struct {
		Name string  `json:"name"`
		Host *string `json:"host"`
	} `json:"names"`
}

func loadNames(t *testing.T) (v idnaVectors) {
	t.Helper()
	file, err := os.Open("testdata/names.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(unzipped).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// hostOf is the host Node's "new URL" reports for http://name/, or
// "refused".
func hostOf(name string) string {
	u, ok := Parse("http://" + name + "/")
	if !ok {
		return "refused"
	}
	return u.Hostname
}

// The sweeps hold Node's answer for a label with one character outside
// ASCII, for every such character up to U+1FFFF and a sample beyond. Node
// knew a newer Unicode than golang.org/x/net/idna, so some characters are
// refused here that it took. No name becomes another one.
func TestInternationalHostsAgainstNode(t *testing.T) {
	v := loadNames(t)
	for _, sweep := range []struct {
		name      string
		runs      []idnaRun
		label     func(string) string
		maxDiffer int
	}{
		{"inside a label", v.Inside, func(c string) string { return "a" + c + "b" }, 62},
		{"at the start of a label", v.First, func(c string) string { return c + "a" }, 216},
	} {
		total, differ := 0, 0
		kinds := map[string]int{}
		for _, run := range sweep.runs {
			for cp := run.From; cp <= run.To; cp++ {
				total++
				kinds[run.Kind]++
				label := sweep.label(string(cp))
				want := run.Answer
				switch run.Kind {
				case "x":
					want = "refused"
				case "v":
					// The library doesn't write a label that starts with a
					// mark it knows, so none may come out
					want = "no name"
					if ascii, err := idna.Punycode.ToASCII(label); err == nil {
						want = ascii + ".example"
					}
				}
				got := hostOf(label + ".example")
				if got == want {
					continue
				}
				differ++
				// The four Hebrew letters of mathematics, which Node didn't
				// take between Latin ones
				if got != "refused" && !(cp >= 0x2135 && cp <= 0x2138) {
					t.Errorf("%s, U+%04X: host %q, Node answers %q", sweep.name, cp, got, want)
				}
			}
		}
		if total < 130000 || kinds["x"] < 50000 || kinds["v"] < 60000 || kinds["m"] < 4000 {
			t.Fatalf("%s: %d characters (%v): the sweep is not complete", sweep.name, total, kinds)
		}
		if differ > sweep.maxDiffer {
			t.Errorf("%s: %d of %d characters are refused where Node accepts them, at most %d were known", sweep.name, differ, total, sweep.maxDiffer)
		}
		t.Logf("%s: %d of %d characters are refused where Node accepts them", sweep.name, differ, total)
	}
}

// Whole names: mixed scripts, right-to-left labels, joiners, "xn--" labels
// that are valid and that are not, percent-encoded letters, long labels.
// The library keeps to the rules for right-to-left labels, where Node took
// "a\u05d0", and refuses an "xn--" label that holds only ASCII and a label
// of more than 256 characters.
func TestInternationalNamesAgainstNode(t *testing.T) {
	v := loadNames(t)
	accepted, refused, stricter := 0, 0, 0
	for _, c := range v.Names {
		want := "refused"
		if c.Host != nil {
			want = *c.Host
			accepted++
		} else {
			refused++
		}
		switch got := hostOf(c.Name); {
		case got == want:
		case got == "refused":
			stricter++
		case c.Name != "xn--b\u00fccher-kva":
			t.Errorf("host of %q is %q, Node answers %q", c.Name, got, want)
		}
	}
	if stricter > 31 {
		t.Errorf("%d names are refused where Node took them, 31 were known", stricter)
	}
	if accepted < 100 || refused < 60 {
		t.Fatalf("%d accepted and %d refused names: too few", accepted, refused)
	}
}
