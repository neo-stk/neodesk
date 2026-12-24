package kit

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"strconv"
)

// The headers of a signed answer (docs/signed-answers.md).
const (
	SignatureHeader = "X-NeoDesk-Signature"
	SignedAtHeader  = "X-NeoDesk-Signed-At"
)

// SignedAnswer signs a route's 200 answer to a device with the server's key
// when the request has a nonce (?nonce=, 32 bytes in base64url): the app then
// knows that these rules come from its server, are for this device and answer
// this request. kind is the answer's name in the signature. It goes behind
// RequireDeviceToken. A request without a nonce is one of an app from before
// signatures and gets the answer as it is.
func (d *Deps) SignedAnswer(kind string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nonce, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("nonce"))
			device := Device(r)
			if d.SignAnswer == nil || device == nil || err != nil || len(nonce) != 32 || r.Method != http.MethodGet {
				next.ServeHTTP(w, r)
				return
			}
			// The signature covers the body as the app reads it
			plain := r.Clone(r.Context())
			plain.Header.Del("Accept-Encoding")
			plain.Header.Del("If-None-Match")
			answer := &heldAnswer{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(answer, plain)
			if answer.status == http.StatusOK {
				if signature, at := d.SignAnswer(kind, device.DeviceID, nonce, answer.body.Bytes()); signature != nil {
					w.Header().Set(SignatureHeader, base64.StdEncoding.EncodeToString(signature))
					w.Header().Set(SignedAtHeader, strconv.FormatUint(at, 10))
				}
			}
			w.WriteHeader(answer.status)
			_, _ = w.Write(answer.body.Bytes())
		})
	}
}

// heldAnswer keeps an answer's status and body back until it is signed.
type heldAnswer struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (a *heldAnswer) WriteHeader(status int)         { a.status = status }
func (a *heldAnswer) Write(data []byte) (int, error) { return a.body.Write(data) }
