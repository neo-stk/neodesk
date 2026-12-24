package kit

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"strconv"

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
			signature, at := d.SignAnswer(signedanswer.Answer{
				Kind: kind, DeviceID: device, Nonce: nonce, Request: request, Status: answer.status, Body: answer.body.Bytes(),
			})
			if signature != nil {
				w.Header().Set(SignatureHeader, base64.StdEncoding.EncodeToString(signature))
				w.Header().Set(SignedAtHeader, strconv.FormatUint(at, 10))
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
