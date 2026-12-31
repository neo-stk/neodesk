package console

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/nacl/secretbox"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
)

// openAnswer is the status and body in the server's sealed answer.
func (w *sealedWorld) openAnswer(rec *httptest.ResponseRecorder) (int, string) {
	w.t.Helper()
	var answer struct {
		Envelope struct {
			Sequence   uint64 `json:"sequence"`
			KEM        []byte `json:"kem_ciphertext"`
			Ciphertext []byte `json:"ciphertext"`
			Signature  []byte `json:"signature"`
		} `json:"neodesk_envelope"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Header().Get("X-NeoDesk-Envelope") != "1" {
		w.t.Fatalf("no sealed answer: %d %s", rec.Code, rec.Body)
	}
	e, server := answer.Envelope, sha256.Sum256(w.server)
	parts := [][]byte{[]byte(w.id), binary.LittleEndian.AppendUint64(nil, e.Sequence), server[:], e.KEM, w.response.PublicKey()}
	if !ed25519.Verify(w.keys.PublicKey, hybrid.Frame("neodesk telemetry2 answer signed", append(parts, e.Ciphertext)...), e.Signature) {
		w.t.Fatalf("not the server's answer: %d %s", rec.Code, rec.Body)
	}
	secret, err := w.response.Decapsulate(e.KEM)
	if err != nil {
		w.t.Fatal(err)
	}
	key, err := secret.Key("neodesk telemetry2 answer", parts...)
	if err != nil {
		w.t.Fatal(err)
	}
	plain, ok := secretbox.Open(nil, e.Ciphertext, new([24]byte), &key)
	var inner struct {
		Status int    `json:"status_code"`
		Body   []byte `json:"body"`
	}
	if !ok || json.Unmarshal(plain, &inner) != nil {
		w.t.Fatalf("the answer does not open: %q", plain)
	}
	return inner.Status, string(inner.Body)
}

// TestDataProtectionRulesAreSignedAndSealed: the Data protection rules go to a
// computer as its resource rules do (#1464), on every port the apps use:
// signed with the server's key when the read has a nonce, and sealed on the
// app's channel and on the background service's. The report on them and the
// events go sealed on both, like the resource rules' report.
func TestDataProtectionRulesAreSignedAndSealed(t *testing.T) {
	w := newSealedWorld(t, storetest.Migrated(t))
	if _, err := w.db.Exec(context.Background(), `INSERT INTO dlp_policies (id, name, policy_type, action, scope, rules) VALUES (1, 'Büro', 'file', 'block', ?, '[{"type":"exe"}]')`, w.id); err != nil {
		t.Fatal(err)
	}
	const dlp = `[{"id":1,"name":"Büro","policy_type":"file","action":"block","scope":"<id>","show_file_names":false,"rules":[{"type":"exe"}]}]`
	nonce := bytes.Repeat([]byte{7}, 32)
	query := "?nonce=" + base64.RawURLEncoding.EncodeToString(nonce)
	le := func(n uint64) []byte { return binary.LittleEndian.AppendUint64(nil, n) }
	for name, port := range w.ports() {
		for _, read := range []struct{ kind, body string }{
			{"resource-policy", `"seals_rule_reads":true`},
			{"dlp-policies", strings.ReplaceAll(dlp, "<id>", w.id)},
		} {
			target := "/api/nd/" + read.kind + query
			rec := w.get(port, target)
			signature, _ := base64.StdEncoding.DecodeString(rec.Header().Get("X-NeoDesk-Signature"))
			at, _ := strconv.ParseUint(rec.Header().Get("X-NeoDesk-Signed-At"), 10, 64)
			frame := hybrid.Frame("neodesk answer "+read.kind, w.keys.PublicKey, []byte(w.id), nonce, le(at), nil, le(200), rec.Body.Bytes())
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), read.body) || !ed25519.Verify(w.keys.PublicKey, frame, signature) {
				t.Errorf("%s, %s: %d %s, not signed as %s", name, target, rec.Code, rec.Body, read.kind)
			}
			for _, channel := range []string{"", "service"} {
				r := w.request(target, w.sealAs(channel, "GET", target, []byte("{}")))
				r.Method = "GET"
				if status, body := w.openAnswer(w.send(port, r)); status != 200 || !strings.Contains(body, read.body) {
					t.Errorf("%s, %s on channel %q: %d %s", name, target, channel, status, body)
				}
			}
		}
		for _, channel := range []string{"", "service"} {
			for _, c := range []struct {
				target, body string
				status       int
				answer       string
			}{
				{"/api/nd/dlp-events", `{"event_source":"file","policy_id":1}`, 201, `{"ok":true,"id":`},
				{"/api/nd/dlp-policies/report", `{"types":[{"policy_type":"file","supported":true,"reason":""}]}`, 200, `{"device_id":"` + w.id + `","success":true}`},
			} {
				r := w.request(c.target, w.sealAs(channel, "POST", c.target, []byte(c.body)))
				r.Header.Set("Content-Type", "application/json")
				if status, body := w.openAnswer(w.send(port, r)); status != c.status || !strings.HasPrefix(body, c.answer) {
					t.Errorf("%s, %s on channel %q: %d %s", name, c.target, channel, status, body)
				}
			}
		}
	}
	var stored int
	if err := w.db.QueryRow(context.Background(), `SELECT COUNT(*) FROM dlp_events WHERE device_id = ?`, w.id).Scan(&stored); err != nil || stored != 6 {
		t.Errorf("%d events stored (%v), want 6", stored, err)
	}
}
