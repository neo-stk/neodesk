package kit

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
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

// A rule read carries the "seals_rule_reads" word inside what the signature
// covers, so the app can't be talked out of sealing these calls. It goes
// only into a JSON object and only for a rule-read kind
// (neodeskapp/neodesk#1297).
func TestSignedAnswerCarriesSealsRuleReads(t *testing.T) {
	nonce := strings.Repeat("n", 32)
	query := "?nonce=" + base64.RawURLEncoding.EncodeToString([]byte(nonce))
	run := func(kind string, seals bool, write func(w http.ResponseWriter, r *http.Request)) signedanswer.Answer {
		var got signedanswer.Answer
		d := &Deps{
			SignAnswer:     func(a signedanswer.Answer) ([]byte, uint64) { got = a; return []byte("signature"), 1 },
			SealsRuleReads: func() bool { return seals },
		}
		handler := middleware.Bodies(middleware.BodyOptions{})(d.SignedAnswer(kind)(http.HandlerFunc(write)))
		r := httptest.NewRequest(http.MethodGet, "/api/nd/"+kind+query, nil)
		r = r.WithContext(context.WithValue(r.Context(), deviceKey{}, &authn.DeviceAuth{DeviceID: "123456789"}))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		// The bytes the app reads are the bytes that were signed.
		if w.Body.String() != string(got.Body) {
			t.Fatalf("%s: sent %q, signed %q", kind, w.Body.String(), got.Body)
		}
		return got
	}

	object := func(w http.ResponseWriter, r *http.Request) { JSON(w, r, http.StatusOK, map[string]any{"policy": nil}) }
	if got := run("resource-policy", true, object); !strings.Contains(string(got.Body), `"seals_rule_reads":true`) {
		t.Errorf("a rule read's signed body lacks the word: %s", got.Body)
	}
	// Only when the server seals, only for a rule-read kind, and only into a
	// JSON object.
	if got := run("resource-policy", false, object); strings.Contains(string(got.Body), "seals_rule_reads") {
		t.Errorf("a server that can't seal still carried the word: %s", got.Body)
	}
	for _, kind := range []string{"some-rule", "attestation-challenge"} {
		if got := run(kind, true, object); got.Kind != kind || strings.Contains(string(got.Body), "seals_rule_reads") {
			t.Errorf("%s isn't a rule read, but was signed as %s with %s", kind, got.Kind, got.Body)
		}
	}
	array := func(w http.ResponseWriter, r *http.Request) { JSON(w, r, http.StatusOK, []int{1, 2}) }
	if got := run("recording-rule", true, array); strings.Contains(string(got.Body), "seals_rule_reads") {
		t.Errorf("a non-object body was changed: %s", got.Body)
	}
}

// Over a real connection the whole, longer body arrives — Content-Length and
// the ETag are set anew for it — and it is the body that was signed. This
// fails on a version that lengthens the body after httpx set Content-Length
// from the shorter one.
func TestSignedAnswerSealsRuleReadsOverTheWire(t *testing.T) {
	nonce := strings.Repeat("n", 32)
	query := "?nonce=" + base64.RawURLEncoding.EncodeToString([]byte(nonce))
	for _, kind := range []string{"resource-policy", "device-policy", "recording-rule"} {
		var signed []byte
		d := &Deps{
			SignAnswer: func(a signedanswer.Answer) ([]byte, uint64) {
				signed = append([]byte(nil), a.Body...)
				return []byte("sig"), 1
			},
			SealsRuleReads: func() bool { return true },
		}
		inner := d.SignedAnswer(kind)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			JSON(w, r, http.StatusOK, map[string]any{"policy": nil})
		}))
		withDevice := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inner.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), deviceKey{}, &authn.DeviceAuth{DeviceID: "123456789"})))
		})
		srv := httptest.NewServer(middleware.Bodies(middleware.BodyOptions{})(withDevice))
		resp, err := http.Get(srv.URL + "/api/nd/" + kind + query)
		if err != nil {
			srv.Close()
			t.Fatalf("%s: %v", kind, err)
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		srv.Close()
		if !bytes.Equal(got, signed) {
			t.Errorf("%s: the body over the wire %q is not the signed body %q", kind, got, signed)
		}
		if !strings.Contains(string(got), `"seals_rule_reads":true`) {
			t.Errorf("%s: the body over the wire lacks the word: %q", kind, got)
		}
	}
}
