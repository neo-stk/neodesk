package reqquery

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
)

// deepIndexQuery is a query of about 32 KB whose 1,000 keys each ask for
// five nested lists with one element at index 999.
func deepIndexQuery() string {
	parts := make([]string, 1000)
	for i := range parts {
		parts[i] = fmt.Sprintf("k%d%s=x", i, strings.Repeat("[999]", 5))
	}
	return strings.Join(parts, "&")
}

// allocated is how many bytes f allocates.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestIndexCostsOneEntry: a list's element at index 999 costs one entry,
// not 1,000 places, so a 32 KB query costs memory in proportion to its
// length (BUGS.md RV99).
func TestIndexCostsOneEntry(t *testing.T) {
	query := deepIndexQuery()
	var q *Query
	if n := allocated(func() { q = of(query) }); n > 16<<20 {
		t.Errorf("a %d byte query allocated %d MB", len(query), n>>20)
	}
	if got, _ := json.Marshal(q.Get("k7").JSON()); string(got) != `[[[[["x"]]]]]` {
		t.Errorf("k7 = %s", got)
	}
}

// TestQueryMatchesExpress: the parser gives the objects Express gave for the
// recorded queries of package qs.
func TestQueryMatchesExpress(t *testing.T) {
	file, err := os.Open("../../../qs/testdata/queries.jsonl.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	lines := json.NewDecoder(unzipped)
	count := 0
	for ; lines.More(); count++ {
		var line [2]json.RawMessage
		var query string
		if err := lines.Decode(&line); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(line[0], &query); err != nil {
			t.Fatal(err)
		}
		recorded, err := goapi.Parse(line[1])
		if err != nil {
			t.Fatal(err)
		}
		got := &Query{q: parseQuery(query)}
		for _, name := range recorded.(*goapi.Object).Keys() {
			is, _ := json.Marshal(got.Get(name).JSON())
			want, _ := json.Marshal(recorded.(*goapi.Object).Get(name))
			if string(is) != string(want) {
				t.Errorf("%.80q: %s is %.200s, Express gave %.200s", query, name, is, want)
			}
		}
	}
	if count < 5000 {
		t.Fatalf("only %d queries", count)
	}
}
