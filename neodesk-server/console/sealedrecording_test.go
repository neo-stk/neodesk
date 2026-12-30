package console

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/nacl/secretbox"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	bdcrypto "github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// sealedWorld is a server and an app of one computer that seals its recording
// uploads, written from docs/hybrid-encryption.md.
type sealedWorld struct {
	t      *testing.T
	db     *store.DB
	keys   *bdcrypto.KeyPair
	opts   Options
	s      *Server
	listen http.Handler // the API port

	id, token string
	key       ed25519.PrivateKey
	server    []byte // the server's hybrid key
	response  *hybrid.PrivateKey
	number    uint64
}

func newSealedWorld(t *testing.T, sdb *store.DB) *sealedWorld {
	t.Helper()
	keys, err := bdcrypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := hybrid.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	w := &sealedWorld{t: t, db: sdb, keys: keys, token: "device-token-of-the-computer", key: private, response: response}
	w.id = "9004" + fmt.Sprintf("%05d", binary.LittleEndian.Uint16(public))
	apiSrv := w.api()
	made := newWorld(t, setup{db: sdb, api: apiSrv.InternalHandler(), listener: apiSrv.ListenerHandler(),
		configure: func(c *consoleconfig.Config) { c.APIEnabled, c.ClientAPIProxy = true, true },
		options: func(o *Options) {
			o.Sealed, o.SealsRuleReads, o.SignAnswer = apiSrv.SealedRequests, apiSrv.SealsRuleReads, apiSrv.SignAnswer
			o.TakesRecordingUpload = apiSrv.TakesRecordingUpload
			w.opts = *o
		}})
	w.serve(made.s, apiSrv)
	for q, args := range map[string][]any{
		`INSERT INTO peers (id, pk) VALUES (?, ?)`: {w.id, []byte(public)},
		`INSERT INTO device_tokens (peer_id, token_hash, status, max_uses, use_count, created_by) VALUES (?, ?, 'active', 0, 0, 'system')`: {w.id, authn.HashDeviceToken(w.token)},
	} {
		if _, err := sdb.Exec(context.Background(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	w.fetchKey()
	return w
}

// fetchKey gets the server's key, which is another one after a test's restart:
// its server has no file to keep it with.
func (w *sealedWorld) fetchKey() {
	w.t.Helper()
	rec := w.get(w.listen, "/api/telemetry/key?nonce="+base64.RawURLEncoding.EncodeToString(make([]byte, 32)))
	var key struct {
		Public []byte `json:"kem_public_key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &key); err != nil || len(key.Public) != hybrid.PublicKeySize {
		w.t.Fatalf("the server's key: %d %s", rec.Code, rec.Body)
	}
	w.server = key.Public
}

func (w *sealedWorld) api() *api.Server {
	srv := api.New(config.DefaultConfig(), storetest.GoServer(w.t, w.db), peer.NewMap(), nil, "test")
	srv.SetKeyPair(w.keys)
	return srv
}

func (w *sealedWorld) serve(s *Server, apiSrv *api.Server) {
	apiSrv.SetDeviceChat(s)
	w.s, w.listen = s, apiSrv.ListenerHandler()
}

// restart puts a new server on the same data in the place of the running one.
func (w *sealedWorld) restart() {
	w.t.Helper()
	w.s.Stop()
	apiSrv, opts := w.api(), w.opts
	opts.API, opts.APIListener = apiSrv.InternalHandler(), apiSrv.ListenerHandler()
	opts.Sealed, opts.SealsRuleReads, opts.SignAnswer = apiSrv.SealedRequests, apiSrv.SealsRuleReads, apiSrv.SignAnswer
	opts.TakesRecordingUpload = apiSrv.TakesRecordingUpload
	s, err := New(context.Background(), opts)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(s.Stop)
	w.serve(s, apiSrv)
	w.fetchKey()
}

func (w *sealedWorld) ports() map[string]http.Handler {
	return map[string]http.Handler{"client API port": w.s.ClientAPIHandler(), "API port": w.listen, "console's port": w.s}
}

func (w *sealedWorld) send(port http.Handler, r *http.Request) *httptest.ResponseRecorder {
	r.RemoteAddr = "203.0.113.9:40000"
	r.Header.Set("Authorization", "Bearer "+w.token)
	rec := httptest.NewRecorder()
	port.ServeHTTP(rec, r)
	return rec
}

func (w *sealedWorld) get(port http.Handler, target string) *httptest.ResponseRecorder {
	return w.send(port, httptest.NewRequest("GET", target, nil))
}

// seal is an upload in an envelope under the next number.
func (w *sealedWorld) seal(target string, piece []byte) []byte {
	w.t.Helper()
	return w.sealAs("recording", "POST", target, piece)
}

// sealAs is a call in an envelope of a channel ("" is the app's) under the
// next number.
func (w *sealedWorld) sealAs(channel, method, target string, content []byte) []byte {
	w.t.Helper()
	label := strings.ReplaceAll("neodesk telemetry2 "+channel+" request", "  ", " ")
	w.number++
	kem, secret, err := hybrid.Encapsulate(w.server)
	if err != nil {
		w.t.Fatal(err)
	}
	server, account := sha256.Sum256(w.server), sha256.Sum256([]byte("Bearer "+w.token))
	parts := [][]byte{[]byte(w.id), binary.LittleEndian.AppendUint64(nil, w.number), server[:], []byte(method), []byte(target), account[:], kem, w.response.PublicKey()}
	key, err := secret.Key(label, parts...)
	if err != nil {
		w.t.Fatal(err)
	}
	box := secretbox.Seal(nil, content, new([24]byte), &key)
	body, err := json.Marshal(map[string]any{"neodesk_envelope": map[string]any{
		"version": 2, "device_id": w.id, "sequence": w.number, "channel": channel, "server_key_id": hex.EncodeToString(server[:]),
		"kem_ciphertext": kem, "response_key": w.response.PublicKey(), "ciphertext": box,
		"signature": ed25519.Sign(w.key, hybrid.Frame(label+" signed", append(parts, box)...)),
	}})
	if err != nil {
		w.t.Fatal(err)
	}
	return body
}

// request is the request an envelope goes out in, again with every call.
func (w *sealedWorld) request(target string, envelope []byte) *http.Request {
	r := httptest.NewRequest("POST", target, bytes.NewReader(envelope))
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("X-NeoDesk-Envelope", "1")
	r.Header.Set("X-NeoDesk-Device", w.id)
	// The listener keeps the header, a test's request has none
	r.Header.Set("Content-Length", strconv.Itoa(len(envelope)))
	return r
}

// upload seals a piece and wants a sealed answer with the status.
func (w *sealedWorld) upload(port http.Handler, target string, piece []byte, status int) {
	w.t.Helper()
	rec := w.send(port, w.request(target, w.seal(target, piece)))
	if rec.Code != status || rec.Header().Get("X-NeoDesk-Envelope") != "1" || !strings.HasPrefix(rec.Body.String(), `{"neodesk_envelope":`) {
		w.t.Fatalf("%s: %d %.200s, want a sealed %d", target, rec.Code, rec.Body, status)
	}
}

// later wants the unsealed answer that means "again, after a while".
func (w *sealedWorld) later(what string, rec *httptest.ResponseRecorder, status int) {
	w.t.Helper()
	var body struct{ Error, Code string }
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != status || body.Code != "recording_busy" || body.Error == "" || rec.Header().Get("Retry-After") == "" {
		w.t.Errorf("%s: %d %s, Retry-After %q", what, rec.Code, rec.Body, rec.Header().Get("Retry-After"))
	}
}

// TestSealedRecordingArrivesWhole: an app learns from the recording rule that
// the server takes its recordings in envelopes, and one arrives whole on every
// port, with answers that get lost and a restart of the server in between.
func TestSealedRecordingArrivesWhole(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newSealedWorld(t, sdb)
		for _, name := range []string{"client API port", "API port", "console's port"} {
			var rule struct {
				Takes bool  `json:"takes_sealed_recordings"`
				Most  int64 `json:"sealed_piece_max_bytes"`
			}
			answer := w.get(w.ports()[name], "/api/nd/recording-rule")
			if _ = json.Unmarshal(answer.Body.Bytes(), &rule); !rule.Takes || rule.Most != 4_000_000 {
				t.Errorf("%s, the recording rule: %d %s", name, answer.Code, answer.Body)
			}

			file := "outgoing_" + w.id + "_2026122609000000" + fmt.Sprint(len(name)) + "_display0_vp9.webm"
			call := func(kind string, offset, length int) string {
				return fmt.Sprintf("/api/record?type=%s&file=%s&offset=%d&length=%d", kind, file, offset, length)
			}
			first, second, third := bytes.Repeat([]byte("\x1a\x45\xdf\xa3"), 1000), bytes.Repeat([]byte{0, 0xff}, 50_000), []byte("the end")
			head := append([]byte("HEAD"), first[4:100]...)

			// Every call twice, as after an answer that got lost
			for range 2 {
				w.upload(w.ports()[name], call("new", 0, 0), nil, http.StatusOK)
			}
			for range 2 {
				w.upload(w.ports()[name], call("part", 0, len(first)), first, http.StatusOK)
			}
			for range 2 {
				w.upload(w.ports()[name], call("part", len(first), len(second)), second, http.StatusOK)
				w.restart()
			}
			w.upload(w.ports()[name], call("part", len(first)+len(second), len(third)), third, http.StatusOK)
			w.upload(w.ports()[name], call("part", 3, len(third)), third, http.StatusConflict)
			// A sign of life, and one from another place than the end
			w.upload(w.ports()[name], call("part", len(first)+len(second)+len(third), 0), nil, http.StatusOK)
			w.upload(w.ports()[name], call("part", 3, 0), nil, http.StatusConflict)
			for range 2 {
				w.upload(w.ports()[name], call("tail", 0, len(head)), head, http.StatusOK)
			}

			service := w.s.deps.Recordings
			rec, err := service.ByClientFile(context.Background(), w.id, file)
			if err != nil || rec.State != recordings.StateFinished {
				t.Fatalf("%s, the recording: %+v %v", name, rec, err)
			}
			src, err := service.Open(context.Background(), rec)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(src)
			want := append(append(append([]byte{}, first...), second...), third...)
			copy(want, head)
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s: %d bytes came back, want the %d sent, %v", name, len(got), len(want), err)
			}
			var rows int
			if err := sdb.QueryRow(context.Background(), `SELECT COUNT(*) FROM recording_recordings WHERE client_file = ?`, file).Scan(&rows); err != nil || rows != 1 {
				t.Errorf("%s: %d recordings of one file, %v", name, rows, err)
			}
		}
	})
}

// TestAComputerThatSealsIsAskedForIt: after its first sealed upload only
// sealed ones add to a computer's recordings, on every port, and the activity log
// says once that others were refused.
func TestAComputerThatSealsIsAskedForIt(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newSealedWorld(t, sdb)
		plain := func(port http.Handler, target string, piece []byte) *httptest.ResponseRecorder {
			return w.send(port, httptest.NewRequest("POST", target, bytes.NewReader(piece)))
		}
		if rec := plain(w.listen, "/api/record?type=new&file=before.webm", nil); rec.Code != http.StatusOK {
			t.Fatalf("a computer that hasn't sealed yet: %d %s", rec.Code, rec.Body)
		}
		const file = "/api/record?file=a.webm&type="
		first := []byte("webmfirst")
		w.upload(w.s, file+"new", nil, http.StatusOK)
		w.upload(w.s, file+"part&offset=0&length=9", first, http.StatusOK)
		for name, port := range w.ports() {
			for target, piece := range map[string]string{
				file + "part&offset=9&length=4": "more", file + "tail&offset=0&length=4": "WEBM", file + "remove": "",
				"/api/record?type=new&file=b.webm": "", "/api/record?type=unrecorded": "", "/api/record?type=refused": "",
			} {
				if rec := plain(port, target, []byte(piece)); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"recording_not_sealed"`) {
					t.Errorf("%s, %s: %d %s", name, target, rec.Code, rec.Body)
				}
			}
		}
		w.upload(w.s, file+"part&offset=9&length=4", []byte("next"), http.StatusOK)
		var rows, entries int
		if err := sdb.QueryRow(context.Background(), `SELECT COUNT(*) FROM recording_recordings WHERE device_id = ?`, w.id).Scan(&rows); err != nil || rows != 2 {
			t.Errorf("%d recordings, want 2, %v", rows, err)
		}
		if err := sdb.QueryRow(context.Background(), `SELECT COUNT(*) FROM audit_log WHERE action = 'recording_unavailable' AND details LIKE '%recording_not_sealed%'`).Scan(&entries); err != nil || entries != 1 {
			t.Errorf("%d entries in the activity log, want 1, %v", entries, err)
		}
	})
}

