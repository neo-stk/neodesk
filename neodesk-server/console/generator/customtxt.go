package generator

import (
	"crypto/ed25519"
	"encoding/base64"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
)

// NeoDesk Companion reads its server settings from custom.txt: the JSON
// below with sorted keys, signed with Ed25519 and written as
// base64(signature || message), the format of neodesk-client's
// sign_custom_client_config.py. The client checks the signature with the
// public key compiled into it, so these bytes are a contract.

// CustomTxtOptions are the settings that go into custom.txt.
type CustomTxtOptions struct {
	AppName any
	Host    any
	Relay   any
	API     any
	Key     any
	// DisableSettings hides the app's settings.
	DisableSettings bool
	// RelayPort gives the port of a relay address without one
	// (serverinfo DefaultRelayPort). Nil means 21117.
	RelayPort func() string
	// Extras are more top-level keys with text values (an embedded
	// build's companion-version and companion-bundle, updates.go).
	Extras [][2]string
}

// The app's name when a profile gives none, and the one it had before
// the rename. A profile saved then may hold the old default; it builds
// under the new one, as the app on the computer moves its settings from
// the old name to the new one.
const (
	DefaultAppName    = "NeoDesk Companion"
	OldDefaultAppName = "NeoDesk Support Agent"
)

// companionAppName is the app-name of custom.txt for the name given: the
// name trimmed, or NeoDesk Companion without one or for the old default
// name. The app takes it as its name.
func companionAppName(name any) string {
	if truthy(name) {
		if text := httpx.TrimJS(goapi.String(name)); text != "" && text != OldDefaultAppName {
			return text
		}
	}
	return DefaultAppName
}

// BuildCompanionCustomTxt builds the JSON of custom.txt
// (customTxtBuilder.buildSupportCustomTxt).
func BuildCompanionCustomTxt(o CustomTxtOptions) *goapi.Object {
	text := func(v any) string {
		if !truthy(v) {
			return ""
		}
		return httpx.TrimJS(goapi.String(v))
	}
	disable := "N"
	if o.DisableSettings {
		disable = "Y"
	}
	config := goapi.NewObject(
		"app-name", companionAppName(o.AppName),
		"conn-type", "incoming",
		"disable-settings", disable,
		"override-settings", goapi.NewObject(
			"custom-rendezvous-server", text(o.Host),
			"relay-server", serverinfo.RelayEndpoint(text(goapi.Or(o.Relay, o.Host)), "", relayPortOr(o.RelayPort)),
			"api-server", text(o.API),
			"key", text(o.Key),
			"hide-server-settings", "Y",
			"hide-help-cards", "Y",
		),
	)
	for _, extra := range o.Extras {
		config.Set(extra[0], extra[1])
	}
	return config
}

// StableJSONBytes is the message that is signed: the JSON with its keys
// sorted at every level, without white space, as UTF-8.
func StableJSONBytes(v any) []byte {
	return []byte(jsjson.WellFormed(stableStringify(v)))
}

// Signed is a custom.txt and whether it carries a signature.
type Signed struct {
	Content string
	Signed  bool
}

// SignCustomTxt signs message with the 32-byte seed given in base64
// (read the way Node reads base64). Without a seed, or with one that does
// not decode to 32 bytes, the content is the message itself, unsigned.
func SignCustomTxt(message []byte, seedBase64 string) Signed {
	seedText := httpx.TrimJS(seedBase64)
	if seedText == "" {
		return Signed{Content: string(message)}
	}
	seed := nodeBase64Decode(seedText)
	if len(seed) != ed25519.SeedSize {
		return Signed{Content: string(message)}
	}
	key := ed25519.NewKeyFromSeed(seed)
	signature := ed25519.Sign(key, message)
	signed := make([]byte, 0, len(signature)+len(message))
	signed = append(append(signed, signature...), message...)
	return Signed{Content: base64.StdEncoding.EncodeToString(signed), Signed: true}
}

// The errors of the signing step. Their texts are the codes the old
// service threw; a build that fails with one records it.
const (
	ErrSigningSeedRequired = codeError("custom_client_signing_seed_required")
	ErrSigningSeedInvalid  = codeError("custom_client_signing_seed_invalid")
	ErrSigningFailed       = codeError("custom_client_signing_failed")
)

// codeError is an error whose text is its code.
type codeError string

func (e codeError) Error() string { return string(e) }

// requireSigningSeed checks that a seed is given and decodes to 32 bytes.
func requireSigningSeed(seedBase64 string) (string, error) {
	seedText := httpx.TrimJS(seedBase64)
	if seedText == "" {
		return "", ErrSigningSeedRequired
	}
	if len(nodeBase64Decode(seedText)) != ed25519.SeedSize {
		return "", ErrSigningSeedInvalid
	}
	return seedText, nil
}

// BuildAndSignCompanionCustomTxt builds custom.txt and signs it; a Support
// build without a valid seed is refused
// (customTxtBuilder.buildAndSignSupportCustomTxt).
func BuildAndSignCompanionCustomTxt(o CustomTxtOptions, seedBase64 string) (Signed, *goapi.Object, error) {
	json := BuildCompanionCustomTxt(o)
	seed, err := requireSigningSeed(seedBase64)
	if err != nil {
		return Signed{}, nil, err
	}
	result := SignCustomTxt(StableJSONBytes(json), seed)
	if !result.Signed {
		return Signed{}, nil, ErrSigningFailed
	}
	return result, json, nil
}

// nodeBase64Decode decodes base64 the way Buffer.from(text, 'base64')
// does: both alphabets (+/ and -_), characters outside them skipped,
// decoding ends at the first "=", and a last group of one character is
// dropped.
func nodeBase64Decode(s string) []byte {
	var out []byte
	var acc uint32
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		var v byte
		switch {
		case c >= 'A' && c <= 'Z':
			v = c - 'A'
		case c >= 'a' && c <= 'z':
			v = c - 'a' + 26
		case c >= '0' && c <= '9':
			v = c - '0' + 52
		case c == '+' || c == '-':
			v = 62
		case c == '/' || c == '_':
			v = 63
		case c == '=':
			i = len(s)
			continue
		default:
			continue
		}
		acc = acc<<6 | uint32(v)
		n++
		if n == 4 {
			out = append(out, byte(acc>>16), byte(acc>>8), byte(acc))
			acc, n = 0, 0
		}
	}
	switch n {
	case 2:
		out = append(out, byte(acc>>4))
	case 3:
		out = append(out, byte(acc>>10), byte(acc>>2))
	}
	return out
}

// relayPortOr is the default relay port of a relay address, 21117 when no
// function gives one.
func relayPortOr(port func() string) func() string {
	if port != nil {
		return port
	}
	return func() string { return "21117" }
}
