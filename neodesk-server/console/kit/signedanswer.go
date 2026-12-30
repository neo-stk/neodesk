package kit

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/signedanswer"
)

// The headers of a signed answer (docs/signed-answers.md).
const (
	SignatureHeader = "X-NeoDesk-Signature"
	SignedAtHeader  = "X-NeoDesk-Signed-At"
)

// SignedAnswer signs a route's answers to a device with the server's key when
// the request has a nonce (?nonce=, 32 bytes in base64url): the app then knows
// that its server gave this answer, to this question of this device. kind is
// the answer's name in the signature. It goes behind RequireDeviceToken. A
// request without a nonce is one of an app from before signatures and gets the
// answer as it is.
func (d *Deps) SignedAnswer(kind string) Middleware {
	return d.SignedAnswerTo(kind, func(r *http.Request) string {
		if device := Device(r); device != nil {
			return device.DeviceID
		}
		return ""
	})
}

// SignedAnswerTo is SignedAnswer for a route with another proof than the
// device token: deviceOf is the device the guard in front let through, "" for
// none.
func (d *Deps) SignedAnswerTo(kind string, deviceOf func(r *http.Request) string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nonce, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("nonce"))
			device := deviceOf(r)
			if d.SignAnswer == nil || device == "" || err != nil || len(nonce) != 32 || r.Method == http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			var request []byte
			if middleware.BodyParsed(r) {
				request = middleware.BodyValue(r).Raw()
			}
			// The signature covers the body as the app reads it
			plain := r.Clone(r.Context())
			plain.Header.Del("Accept-Encoding")
			plain.Header.Del("If-None-Match")
			answer := &heldAnswer{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(answer, plain)
			// The server takes the service channel for the rule reads, so it
			// says so inside what the signature covers, not only in the
			// strippable hint of GET /api/telemetry/key: the app learns the
			// capability here at the latest and then won't be talked out of
			// sealing these calls (docs/hybrid-encryption.md, "The service
			// channel"). An older app ignores the extra field.
			body := answer.body.Bytes()
			if sealsRuleReadsKind(kind) && d.SealsRuleReads != nil && d.SealsRuleReads() {
				if sealed, ok := withSealsRuleReads(body); ok {
					body = sealed
					// The handler set Content-Length and the ETag from the
					// shorter body (httpx.WriteJSONBytes); set them anew, or Go
					// refuses the longer Write and sends nothing.
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
					w.Header().Set("ETag", httpx.ETag(body))
				}
			}
			signature, at := d.SignAnswer(signedanswer.Answer{
				Kind: kind, DeviceID: device, Nonce: nonce, Request: request, Status: answer.status, Body: body,
			})
			if signature != nil {
				w.Header().Set(SignatureHeader, base64.StdEncoding.EncodeToString(signature))
				w.Header().Set(SignedAtHeader, strconv.FormatUint(at, 10))
			}
			w.WriteHeader(answer.status)
			_, _ = w.Write(body)
		})
	}
}

// sealsRuleReadsKind reports whether a signed answer of this kind carries the
// signed "seals_rule_reads" word: the rule reads a device's background
// service may seal on its own channel (api.serviceSealedCalls). The Data
// protection rules are a list, which has no place for the word; the app has
// it from the other reads.
func sealsRuleReadsKind(kind string) bool {
	switch kind {
	case "resource-policy", "device-policy", "recording-rule", "dlp-policies":
		return true
	}
	return false
}

// withSealsRuleReads adds "seals_rule_reads": true to a JSON-object answer
// body, so the signature that covers the body covers the word too. It
// reports false, and the body is left as it is, when the body is not a JSON
// object or already has the field; the app then learns the capability from
// another signed read.
func withSealsRuleReads(body []byte) ([]byte, bool) {
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil || object == nil {
		return nil, false
	}
	if _, has := object["seals_rule_reads"]; has {
		return nil, false
	}
	object["seals_rule_reads"] = json.RawMessage("true")
	out, err := json.Marshal(object)
	if err != nil {
		return nil, false
	}
	return out, true
}

// heldAnswer keeps an answer's status and body back until it is signed.
type heldAnswer struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (a *heldAnswer) WriteHeader(status int)         { a.status = status }
func (a *heldAnswer) Write(data []byte) (int, error) { return a.body.Write(data) }