// unread fails the test when a body is read.
type unread struct{ t *testing.T }

func (u unread) Read([]byte) (int, error) {
	u.t.Error("the body was read")
	return 0, errors.New("not to be read")
}

// TestSealedUploadWaitsOrComesAgain: a sealed upload the server has no room or
// no turn for is told to come again, and the same envelope goes through then.
// Without a live device token nothing of it is read.
func TestSealedUploadWaitsOrComesAgain(t *testing.T) {
	w := newSealedWorld(t, storetest.Migrated(t))
	limited := w.s.deps.Limits
	limited.Uploads.Wait, limited.Openings.Wait = 20*time.Millisecond, 20*time.Millisecond
	const target = "/api/record?type=new&file=a.webm"
	for name, port := range w.ports() {
		envelope := w.seal(target, nil)
		turn, ok := limited.Openings.Turn(context.Background(), "198.51.100.1", w.id)
		if !ok {
			t.Fatal("no turn")
		}
		w.later(name+", no turn", w.send(port, w.request(target, envelope)), http.StatusServiceUnavailable)
		turn()

		full := httptest.NewRequest("POST", target, nil)
		full.ContentLength = 32_000_000
		_, done, ok := limited.Uploads.Hold(full, "198.51.100.1", w.id, full.ContentLength)
		if !ok {
			t.Fatal("no room")
		}
		waiting := w.request(target, nil)
		waiting.Body, waiting.ContentLength = io.NopCloser(unread{t}), int64(len(envelope))
		w.later(name+", no room", w.send(port, waiting), http.StatusServiceUnavailable)
		done()

		if rec := w.send(port, w.request(target, envelope)); rec.Header().Get("X-NeoDesk-Envelope") != "1" {
			t.Errorf("%s, the same again: %d %s", name, rec.Code, rec.Body)
		}
	}

	token := w.token
	w.token = "no-token-of-this-server"
	for name, port := range w.ports() {
		r := w.request(target, nil)
		r.Body, r.ContentLength = io.NopCloser(unread{t}), 1000
		if rec := w.send(port, r); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s, an unknown token: %d %s", name, rec.Code, rec.Body)
		}
	}
	w.token = token
}

