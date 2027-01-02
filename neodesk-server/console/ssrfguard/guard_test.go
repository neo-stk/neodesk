package ssrfguard

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// noLookup fails the test when a check that must not need DNS asks it.
func noLookup(t *testing.T) *Guard {
	t.Helper()
	return &Guard{Lookup: func(_ context.Context, host string) ([]string, error) {
		t.Errorf("lookup of %q: this check must not resolve anything", host)
		return nil, errors.New("no lookup in this test")
	}}
}

func fixed(records ...string) *Guard {
	return &Guard{Lookup: func(context.Context, string) ([]string, error) { return records, nil }}
}

func message(err error) string {
	var refused *BlockedError
	if !errors.As(err, &refused) {
		return "<not a BlockedError>"
	}
	return refused.Message
}

func TestSafeHostnameNormalizes(t *testing.T) {
	cases := []struct{ in, want, refusal string }{
		{" Example.COM ", "example.com", ""},
		{"[2001:DB8::1]", "2001:db8::1", ""},
		{"", "", "Missing hostname"},
		{" \t", "", "Missing hostname"},
		{"[]", "", "Missing hostname"},
		{"LOCALHOST", "", "Blocked hostname: localhost"},
		{"metadata.google.internal", "", "Blocked hostname: metadata.google.internal"},
		{"Metadata.Goog", "", "Blocked hostname: metadata.goog"},
		{"localhost.localdomain", "", "Blocked hostname: localhost.localdomain"},
		{"[::1]", "", "Blocked IP address: ::1"},
		{"169.254.169.254", "", "Blocked IP address: 169.254.169.254"},
		// A dot at the end only says that a name is complete
		{"localhost.", "", "Blocked hostname: localhost"},
		{"example.com.", "example.com.", ""},
	}
	for _, c := range cases {
		got, err := SafeHostname(c.in, Options{})
		if c.refusal != "" {
			if message(err) != c.refusal {
				t.Errorf("%q: %v, want %q", c.in, err, c.refusal)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%q: %q, %v, want %q", c.in, got, err, c.want)
		}
	}
}

func TestSafeResolvedHostChecksEveryRecord(t *testing.T) {
	ctx := context.Background()
	asked := ""
	g := &Guard{Lookup: func(_ context.Context, host string) ([]string, error) {
		asked = host
		return []string{"93.184.216.34", "127.0.0.1"}, nil
	}}
	_, err := g.SafeResolvedHost(ctx, " Rebind.Example ", Options{})
	if message(err) != "Hostname rebind.example resolves to blocked address 127.0.0.1" {
		t.Errorf("public then loopback: %v", err)
	}
	if asked != "rebind.example" {
		t.Errorf("the resolver was asked for %q", asked)
	}
	if _, err := fixed("10.0.0.5").SafeResolvedHost(ctx, "nas.example", Options{}); message(err) != "Hostname nas.example resolves to blocked address 10.0.0.5" {
		t.Errorf("private record: %v", err)
	}
	if clean, err := fixed("10.0.0.5").SafeResolvedHost(ctx, "nas.example", Options{AllowPrivate: true}); err != nil || clean != "nas.example" {
		t.Errorf("private record with AllowPrivate: %q, %v", clean, err)
	}
	if _, err := fixed("::ffff:127.0.0.1").SafeResolvedHost(ctx, "mapped.example", Options{AllowPrivate: true}); message(err) != "Hostname mapped.example resolves to blocked address ::ffff:127.0.0.1" {
		t.Errorf("mapped loopback: %v", err)
	}
	if _, err := fixed().SafeResolvedHost(ctx, "empty.example", Options{}); message(err) != "No DNS records for empty.example" {
		t.Errorf("no records: %v", err)
	}
	failing := &Guard{Lookup: func(_ context.Context, host string) ([]string, error) {
		return nil, &LookupError{Code: "ENOTFOUND", Host: host}
	}}
	if _, err := failing.SafeResolvedHost(ctx, "gone.example", Options{}); message(err) != "DNS lookup failed for gone.example: getaddrinfo ENOTFOUND gone.example" {
		t.Errorf("failed lookup: %v", err)
	}
}

func TestSafeHTTPURLRefusals(t *testing.T) {
	ctx := context.Background()
	cases := []struct{ url, want string }{
		{"", "URL is required"},
		{"not a url", "Invalid URL"},
		{"//example.com/", "Invalid URL"},
		{"http://", "Invalid URL"},
		{"ftp://example.com/", "Only http and https URLs are allowed"},
		{"javascript:alert(1)", "Only http and https URLs are allowed"},
		{"http://user@example.com/", "Credentials in URL are not allowed"},
		{"http://user:pw@example.com/", "Credentials in URL are not allowed"},
		{"http://:pw@example.com/", "Credentials in URL are not allowed"},
		{"http://localhost/", "Blocked hostname: localhost"},
		{"http://2130706433/", "Blocked IP address: 127.0.0.1"},
		{"http://0x7f.1/", "Blocked IP address: 127.0.0.1"},
		{"http://0177.0.0.1/", "Blocked IP address: 127.0.0.1"},
		{"http://127.1/", "Blocked IP address: 127.0.0.1"},
		{"http://%31%32%37.0.0.1/", "Blocked IP address: 127.0.0.1"},
		{"http://[::1]/", "Blocked IP address: ::1"},
		{"http://[0:0:0:0:0:0:0:1]/", "Blocked IP address: ::1"},
		{"http://169.254.169.254/latest/meta-data/", "Blocked IP address: 169.254.169.254"},
		{"http://127.0.0.1\\@example.com/", "Blocked IP address: 127.0.0.1"},
		{"http://192.168.1.1/", "Blocked IP address: 192.168.1.1"},
	}
	for _, c := range cases {
		if _, err := fixed("93.184.216.34").SafeHTTPURL(ctx, c.url, Options{}); message(err) != c.want {
			t.Errorf("%q: %v, want %q", c.url, err, c.want)
		}
	}
	// A backslash ends the host like a slash does: what follows is path
	if parsed, err := fixed("93.184.216.34").SafeHTTPURL(ctx, "http://example.com\\@127.0.0.1/", Options{}); err != nil || parsed.Href != "http://example.com/@127.0.0.1/" {
		t.Errorf("backslash after the host: %+v, %v", parsed, err)
	}
	// "@" with nothing in front of it is no credential
	if parsed, err := fixed("93.184.216.34").SafeHTTPURL(ctx, "http://@example.com/", Options{}); err != nil || parsed.Href != "http://example.com/" {
		t.Errorf("empty user name: %+v, %v", parsed, err)
	}
	if parsed, err := fixed("192.168.1.9").SafeMonitoringURL(ctx, "HTTP://Printer.LAN:80/status?x=1#top"); err != nil || parsed.Href != "http://printer.lan/status?x=1#top" || parsed.Hostname != "printer.lan" {
		t.Errorf("monitoring URL: %+v, %v", parsed, err)
	}
	if _, err := fixed("192.168.1.9").SafeHTTPURL(ctx, "http://printer.lan/", Options{}); message(err) != "Hostname printer.lan resolves to blocked address 192.168.1.9" {
		t.Errorf("private record without AllowPrivate: %v", err)
	}
}

// An address is judged by what it is, not by how it is written: every
// spelling of loopback and link-local is refused, also in the mode for
// administrators, and every spelling of a private address without it
// (BUGS.md SC1, SC2, SC5, SC6).
func TestOtherSpellingsOfLoopbackAreBlocked(t *testing.T) {
	ctx := context.Background()
	private := Options{AllowPrivate: true}
	for _, ip := range []string{
		"0:0:0:0:0:0:0:1", "::0001", "0::1", "::ffff:7f00:1", "::FFFF:7F00:1", "0:0:0:0:0:ffff:127.0.0.1", "::127.0.0.1", "::7f00:1",
		"febf::1", "fe81::", "FE80:0:0:0:0:0:0:1", "fe80::1%eth0", "::ffff:a9fe:a9fe", "::ffff:169.254.169.254", "::169.254.0.1",
	} {
		if !IsBlockedIP(ip, Options{}) || !IsBlockedIP(ip, private) {
			t.Errorf("%s is let through", ip)
		}
	}
	for _, ip := range []string{"::ffff:a00:1", "::ffff:10.0.0.1", "::10.0.0.1", "::ffff:c0a8:101", "::ffff:ac10:1", "fd00::1", "fc00::"} {
		if !IsBlockedIP(ip, Options{}) {
			t.Errorf("%s is let through without AllowPrivate", ip)
		}
		if IsBlockedIP(ip, private) {
			t.Errorf("%s is blocked with AllowPrivate", ip)
		}
	}
	// fc00::/7 is a range, not two letters at the start of the text
	for _, ip := range []string{"fc::1", "fd::", "fe::1", "00fc::1", "::ffff:808:808", "2001:db8::1", "64:ff9b::808:808"} {
		if IsBlockedIP(ip, Options{}) {
			t.Errorf("the public address %s is blocked", ip)
		}
	}
	// Text that is no address is refused, the empty text as before
	for _, ip := range []string{"", "not-an-address", "1.2.3", "127.0.0.1.", "[::1]", "::1%"} {
		if !IsBlockedIP(ip, private) {
			t.Errorf("%q, which is no address, is let through", ip)
		}
	}

	if _, err := SafeHostname("0:0:0:0:0:0:0:1", private); message(err) != "Blocked IP address: 0:0:0:0:0:0:0:1" {
		t.Errorf("long loopback: %v", err)
	}
	if _, err := SafeHostname("[::ffff:7f00:1]", Options{}); message(err) != "Blocked IP address: ::ffff:7f00:1" {
		t.Errorf("mapped loopback in hex: %v", err)
	}
	// The URL parser writes a mapped address in hex; it is read all the same
	for url, want := range map[string]string{
		"http://[::ffff:127.0.0.1]/":       "Blocked IP address: ::ffff:7f00:1",
		"http://[::ffff:169.254.169.254]/": "Blocked IP address: ::ffff:a9fe:a9fe",
		"http://[::ffff:10.0.0.1]:8080/":   "Blocked IP address: ::ffff:a00:1",
		"http://[0:0::1]/":                 "Blocked IP address: ::1",
		"http://[febf::1]/":                "Blocked IP address: febf::1",
	} {
		if _, err := noLookup(t).SafeHTTPURL(ctx, url, Options{}); message(err) != want {
			t.Errorf("%s: %v, want %q", url, err, want)
		}
	}
	if parsed, err := noLookup(t).SafeHTTPURL(ctx, "http://[fc::1]/", Options{}); err != nil || parsed.Hostname != "[fc::1]" {
		t.Errorf("public address fc::1 in a URL: %+v, %v", parsed, err)
	}
	if _, err := fixed("not-an-address").SafeResolvedHost(ctx, "odd.example", private); message(err) != "Hostname odd.example resolves to blocked address not-an-address" {
		t.Errorf("a record that is no address: %v", err)
	}
	if _, err := fixed("93.184.216.34", "::ffff:7f00:1").SafeResolvedHost(ctx, "rebind.example", private); message(err) != "Hostname rebind.example resolves to blocked address ::ffff:7f00:1" {
		t.Errorf("a record of mapped loopback in hex: %v", err)
	}
}

// A connection to 0.0.0.0 or :: reaches the machine itself, so "this
// network" and the unspecified IPv6 address are refused in both modes
// (BUGS.md SC3).
func TestAllowPrivateStillBlocksThisNetwork(t *testing.T) {
	ctx := context.Background()
	private := Options{AllowPrivate: true}
	for _, ip := range []string{"0.0.0.0", "0.1.2.3", "0.255.255.255", "::", "0:0:0:0:0:0:0:0", "::ffff:0.0.0.0", "::ffff:0:0", "::0.0.0.2"} {
		if !IsBlockedIP(ip, private) || !IsBlockedIP(ip, Options{}) {
			t.Errorf("%s is let through", ip)
		}
	}
	if IsBlockedIP("1.0.0.0", private) || IsBlockedIP("10.0.0.0", private) {
		t.Error("an address next to 0.0.0.0/8 is blocked")
	}
	if _, err := SafeHostname("0.0.0.0", private); message(err) != "Blocked IP address: 0.0.0.0" {
		t.Errorf("0.0.0.0: %v", err)
	}
	if _, err := noLookup(t).SafeResolvedHost(ctx, "[::]", private); message(err) != "Blocked IP address: ::" {
		t.Errorf("[::]: %v", err)
	}
	if _, err := fixed("10.0.0.5", "0.0.0.0").SafeResolvedHost(ctx, "zero.example", private); message(err) != "Hostname zero.example resolves to blocked address 0.0.0.0" {
		t.Errorf("a name of 0.0.0.0: %v", err)
	}
	for url, want := range map[string]string{
		"http://0.0.0.0:5000/":   "Blocked IP address: 0.0.0.0",
		"http://0/":              "Blocked IP address: 0.0.0.0",
		"https://[::]:8443/":     "Blocked IP address: ::",
		"http://0x0.0x1.0.0/abc": "Blocked IP address: 0.1.0.0",
	} {
		if _, err := noLookup(t).SafeMonitoringURL(ctx, url); message(err) != want {
			t.Errorf("%s: %v, want %q", url, err, want)
		}
	}
}

// The guard hands back the addresses it checked, for the connection that
// follows; a second lookup could answer with another one (BUGS.md SC4).
func TestCheckHostReturnsTheAddressesItChecked(t *testing.T) {
	ctx := context.Background()
	answers := [][]string{{"93.184.216.34", "2606:2800:220:1::1"}, {"127.0.0.1"}}
	lookups := 0
	g := &Guard{Lookup: func(context.Context, string) ([]string, error) {
		lookups++
		return answers[min(lookups, len(answers))-1], nil
	}}
	checked, err := g.CheckHost(ctx, " Rebind.Example ", Options{})
	if err != nil || checked.Name != "rebind.example" || strings.Join(checked.Addresses, " ") != "93.184.216.34 2606:2800:220:1::1" || lookups != 1 {
		t.Errorf("a name: %+v, %v, %d lookups", checked, err, lookups)
	}
	if checked, err := noLookup(t).CheckHost(ctx, "[2001:DB8::1]", Options{}); err != nil || checked.Name != "2001:db8::1" || strings.Join(checked.Addresses, " ") != "2001:db8::1" {
		t.Errorf("an address: %+v, %v", checked, err)
	}
	if _, err := g.CheckHost(ctx, "rebind.example", Options{}); message(err) != "Hostname rebind.example resolves to blocked address 127.0.0.1" {
		t.Errorf("the second lookup: %v", err)
	}
	parsed, checked, err := fixed("10.0.0.7").CheckHTTPURL(ctx, "http://NAS.lan:8080/x", Options{AllowPrivate: true})
	if err != nil || parsed.Href != "http://nas.lan:8080/x" || checked.Name != "nas.lan" || strings.Join(checked.Addresses, " ") != "10.0.0.7" {
		t.Errorf("a URL: %+v, %+v, %v", parsed, checked, err)
	}
	if _, checked, err := noLookup(t).CheckHTTPURL(ctx, "http://127.0.0.1/", Options{AllowPrivate: true}); message(err) != "Blocked IP address: 127.0.0.1" || checked.Addresses != nil {
		t.Errorf("a refused URL: %+v, %v", checked, err)
	}
}

func TestSystemLookupReadsOldIPv4Spellings(t *testing.T) {
	cases := map[string]string{
		"2130706433": "127.0.0.1", "0x7f.1": "127.0.0.1", "0177.0.0.1": "127.0.0.1", "127.1": "127.0.0.1",
		"01.2.3.4": "1.2.3.4", "134744072": "8.8.8.8", "10.1.2": "10.1.0.2", "0xa.0x1.0x2.0x3": "10.1.2.3",
	}
	for in, want := range cases {
		got, err := SystemLookup(context.Background(), in)
		if err != nil || len(got) != 1 || got[0] != want {
			t.Errorf("%s: %v, %v, want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"1.2.3.4.", "0x", "4294967296", "1.2.3.256", "256.1", "1..2", "08", "1.2.3.4.5", "-1", ""} {
		if got, ok := legacyIPv4(in); ok {
			t.Errorf("%q read as the address %s", in, got)
		}
	}
	// With such a name the guard refuses loopback by the resolved address
	g := &Guard{}
	if _, err := g.SafeResolvedHost(context.Background(), "2130706433", Options{AllowPrivate: true}); message(err) != "Hostname 2130706433 resolves to blocked address 127.0.0.1" {
		t.Errorf("decimal loopback: %v", err)
	}
}

func TestLookupErrorText(t *testing.T) {
	if got := lookupError(context.DeadlineExceeded, "slow.example").Error(); got != "getaddrinfo EAI_AGAIN slow.example" {
		t.Errorf("deadline: %q", got)
	}
}

// An IPv4 address carried in a NAT64 (64:ff9b::/96, 64:ff9b:1::/48), 6to4
// (2002::/16) or IPv4-translated (::ffff:0:0:0/96) address counts as that
// IPv4 address; site-local addresses (fec0::/10) are private; the
// metadata services at fd00:ec2::/32 and 100.100.100.200 are refused in
// both modes (BUGS RV46). Public addresses inside those prefixes pass.
func TestEmbeddedAndMetadataAddresses(t *testing.T) {
	for _, c := range []struct {
		ip              string
		strict, private bool
	}{
		{"64:ff9b::7f00:1", true, true},
		{"64:ff9b::a9fe:a9fe", true, true},
		{"64:ff9b::a00:1", true, false},
		{"64:ff9b::10.0.0.1", true, false},
		{"64:ff9b:1::a00:1", true, false},
		{"64:ff9b:1:abcd::7f00:1", true, true},
		{"2002:a00:1::1", true, false},
		{"2002:7f00:1:5::9", true, true},
		{"2002:a9fe:a9fe::", true, true},
		{"::ffff:0:10.0.0.1", true, false},
		{"::ffff:0:7f00:1", true, true},
		{"fec0::1", true, false},
		{"feff::1", true, false},
		{"fd00:ec2::254", true, true},
		{"fd00:ec2:1::1", true, true},
		{"100.100.100.200", true, true},
		{"::ffff:100.100.100.200", true, true},
		{"64:ff9b::6464:64c8", true, true},
		// Public IPv4 addresses inside the prefixes, and their neighbours
		{"64:ff9b::808:808", false, false},
		{"64:ff9b:1::808:808", false, false},
		{"2002:808:808::1", false, false},
		{"::ffff:0:8.8.8.8", false, false},
		{"fd00:ec3::1", true, false},
		{"100.100.100.201", true, false},
		{"64:ff9c::a00:1", false, false},
	} {
		if got := IsBlockedIP(c.ip, Options{}); got != c.strict {
			t.Errorf("IsBlockedIP(%q) = %v, want %v", c.ip, got, c.strict)
		}
		if got := IsBlockedIP(c.ip, Options{AllowPrivate: true}); got != c.private {
			t.Errorf("IsBlockedIP(%q) for the network tools = %v, want %v", c.ip, got, c.private)
		}
	}
}

func TestTakeTurns(t *testing.T) {
	for _, tc := range []struct{ in, want []string }{
		{[]string{"::1", "::2", "10.0.0.1", "10.0.0.2", "10.0.0.3"}, []string{"::1", "10.0.0.1", "::2", "10.0.0.2", "10.0.0.3"}},
		{[]string{"10.0.0.1", "::1", "10.0.0.2"}, []string{"10.0.0.1", "::1", "10.0.0.2"}},
		{[]string{"10.0.0.1", "10.0.0.1", "10.0.0.2"}, []string{"10.0.0.1", "10.0.0.2"}},
		{[]string{"::1", "not an address", "::1"}, []string{"::1"}},
		{nil, nil},
	} {
		if got := TakeTurns(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("TakeTurns(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestNamesOutsideASCII: a name with letters outside ASCII is checked and
// looked up in the form the resolver gets, so an address or a refused name
// in wide letters or other digits is seen as what it is.
func TestNamesOutsideASCII(t *testing.T) {
	for host, want := range map[string]string{
		"B\u00dcCHER.de":                     "xn--bcher-kva.de",
		" m\u00fcnchen.example ":             "xn--mnchen-3ya.example",
		"\uff11\uff12\uff17.0.0.1":           "Blocked IP address: 127.0.0.1",
		"127\u30020\u30020\u30021":           "Blocked IP address: 127.0.0.1",
		"\u2460\u2461\u2466.0.0.1":           "Blocked IP address: 127.0.0.1",
		"\uff4cocalhost":                     "Blocked hostname: localhost",
		"metadata\uff0egoogle\uff0einternal": "Blocked hostname: metadata.google.internal",
		"a\u200d.example":                    "a\u200d.example", // no host name: the resolver has the last word
		"\uff11\uff16\uff19.254.169.254":     "Blocked IP address: 169.254.169.254",
		"%ef%bc%91\uff12\uff17.0.0.1":        "%ef%bc%91\uff12\uff17.0.0.1", // an escape is no letter
	} {
		got, err := SafeHostname(host, Options{})
		if err != nil {
			got = refusalText(err)
		}
		if got != want {
			t.Errorf("%q: %q, want %q", host, got, want)
		}
	}
}
