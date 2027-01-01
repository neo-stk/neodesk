package message

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/weburl"
)

// addressVector is one line of an address recording such as
// testdata/addresses.json.gz: an address with what nodemailer normalizes it
// to.
type addressVector struct {
	In  *string `json:"in"`
	Out string  `json:"out"`
}

// readLines calls each for every line of a file of JSON lines, which may be
// gzipped.
func readLines(t testing.TB, file string, each func(line []byte)) {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var reader io.Reader = bytes.NewReader(raw)
	if strings.HasSuffix(file, ".gz") {
		if reader, err = gzip.NewReader(reader); err != nil {
			t.Fatalf("open %s: %v", file, err)
		}
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(nil, 64<<20)
	for scanner.Scan() {
		if len(bytes.TrimSpace(scanner.Bytes())) > 0 {
			each(scanner.Bytes())
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
}

// TestNodeAddressVectors replays what nodemailer's address normalization
// returned for the recorded addresses (testdata/README.md). A domain that
// reads as a host gives the same, but for a capital sigma: nodemailer made
// it the final one at the end of a word, browsers never do. What is no host
// (broken "xn--" labels, mixed writing directions, "[a@b@c]") may differ.
func TestNodeAddressVectors(t *testing.T) {
	addresses, noHost := 0, 0
	readLines(t, "testdata/addresses.json.gz", func(line []byte) {
		var v addressVector
		if err := json.Unmarshal(line, &v); err != nil {
			t.Fatalf("decode %s: %v", line, err)
		}
		if v.In == nil { // the sweep of the old tables
			return
		}
		addresses++
		got := normalizeAddress(*v.In)
		if got == v.Out {
			return
		}
		domain := (*v.In)[strings.LastIndexByte(*v.In, '@')+1:]
		if _, ok := weburl.Host(strings.ToLower(domain)); !ok || hasURLUnsafe(domain) {
			noHost++
		} else if !strings.Contains(domain, "\u03a3") {
			t.Errorf("normalizeAddress(%q)\n got  %q\n want %q", *v.In, got, v.Out)
		}
	})
	if addresses < 14000 || noHost > 322 {
		t.Fatalf("%d addresses, %d that are no host differ: more than 14000 and at most 322 are right", addresses, noHost)
	}
}

// A domain of more than 1024 characters comes back as it is, before the
// IDNA mapping, which sorts combining marks in time by the square of their
// number: a sender with such a domain is built at once (BUGS RV36). Up to
// that length a domain is mapped and encoded as nodemailer did, also with
// a label longer than the DNS allows.
func TestALongDomainIsNotMapped(t *testing.T) {
	// IDNA maps U+FF41, the wide a, to "a"
	const wide = "\uff41"
	for domain, want := range map[string]string{
		strings.Repeat(wide, 64) + ".example": strings.Repeat("a", 64) + ".example",
		strings.Repeat(wide, 1020) + ".de":    strings.Repeat("a", 1020) + ".de",
		strings.Repeat(wide, 1022) + ".de":    strings.Repeat(wide, 1022) + ".de",
		strings.Repeat(wide+"b.", 340) + "de": strings.Repeat("ab.", 340) + "de",
		strings.Repeat(wide+"b.", 341) + "de": strings.Repeat(wide+"b.", 341) + "de",
	} {
		if got := normalizeAddress("user@" + domain); got != "user@"+want {
			t.Errorf("a domain of %d characters: %.80q..., want %.80q...", utf8.RuneCountInString(domain), got, "user@"+want)
		}
	}

	// "a", then 150,000 times U+0301 and 150,000 times U+0316: sorting by
	// insertion moves every mark of the second run past the whole first run
	marks := "a" + strings.Repeat("\u0301", 150000) + strings.Repeat("\u0316", 150000) + ".example"
	text := "alert"
	start := time.Now()
	m, err := Build(Mail{From: "alerts@" + marks, To: []string{"ops@example.com", "ops@" + marks}, Text: &text}, Options{})
	if elapsed := time.Since(start); err != nil || elapsed > 5*time.Second {
		t.Fatalf("a domain of 300,000 combining marks took %v (%v)", elapsed, err)
	}
	if m.EnvelopeFrom != "alerts@"+marks || len(m.EnvelopeTo) != 2 {
		t.Fatalf("envelope from %d bytes, %d recipients", len(m.EnvelopeFrom), len(m.EnvelopeTo))
	}
}