// TestAnOpenedUploadHoldsNoTurn: the turn to open an upload is free again while
// the piece is stored.
func TestAnOpenedUploadHoldsNoTurn(t *testing.T) {
	w := newSealedWorld(t, storetest.Migrated(t))
	limited := w.s.deps.Limits
	limited.Openings.Wait = 20 * time.Millisecond
	stored := false
	port := w.s.begin(w.s.sealedUpload(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		stored = true
		if turn, ok := limited.Openings.Turn(r.Context(), "203.0.113.9", w.id); !ok {
			t.Error("the next piece of the computer gets no turn")
		} else {
			turn()
		}
	})))
	const target = "/api/record?type=part&file=a.webm&offset=0&length=5"
	if rec := w.send(port, w.request(target, w.seal(target, []byte("piece")))); !stored {
		t.Errorf("the piece didn't arrive: %d %s", rec.Code, rec.Body)
	}
}

// TestSealedUploadsHaveTheRecordingsLimit: sealed uploads count against the
// computer's limit for recordings, and not against the one of its address.
func TestSealedUploadsHaveTheRecordingsLimit(t *testing.T) {
	// What a port takes a minute of an address without a live token
	for name, others := range map[string]int{"client API port": 60, "API port": 600, "console's port": 600} {
		t.Run(name, func(t *testing.T) {
			w := newSealedWorld(t, storetest.Migrated(t))
			send := func(token string, n int) (in int, last *httptest.ResponseRecorder) {
				w.token = token
				for range n {
					if last = w.send(w.ports()[name], w.request("/api/record?type=part", []byte("no envelope"))); last.Code != http.StatusTooManyRequests {
						in++
					}
				}
				return in, last
			}
			live := w.token
			in, last := send(live, 250)
			if in != 240 {
				t.Errorf("%d of 250 let in, want 240", in)
			}
			w.later("the last", last, http.StatusTooManyRequests)
			if rec := w.get(w.ports()[name], "/api/nd/recording-rule"); rec.Code != http.StatusOK {
				t.Errorf("another call of the computer: %d %s", rec.Code, rec.Body)
			}
			// The computer's uploads have used up nothing of that
			if in, _ = send("", 700); in != others {
				t.Errorf("without a token: %d of 700 let in, want %d", in, others)
			}
		})
	}
}
