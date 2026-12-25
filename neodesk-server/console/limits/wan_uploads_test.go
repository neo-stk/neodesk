package limits

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func recordingPart(address string, size int64, body io.Reader) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/record?type=part", body)
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("Authorization", "Bearer tok-device")
	r.ContentLength = size
	r.RemoteAddr = address + ":40000"
	return r
}

// The device token of a recording upload is checked before its body is read.
func TestRecordingUploadNeedsItsTokenFirst(t *testing.T) {
	reached := false
	h := wanHandler(WANOptions{UploadToken: func(w http.ResponseWriter, _ *http.Request) (string, bool) {
		w.WriteHeader(http.StatusUnauthorized)
		return "", false
	}}, func(http.ResponseWriter, *http.Request) { reached = true })
	body := &countingReader{Reader: strings.NewReader("part")}
	rec := hit(h, recordingPart("203.0.113.5", 4, body))
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("Connection") != "close" || body.n != 0 || reached {
		t.Errorf("%d, Connection %q, %d bytes read, handler reached %v", rec.Code, rec.Header().Get("Connection"), body.n, reached)
	}
}

// The recording uploads in memory at once are bounded, per device, per
// address and in total; one more waits for room, and gets 503 without being read when there
// is none.
func TestRecordingUploadsAreBounded(t *testing.T) {
	inside, leave := make(chan struct{}), make(chan struct{})
	room := NewUploads()
	room.Wait = 20 * time.Millisecond
	// The token is the device's name here
	names := func(_ http.ResponseWriter, r *http.Request) (string, bool) {
		return r.Header.Get("Authorization"), true
	}
	h := wanHandler(WANOptions{Uploads: room, UploadToken: names}, func(_ http.ResponseWriter, r *http.Request) {
		if r.ContentLength == 1 {
			return // one that should have been refused
		}
		inside <- struct{}{}
		<-leave
	})
	part := func(address, device string, size int64, body io.Reader) *http.Request {
		r := recordingPart(address, size, body)
		r.Header.Set("Authorization", "Bearer "+device)
		return r
	}
	var running []chan int
	hold := func(address, device string, size int64) {
		code := make(chan int, 1)
		go func() { code <- hit(h, part(address, device, size, strings.NewReader("part"))).Code }()
		running = append(running, code)
		<-inside
	}
	refused := func(what, address, device string, size int64) {
		t.Helper()
		body := &countingReader{Reader: strings.NewReader("part")}
		if rec := hit(h, part(address, device, size, body)); rec.Code != http.StatusServiceUnavailable || body.n != 0 {
			t.Errorf("%s: %d after %d bytes, want 503 unread", what, rec.Code, body.n)
		}
	}
	// A body of unknown length counts as the largest
	hold("203.0.113.6", "a", -1)
	hold("[2001:db8:1:2::1]", "a", wanRecordUploadLimit)
	refused("one more of the device, from another address", "203.0.113.9", "a", 1)
	hold("203.0.113.6", "b", wanRecordUploadLimit)
	hold("203.0.113.6", "b", wanRecordUploadLimit)
	hold("203.0.113.6", "c", wanRecordUploadLimit)
	refused("one more from the address", "203.0.113.6", "d", 1)
	hold("203.0.113.7", "e", wanRecordUploadLimit)
	hold("203.0.113.7", "e", wanRecordUploadLimit)
	hold("203.0.113.7", "f", wanRecordUploadLimit)
	refused("one more in total", "203.0.113.8", "g", 1)
	close(leave)
	for _, code := range running {
		if got := <-code; got != http.StatusOK {
			t.Errorf("an upload within the bounds: %d", got)
		}
	}

	// One that waits goes on when another ends
	u := NewUploads()
	u.Wait = time.Minute
	first, _ := u.take(t.Context(), "a", "", wanUploadsPerAddress)
	waited := make(chan bool)
	go func() {
		done, ok := u.take(t.Context(), "a", "", 1)
		if ok {
			done()
		}
		waited <- ok
	}()
	first()
	if !<-waited || u.total != 0 || len(u.by) != 0 {
		t.Errorf("after both ended: %d bytes held, %v", u.total, u.by)
	}
}
