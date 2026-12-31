//go:build contract

package contract_test

import (
	"encoding/base64"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/contract"
)

// The toolkit: text tools that answer from the request alone, and network
// tools, one case each. The network tools are sent only what stays on the
// instance: a certificate check of a closed port of the instance, a magic
// packet to the local broadcast address, the records of a name that is an
// address. The unit tests of console/routes/toolkit hold every option,
// what the tools refuse, and the certificate check of a real server.
func init() {
	post := func(name, path string, body any, roles ...contract.Role) contract.Case {
		return contract.Case{Name: name, Method: "POST", Path: path, Body: body, Roles: roles}
	}
	few := contract.Roles("signed-out", "viewer", "admin")
	jwt := func(parts ...string) string {
		for i, part := range parts {
			parts[i] = base64.RawURLEncoding.EncodeToString([]byte(part))
		}
		return strings.Join(parts, ".")
	}
	const header = `{"alg":"HS256","typ":"JWT"}`

	contract.Group("toolkit",
		// Hash
		post("hash-default", "/api/toolkit/hash", map[string]any{"text": "hello"}),
		contract.Case{Name: "hash-without-csrf-token", Method: "POST", Path: "/api/toolkit/hash", Body: map[string]any{"text": "hello"}, NoCSRF: true, Roles: few},

		// Password: the password itself is random, its shape is not
		post("password-default", "/api/toolkit/password", map[string]any{}),

		// Base64
		post("base64-encode", "/api/toolkit/base64", map[string]any{"text": "hello wörld"}),

		// URL encoding
		post("urlencode-encode", "/api/toolkit/urlencode", map[string]any{"text": "a b&c=d/e?f#g+h~i!j*k'l(m)n-o_p.q ü \U0001F600"}),

		// JWT
		contract.Case{
			Name: "jwt-expired", Method: "POST", Path: "/api/toolkit/jwt-decode",
			Body:     map[string]any{"token": jwt(header, `{"sub":"1234567890","name":"Jo","exp":1000000000,"iat":999999000}`) + ".c2ln"},
			Volatile: []string{"data.expiry.remaining_seconds"},
		},

		// Certificate check
		// Nothing listens on port 1 of the instance, which its own host name
		// reaches. 0.0.0.0 would reach it too and is refused
		post("ssl-closed-port", "/api/toolkit/ssl", map[string]any{"host": "{console_host}", "port": 1}, few...),

		// Wake-on-LAN
		post("wol-send", "/api/toolkit/wol", map[string]any{"mac": "aa:bb:cc:dd:ee:0f"}),

		// DNS records
		// An address is a name like any other to the record lookups, and
		// one that has no records
		post("whois-address", "/api/toolkit/whois", map[string]any{"domain": "10.0.0.1"}, contract.Roles("viewer", "admin")...),
	)
}
