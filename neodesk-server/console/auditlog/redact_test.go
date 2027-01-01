package auditlog

import "testing"

func TestRedactUsername(t *testing.T) {
	cases := []struct{ in, want string }{
		{"a", "***"},
		{"ab", "***"},
		{"abc", "a***c"},
		{"  admin\t", "a***n"},
		{"   ", "(empty)"},
		{"\ufeffadmin\u00a0", "a***n"},
		// U+0085 is no white space for JavaScript.
		{"\u0085admin", "\u0085***n"},
		// Lengths count UTF-16 code units: one emoji is two.
		{"\U0001F600", "***"},
		{"\U0001F600a", "\uFFFD***a"},
		{"a\U0001F600", "a***\uFFFD"},
		{"\u00e9t\u00e9", "\u00e9***\u00e9"},
		{"bad\xffbyte", "b***e"},
		{"\xffab", "\uFFFD***b"},
	}
	for _, c := range cases {
		if got := RedactUsername(c.in); got != c.want {
			t.Errorf("RedactUsername(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSanitizeLogValue(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"a\r\nb", `a\n\nb`},
		{"a\rb", `a\nb`},
		{"a\u2028b\u2029c", `a\nb\nc`},
		{"a\u0085b\vc\td", "a\u0085b\vc\td"},
		{`a\nb`, `a\nb`},
	}
	for _, c := range cases {
		if got := SanitizeLogValue(c.in); got != c.want {
			t.Errorf("SanitizeLogValue(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRedactDetails(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty stays empty", "", ""},
		{"plain text", "User logged in", "User logged in"},
		// The name ends before the semicolon
		{"punctuation after the name", "Username: alice; ip=203.0.113.7", "Username: a***e; ip=203.0.113.7"},
		{"user label", "User: bob, IP: 198.51.100.4", "User: b***, IP: 198.51.100.4"},
		{"label in any letter case", "USERNAME: carol", "USERNAME: c***l"},
		{"label inside a word", "Users: bob XUser: bob", "Users: bob XUser: bob"},
		{"a label after the start", "Updated user: erin and Created user dave", "Updated user: erin and Created user dave"},
		{"no space after the colon", "User:bob", "User: b***b"},
		{"every key", "password=a secret:b token = c api_key=d api-key=e key=f", "password=*** secret:*** token = *** api_key=*** api-key=*** key=***"},
		{"key in any letter case", "PASSWORD=a Token: b", "PASSWORD=*** Token: ***"},
		{"key at the end of a word", "monkey=1 apikey=2 my_key=3", "monkey=1 apikey=2 my_key=3"},
		{"key after a hyphen or a dot", "x-api-key: abc my.token=abc", "x-api-key: *** my.token=***"},
		{"value ends at white space", "token=abc def", "token=*** def"},
		{"line breaks", "a\r\nb\u2028c", `a\n\nb\nc`},
		{"a line break ends a value", "token=abc\ntoken=def", `token=***\ntoken=***`},
		{"no-break space is white space", "User:\u00a0bob\u00a0x", "User: b***b\u00a0x"},
		{"U+0085 is not", "token=a\u0085b c", "token=*** c"},
		{"only ASCII letters fold", "\u017fecret=x to\u212aen=y", "\u017fecret=x to\u212aen=y"},
		{"label then key", "User: token=abc", "User: t***c"},
		{"key then label", "token: User: bob", "token: *** bob"},
		{"emoji name", "Username: \U0001F600xy", "Username: \uFFFD***y"},
		{"bytes that are no UTF-8", "token=a\xffb User: \xffbc", "token=*** User: \uFFFDbc"},
	}
	for _, c := range cases {
		if got := RedactDetails(c.in); got != c.want {
			t.Errorf("%s: RedactDetails(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}
