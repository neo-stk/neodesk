package kit

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/signedanswer"
)

// The app checks the signature over the bytes it sent and reads, so those are
// signed, also for a client that takes gzip or names an ETag.
func TestSignedAnswer(t *testing.T) {
	long := map[string]string{"text": strings.Repeat("rule ", 1000)}
	plain, _ := httpx.Marshal(long)
	nonce := strings.Repeat("n", 32)
	query := "?nonce=" + base64.RawURLEncoding.EncodeToString([]byte(nonce))
	question := `{"session": "s1","secret":"x", "kind":"terminal"}`
	for _, c := range []struct {
		name, method, query, body string
		status                    int
		signed                    bool
	}{
		{"a read", http.MethodGet, query, "", http.StatusOK, true},
		{"a question", http.MethodPost, query, question, http.StatusOK, true},
		{"a refusal", http.MethodPost, query, question, http.StatusConflict, true},
		{"no nonce", http.MethodGet, "", "", http.StatusOK, false},
		{"a short nonce", http.MethodGet, "?nonce=bm9uY2U", "", http.StatusOK, false},
	} {
		var got signedanswer.Answer
		d := &Deps{SignAnswer: func(a signedanswer.Answer) ([]byte, uint64) {
			got = a
			return []byte("signature"), 1800000000000
		}}
		handler := middleware.Bodies(middleware.BodyOptions{})(middleware.MarkAPICompression(nil)(d.SignedAnswer("some-rule")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			JSON(w, r, c.status, long)
		}))))
		r := httptest.NewRequest(c.method, "/api/nd/some-rule"+c.query, strings.NewReader(c.body))
		r.Header.Set("Accept-Encoding", "gzip")
		if c.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if c.signed {
			r.Header.Set("If-None-Match", httpx.ETag(plain))
		}
		r = r.WithContext(context.WithValue(r.Context(), deviceKey{}, &authn.DeviceAuth{DeviceID: "123456789"}))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if signed := w.Header().Get(SignatureHeader) != ""; w.Code != c.status || signed != c.signed {
			t.Errorf("%s: status %d, signed %v", c.name, w.Code, signed)
		}
		if !c.signed {
			continue
		}
		want := signedanswer.Answer{Kind: "some-rule", DeviceID: "123456789", Nonce: []byte(nonce), Status: c.status, Body: plain}
		if c.body != "" {
			want.Request = []byte(c.body)
		}
		if !reflect.DeepEqual(got, want) || w.Body.String() != string(plain) {
			t.Errorf("%s: signed %+v, sent %.120q", c.name, got, w.Body.String())
		}
		if w.Header().Get(SignatureHeader) != "c2lnbmF0dXJl" || w.Header().Get(SignedAtHeader) != "1800000000000" {
			t.Errorf("%s: headers %v", c.name, w.Header())
		}
	}
}
