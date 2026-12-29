package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/limits"
)

// recordingApp sends calls in envelopes and keeps what ran of them.
type recordingApp struct {
	*hybridApp
	ran, contentType string
}

const recordingToken = "Bearer t0ken"

// send puts an envelope into a call and answers the status, with ran the
// content that reached the handler, "" for none.
func (a *recordingApp) send(target string, envelope json.RawMessage) *httptest.ResponseRecorder {
	a.t.Helper()
	a.ran = ""
	body, err := json.Marshal(map[string]any{"neodesk_envelope": envelope})
	if err != nil {
		a.t.Fatal(err)
	}
	r := httptest.NewRequest("POST", target, bytes.NewReader(body))
	r.Header.Set(secureHTTPEnvelopeHeader, "1")
	r.Header.Set("X-NeoDesk-Device", a.id)
	r.Header.Set("Authorization", recordingToken)
	r.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.srv.secureEnvelopeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		a.ran, a.contentType = string(b), r.Header.Get("Content-Type")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusServiceUnavailable)
	})).ServeHTTP(rec, r)
	return rec
}

func (a *recordingApp) piece(sequence uint64, target, content string) json.RawMessage {
	return a.sealAs("neodesk telemetry2 recording request", "recording", sequence, "POST", target, recordingToken, content)
}

func newRecordingApp(t *testing.T) *recordingApp {
	srv, id, _, device, _, _ := newConnectionModeFixture(t)
	return &recordingApp{hybridApp: newHybridApp(t, srv, id, device)}
}

const (
	recordingPart = "/api/record?type=part&file=a.webm&offset=0&length=9"
	webmPiece     = "\x1a\x45\xdf\xa3 \x00\xff{\""
)

// A recording upload carries any bytes in its envelope, in format 2 and on the
// recording channel only, and runs as the call it was sealed for.
func TestSealedRecordingUploadCarriesAnyContent(t *testing.T) {
	a := newRecordingApp(t)
	rec := a.send(recordingPart, a.piece(1, recordingPart, webmPiece))
	if a.ran != webmPiece || a.contentType != "application/octet-stream" {
		t.Fatalf("the piece arrived as %q, %s: %d %s", a.ran, a.contentType, rec.Code, rec.Body)
	}
	if got := a.open(rec.Body.Bytes()); got["status_code"] != json.Number("503") || rec.Header().Get("Retry-After") != "30" {
		t.Errorf("the answer: %v, Retry-After %q", got, rec.Header().Get("Retry-After"))
	}

	moved := strings.Replace(recordingPart, "offset=0", "offset=9", 1)
	const other = "/api/nd/something"
	for name, c := range map[string]struct {
		target   string
		envelope json.RawMessage
	}{
		"another offset":               {moved, a.piece(2, recordingPart, webmPiece)},
		"the channel of other calls":   {recordingPart, a.seal(3, "POST", recordingPart, recordingToken, `{}`)},
		"another call on this channel": {other, a.piece(4, other, `{}`)},
		"another call with any bytes":  {other, a.seal(5, "POST", other, recordingToken, webmPiece)},
		"format 1":                     {recordingPart, a.firstFormat(6)},
	} {
		if rec := a.send(c.target, c.envelope); rec.Code != http.StatusUnauthorized || a.ran != "" {
			t.Errorf("%s: %d, ran %q", name, rec.Code, a.ran)
		}
	}
}

// An upload in format 1 is refused for its format, before its signature, which
// says nothing about the file and the offset, is looked at.
func TestSealedRecordingUploadHasFormatTwo(t *testing.T) {
	a := newRecordingApp(t)
	body, err := json.Marshal(map[string]any{"neodesk_envelope": a.firstFormat(1)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.srv.openUpload(a.id, body, sealedCall{method: "POST", path: recordingPart, authorization: recordingToken}); err == nil || !strings.Contains(err.Error(), "a recording upload has format 2") {
		t.Errorf("format 1: %v", err)
	}
}

// firstFormat is a whole envelope of format 1 on the recording channel.
func (a *recordingApp) firstFormat(sequence uint64) json.RawMessage {
	a.t.Helper()
	var e telemetryEnvelope
	if err := json.Unmarshal(sealClientHeartbeat(a.t, a.srv, a.id, a.key, sequence, map[string]any{}, &[32]byte{9}), &e); err != nil {
		a.t.Fatal(err)
	}
	e.Channel = envelopeChannelRecording
	e.Signature = b64(ed25519.Sign(a.key, telemetrySigningMessage(e)))
	raw, err := json.Marshal(e)
	if err != nil {
		a.t.Fatal(err)
	}
	return raw
}

// The numbers of the recording uploads count on their own, so a heartbeat that
// overtakes a large piece doesn't make the server refuse the piece.
func TestSealedRecordingUploadsHaveTheirOwnNumbers(t *testing.T) {
	a := newRecordingApp(t)
	if _, err := a.srv.openTelemetryEnvelope(a.id, a.seal(50, "POST", "/api/heartbeat", "", `{}`), heartbeatCall); err != nil {
		t.Fatal(err)
	}
	if a.send(recordingPart, a.piece(7, recordingPart, webmPiece)); a.ran == "" {
		t.Error("the piece was refused after a heartbeat with a higher number")
	}
	if a.send(recordingPart, a.piece(7, recordingPart, webmPiece)); a.ran != "" {
		t.Error("the same number was taken twice")
	}
	if _, err := a.srv.openTelemetryEnvelope(a.id, a.seal(51, "POST", "/api/heartbeat", "", `{}`), heartbeatCall); err != nil {
		t.Errorf("the next heartbeat: %v", err)
	}
	// A computer that starts over may count from the beginning again
	if err := a.srv.resetSecureDeviceState(a.id); err != nil {
		t.Fatal(err)
	}
	if a.send(recordingPart, a.piece(1, recordingPart, webmPiece)); a.ran == "" {
		t.Error("the first number of a computer that starts over was refused")
	}
}

// A sealed piece has 4 MB at most, which is less than one without an envelope.
func TestSealedRecordingUploadHasAtMostFourMegabytes(t *testing.T) {
	a := newRecordingApp(t)
	most := strings.Repeat("x", limits.SealedPiece)
	if a.send(recordingPart, a.piece(1, recordingPart, most)); len(a.ran) != 4_000_000 {
		t.Errorf("4 MB: %d bytes arrived", len(a.ran))
	}
	if rec := a.send(recordingPart, a.piece(2, recordingPart, most+"x")); a.ran != "" || rec.Code != http.StatusUnauthorized {
		t.Errorf("a byte more: %d, %d bytes arrived", rec.Code, len(a.ran))
	}
	if rec := a.send(recordingPart, a.piece(3, recordingPart, strings.Repeat("x", 4_100_000))); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a request above the limit of its path: %d", rec.Code)
	}
}
