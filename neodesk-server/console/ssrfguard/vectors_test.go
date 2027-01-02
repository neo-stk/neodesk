package ssrfguard

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/ssrfguard/guardtest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/weburl"
)

// testdata/vectors.jsonl.gz was recorded from web-nodejs/lib/ssrfGuard.js
// and Node's URL parser. Every line is one call and its answer; the tests
// replay them all.

type vectorScenario struct {
	Name    string   `json:"name"`
	Records []string `json:"records"`
	None    bool     `json:"none"`
	Error   string   `json:"error"`
}

type vectorLookup struct {
	Host string `json:"host"`
}

type vectorURL struct {
	Href     string `json:"href"`
	Protocol string `json:"protocol"`
	Username string `json:"username"`
	Password string `json:"password"`
	Hostname string `json:"hostname"`
	Port     string `json:"port"`
	Pathname string `json:"pathname"`
	Search   string `json:"search"`
	Hash     string `json:"hash"`
}

type vector struct {
	Fn           string          `json:"fn"`
	IP           string          `json:"ip"`
	Host         string          `json:"host"`
	URL          string          `json:"url"`
	AllowPrivate bool            `json:"allowPrivate"`
	Blocked      bool            `json:"blocked"`
	OK           json.RawMessage `json:"ok"`
	Err          *string         `json:"err"`
	Code         string          `json:"code"`
	Fail         bool            `json:"fail"`
	Scenario     vectorScenario  `json:"scenario"`
	Lookups      []vectorLookup  `json:"lookups"`
}

