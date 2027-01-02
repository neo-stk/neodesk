package goapipath

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// The files under testdata are fixed recordings of the Node console's own
// code (testdata/README.md). Each test replays one of them.

func loadVectors(t *testing.T, name string, into any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// twoDotsRefused is how many vectors of paths.json a bug fix of BUGS.md
// changed on purpose: an id or a segment with ".." anywhere in it, which
// Node let through and its API client refused as a path afterwards, is
// refused with "Invalid <label>" (FL4).
const twoDotsRefused = 86

func TestPathVectors(t *testing.T) {
	var vectors []struct {
		Fn    string  `json:"fn"`
		Value string  `json:"value"`
		Label string  `json:"label"`
		OK    *string `json:"ok"`
		Error string  `json:"error"`
	}
	loadVectors(t, "paths.json", &vectors)
	if len(vectors) < 4000 {
		t.Fatalf("only %d vectors", len(vectors))
	}
	counts := map[string]int{}
	for _, v := range vectors {
		var got string
		var err error
		switch v.Fn {
		case "id":
			got, err = AssertSafeAPIID(v.Value, v.Label)
		case "segment":
			got, err = SafeSegment(v.Value, v.Label)
		case "path":
			continue // the check of a whole path, which goapi runs
		default:
			t.Fatalf("unknown function %q", v.Fn)
		}
		if v.OK != nil && strings.Contains(strings.TrimFunc(v.Value, httpx.IsJSSpace), "..") {
			counts["two dots refused"]++
			if err == nil || err.Error() != "Invalid "+v.Label {
				t.Errorf("%s(%q, %q) = %q, %v; want Invalid %s (FL4), Node returns %q", v.Fn, v.Value, v.Label, got, err, v.Label, *v.OK)
			}
			continue
		}
		if v.OK != nil {
			counts[v.Fn+" accepted"]++
			if err != nil || got != *v.OK {
				t.Errorf("%s(%q, %q) = %q, %v; Node returns %q", v.Fn, v.Value, v.Label, got, err, *v.OK)
			}
			continue
		}
		counts[v.Fn+" refused"]++
		if err == nil || err.Error() != v.Error {
			t.Errorf("%s(%q, %q) = %q, %v; Node throws %q", v.Fn, v.Value, v.Label, got, err, v.Error)
		}
		if !IsInvalid(err) {
			t.Errorf("%s(%q): IsInvalid(%v) is false", v.Fn, v.Value, err)
		}
	}
	for _, kind := range []string{"id accepted", "id refused", "segment accepted", "segment refused"} {
		if counts[kind] < 20 {
			t.Errorf("only %d vectors of the kind %q", counts[kind], kind)
		}
	}
	if counts["two dots refused"] != twoDotsRefused {
		t.Errorf("%d vectors with two dots in an id, want %d", counts["two dots refused"], twoDotsRefused)
	}
}

func TestJavaScriptVectors(t *testing.T) {
	var vectors []struct {
		Fn     string `json:"fn"`
		Text   string `json:"text"`
		Number string `json:"number"`
		Limit  string `json:"limit"`
		Offset string `json:"offset"`
		Cut    string `json:"cut"`
	}
	loadVectors(t, "js.json", &vectors)
	if len(vectors) < 2500 {
		t.Fatalf("only %d vectors", len(vectors))
	}
	for _, v := range vectors {
		switch v.Fn {
		case "parseInt":
			n := ParseInt(v.Text)
			if number := httpx.JSNumberString(n); number != v.Number {
				t.Errorf("ParseInt(%q) = %s, Node has %s", v.Text, number, v.Number)
			}
			// Math.min(parseInt(text) || 50, 200) and parseInt(text) || 0
			limit, offset := n, n
			if n == 0 || math.IsNaN(n) {
				limit, offset = 50, 0
			}
			limit = math.Min(limit, 200)
			if got := httpx.JSNumberString(limit); got != v.Limit {
				t.Errorf("limit of %q = %s, Node has %s", v.Text, got, v.Limit)
			}
			if got := httpx.JSNumberString(offset); got != v.Offset {
				t.Errorf("offset of %q = %s, Node has %s", v.Text, got, v.Offset)
			}
		case "slice":
			cut := httpx.JSFirst(v.Text, 64)
			if cut != v.Cut {
				t.Errorf("httpx.JSFirst(%q, 64) = %q, Node has %q", v.Text, cut, v.Cut)
			}
		default:
			t.Fatalf("unknown function %q", v.Fn)
		}
	}
}
