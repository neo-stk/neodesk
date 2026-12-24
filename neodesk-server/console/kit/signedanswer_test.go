package kit

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

// The app checks the signature over the bytes it reads, so the signed body is
// the one that goes out, also to a client that takes gzip or names an ETag.
func TestSignedAnswer(t *testing.T) {
	long := map[string]string{"text": strings.Repeat("rule ", 1000)}
	plain, _ := httpx.Marshal(long)
	nonce := strings.Repeat("n", 32)
	query := "?nonce=" + base64.RawURLEncoding.EncodeToString([]byte(nonce))
	for _, c := range []struct {
		name, query string
		status      int
		signed      bool
	}{
		{"a nonce", query, http.StatusOK, true},
		{"no nonce", "", http.StatusOK, false},
		{"a short nonce", "?nonce=bm9uY2U", http.StatusOK, false},
		{"a refusal", query, http.StatusForbidden, false},
	} {
		var got []string
		d := &Deps{SignAnswer: func(kind, deviceID string, nonce, body []byte) ([]byte, uint64) {
			got = []string{kind, deviceID, string(nonce), string(body)}
			return []byte("signature"), 1800000000000
		}}
		handler := middleware.MarkAPICompression(nil)(d.SignedAnswer("some-rule")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			JSON(w, r, c.status, long)
		})))
		r := httptest.NewRequest(http.MethodGet, "/api/nd/some-rule"+c.query, nil)
		r.Header.Set("Accept-Encoding", "gzip")
		if c.signed {
			r.Header.Set("If-None-Match", httpx.ETag(plain))
		}
		r = r.WithContext(context.WithValue(r.Context(), deviceKey{}, &authn.DeviceAuth{DeviceID: "123456789"}))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != c.status {
			t.Errorf("%s: status %d", c.name, w.Code)
		}
		if signed := w.Header().Get(SignatureHeader) != ""; signed != c.signed {
			t.Errorf("%s: signed %v", c.name, signed)
		}
		if !c.signed {
			continue
		}
		want := []string{"some-rule", "123456789", nonce, w.Body.String()}
		if strings.Join(got, "|") != strings.Join(want, "|") || w.Body.String() != string(plain) {
			t.Errorf("%s: signed %.120q, sent %.120q", c.name, got, w.Body.String())
		}
		if w.Header().Get(SignatureHeader) != "c2lnbmF0dXJl" || w.Header().Get(SignedAtHeader) != "1800000000000" {
			t.Errorf("%s: headers %v", c.name, w.Header())
		}
	}
}