func loadVectors(t testing.TB) []vector {
	t.Helper()
	f, err := os.Open("testdata/vectors.jsonl.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var out []vector
	lines := bufio.NewScanner(zr)
	lines.Buffer(make([]byte, 1<<20), 1<<24)
	for lines.Scan() {
		var v vector
		if err := json.Unmarshal(lines.Bytes(), &v); err != nil {
			t.Fatalf("vector %d: %v", len(out)+1, err)
		}
		out = append(out, v)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// scripted is a resolver that answers what the vector's scenario says and
// notes what it was asked.
func scripted(sc vectorScenario, asked *[]string) *Guard {
	return &Guard{Lookup: func(_ context.Context, host string) ([]string, error) {
		*asked = append(*asked, host)
		if sc.Error != "" {
			return nil, errors.New(sc.Error)
		}
		return sc.Records, nil
	}}
}

func sameLookups(asked []string, want []vectorLookup) bool {
	if len(asked) != len(want) {
		return false
	}
	for i := range want {
		if asked[i] != want[i].Host {
			return false
		}
	}
	return true
}

// refusal is the text of a refusal, or "<...>" for an error of another
// kind, and "" for no error.
func refusalText(err error) string {
	if err == nil {
		return ""
	}
	var refused *BlockedError
	if errors.As(err, &refused) {
		return refused.Message
	}
	return "<" + err.Error() + ">"
}

func nodeRefusal(v vector) string {
	if v.Err == nil {
		return ""
	}
	if v.Code != "SSRF_BLOCKED" {
		return "<code " + v.Code + ">"
	}
	return *v.Err
}

// hostOf is the host a check by name sees, "" when v is no such check.
func hostOf(v vector) string {
	switch v.Fn {
	case "hostname", "resolved":
		return normalizeHostname(v.Host)
	case "httpUrl", "monitoringUrl":
		if u, ok := weburl.Parse(v.URL); ok && strings.HasPrefix(u.Protocol, "http") {
			return normalizeHostname(u.Hostname)
		}
	}
	return ""
}

// TestNodeVectors replays what the Node guard answered. Where the port
// answers otherwise on purpose, guardtest names the fixed row of BUGS.md,
// and the counts of those rows are logged.
func TestNodeVectors(t *testing.T) {
	ctx := context.Background()
	counts := map[string]int{}
	changed := map[string]int{}
	failures, letters, dots := 0, 0, 0
	fail := func(format string, args ...any) {
		failures++
		if failures <= 12 {
			t.Errorf(format, args...)
		}
	}
	// compare checks the outcome of a check here against Node's: the same
	// refusal, or a difference a fixed row explains. It reports whether
	// both passed, so the caller compares what they returned.
	compare := func(i int, what string, v vector, err error) bool {
		nodeErr, goErr := nodeRefusal(v), refusalText(err)
		if nodeErr == goErr {
			return nodeErr == ""
		}
		bug := guardtest.MessageChange(nodeErr, goErr, v.AllowPrivate)
		if bug == "unexplained" {
			fail("vector %d: %s, allowPrivate %v, scenario %s: %q here, Node %q", i, what, v.AllowPrivate, v.Scenario.Name, goErr, nodeErr)
		}
		changed[bug]++
		return false
	}
	ask := func(v vector) (err error) {
		var asked []string
		g, opts := scripted(v.Scenario, &asked), Options{AllowPrivate: v.AllowPrivate}
		switch v.Fn {
		case "hostname":
			_, err = SafeHostname(v.Host, opts)
		case "resolved":
			_, err = g.SafeResolvedHost(ctx, v.Host, opts)
		case "httpUrl":
			_, err = g.SafeHTTPURL(ctx, v.URL, opts)
		case "monitoringUrl":
			_, err = g.SafeMonitoringURL(ctx, v.URL)
		}
		return err
	}
	for i, v := range loadVectors(t) {
		if (v.Fn == "hostname" || v.Fn == "resolved") && strings.ContainsFunc(v.Host, func(r rune) bool { return r >= utf8.RuneSelf }) {
			// The guard writes such a name as it is looked up, Node kept the
			// letters (TestNamesOutsideASCII). What Node refused is refused.
			letters++
			if ask(v) == nil && v.Err != nil {
				fail("vector %d: %s %q passes, Node said %q", i, v.Fn, v.Host, *v.Err)
			}
			continue
		}
		if name := hostOf(v); strings.HasSuffix(name, ".") && blockedHostnames[strings.TrimSuffix(name, ".")] {
			// Node took a refused name with a dot at its end for another one
			dots++
			if ask(v) == nil {
				fail("vector %d: %s %q%q passes", i, v.Fn, v.Host, v.URL)
			}
			continue
		}
		counts[v.Fn]++
		opts := Options{AllowPrivate: v.AllowPrivate}
		switch v.Fn {
		case "isBlockedIp":
			if node := guardtest.NodeBlocked(v.IP, v.AllowPrivate); node != v.Blocked {
				t.Fatalf("vector %d: guardtest.NodeBlocked(%q, %v) = %v, Node said %v: the rule of the Node guard is written down wrong", i, v.IP, v.AllowPrivate, node, v.Blocked)
			}
			want := guardtest.Blocked(v.IP, v.AllowPrivate)
			if got := IsBlockedIP(v.IP, opts); got != want {
				fail("vector %d: IsBlockedIP(%q, %+v) = %v, want %v (Node says %v)", i, v.IP, opts, got, want, v.Blocked)
			}
			if bug := guardtest.Change(v.IP, v.AllowPrivate); bug != "" {
				changed[bug]++
			}

		case "hostname":
			got, err := SafeHostname(v.Host, opts)
			if !compare(i, fmt.Sprintf("SafeHostname(%q)", v.Host), v, err) {
				continue
			}
			var want string
			_ = json.Unmarshal(v.OK, &want)
			if got != want {
				fail("vector %d: SafeHostname(%q, %+v) = %q, Node says %q", i, v.Host, opts, got, want)
			}

		case "resolved":
			var asked []string
			got, err := scripted(v.Scenario, &asked).SafeResolvedHost(ctx, v.Host, opts)
			if !sameLookups(asked, v.Lookups) {
				fail("vector %d: SafeResolvedHost(%q) asked the resolver for %q, Node for %+v", i, v.Host, asked, v.Lookups)
			}
			if !compare(i, fmt.Sprintf("SafeResolvedHost(%q)", v.Host), v, err) {
				continue
			}
			var want string
			_ = json.Unmarshal(v.OK, &want)
			if got != want {
				fail("vector %d: SafeResolvedHost(%q, %+v, %s) = %q, Node says %q", i, v.Host, opts, v.Scenario.Name, got, want)
			}

		case "parse":
			if !utf8.ValidString(v.URL) {
				continue
			}
			got, ok := weburl.Parse(v.URL)
			if v.Fail {
				if ok {
					fail("vector %d: weburl.Parse(%q) = %+v, Node throws", i, v.URL, got)
				}
				continue
			}
			var want vectorURL
			_ = json.Unmarshal(v.OK, &want)
			if !ok {
				fail("vector %d: weburl.Parse(%q) fails, Node says %+v", i, v.URL, want)
				continue
			}
			have := vectorURL{Href: got.Href, Protocol: got.Protocol, Username: got.Username, Password: got.Password, Hostname: got.Hostname, Port: got.Port, Pathname: got.Pathname, Search: got.Search, Hash: got.Hash}
			if want.Protocol != "http:" && want.Protocol != "https:" {
				// Only what a check reads is kept for other schemes
				want.Href, want.Pathname, want.Search, want.Hash = "", "", "", ""
			}
			if !reflect.DeepEqual(have, want) {
				if reflect.DeepEqual(have, withDotsResolved(want)) {
					changed["SC10"]++
					continue
				}
				fail("vector %d: weburl.Parse(%q)\n got  %+v\n node %+v", i, v.URL, have, want)
			}

		case "httpUrl", "monitoringUrl":
			if !utf8.ValidString(v.URL) {
				continue
			}
			var asked []string
			g := scripted(v.Scenario, &asked)
			var got *weburl.URL
			var err error
			if v.Fn == "monitoringUrl" {
				got, err = g.SafeMonitoringURL(ctx, v.URL)
			} else {
				got, err = g.SafeHTTPURL(ctx, v.URL, opts)
			}
			if !sameLookups(asked, v.Lookups) {
				fail("vector %d: %s(%q) asked the resolver for %q, Node for %+v", i, v.Fn, v.URL, asked, v.Lookups)
			}
			if v.Fn == "monitoringUrl" {
				v.AllowPrivate = true
			}
			if !compare(i, fmt.Sprintf("%s(%q)", v.Fn, v.URL), v, err) {
				continue
			}
			var want vectorURL
			_ = json.Unmarshal(v.OK, &want)
			if got.Href != want.Href || got.Hostname != want.Hostname {
				fail("vector %d: %s(%q, %+v, %s) = %+v, Node says %+v", i, v.Fn, v.URL, opts, v.Scenario.Name, got, want)
			}

		default:
			t.Fatalf("vector %d: unknown fn %q", i, v.Fn)
		}
	}
	if failures > 12 {
		t.Errorf("%d more differences not shown", failures-12)
	}
	for fn, least := range map[string]int{"isBlockedIp": 10000, "hostname": 1900, "resolved": 4900, "parse": 9000, "httpUrl": 9000, "monitoringUrl": 1500} {
		if counts[fn] < least {
			t.Errorf("%d vectors for %s, want at least %d: is the recorded file complete?", counts[fn], fn, least)
		}
	}
	if letters < 30000 {
		t.Errorf("%d vectors with letters outside ASCII: is the recorded file complete?", letters)
	}
	if dots < 90 {
		t.Errorf("%d vectors with a refused name and a dot: is the recorded file complete?", dots)
	}
	t.Logf("replayed %v; answers that differ from Node's for a fixed row: %v", counts, changed)
}

// withDotsResolved is the URL Node parsed with the dot segments of its
// path resolved as the URL standard does: Node's parser left some in
// (BUGS.md SC10).
func withDotsResolved(u vectorURL) vectorURL {
	if !strings.HasPrefix(u.Pathname, "/") {
		return u
	}
	rest, ok := strings.CutSuffix(u.Href, u.Pathname+u.Search+u.Hash)
	if !ok {
		return u
	}
	segments := strings.Split(u.Pathname[1:], "/")
	var kept []string
	for i, segment := range segments {
		last := i == len(segments)-1
		switch strings.ToLower(segment) {
		case "..", ".%2e", "%2e.", "%2e%2e":
			if len(kept) > 0 {
				kept = kept[:len(kept)-1]
			}
			if last {
				kept = append(kept, "")
			}
		case ".", "%2e":
			if last {
				kept = append(kept, "")
			}
		default:
			kept = append(kept, segment)
		}
	}
	u.Pathname = "/" + strings.Join(kept, "/")
	u.Href = rest + u.Pathname + u.Search + u.Hash
	return u
}
