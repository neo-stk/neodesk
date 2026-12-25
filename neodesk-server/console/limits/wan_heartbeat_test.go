package limits

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/heartbeatsize"
)

func sealedHeartbeat(size int) string {
	const front, back = `{"id":"900100001","neodesk_envelope":{"ciphertext":"`, `"},"uuid":"dXVpZA=="}`
	return front + strings.Repeat("A", size-len(front)-len(back)) + back
}

func heartbeatFrom(address string, body io.Reader) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/heartbeat", body)
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = address + ":40000"
	return r
}

// Results of scripts travel in the sealed heartbeat, up to 512,000 bytes of
// them; a plain heartbeat keeps the small limit.
func TestSealedHeartbeatMayBeLarge(t *testing.T) {
	var got string
	h := wanHandler(WANOptions{}, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
	})
	for name, c := range map[string]struct {
		body string
		want int
	}{
		"just above the plain limit": {sealedHeartbeat(heartbeatsize.Plain + 1), 200},
		"the largest":                {sealedHeartbeat(heartbeatsize.Sealed), 200},
		"larger":                     {sealedHeartbeat(heartbeatsize.Sealed + 1), 413},
		"plain":                      {`{"id":"900100001","note":"` + strings.Repeat("A", heartbeatsize.Plain) + `"}`, 413},
		"an envelope that is none":   {`{"id":"900100001","neodesk_envelope":"` + strings.Repeat("A", heartbeatsize.Plain) + `"}`, 413},
	} {
		got = ""
		rec := hit(h, heartbeatFrom("203.0.113.5", strings.NewReader(c.body)))
		if rec.Code != c.want {
			t.Errorf("%s: %d, want %d", name, rec.Code, c.want)
		}
		if c.want == 200 && got != c.body {
			t.Errorf("%s: the handler got %d of %d bytes", name, len(got), len(c.body))
		}
	}
}

// Large heartbeats count per device before they are read, and only a few
// are in memory at once.
func TestLargeHeartbeatsAreBounded(t *testing.T) {
	inside, leave := make(chan struct{}), make(chan struct{})
	h := wanHandler(WANOptions{}, func(http.ResponseWriter, *http.Request) {
		inside <- struct{}{}
		<-leave
	})
	send := func(address string) chan int {
		code := make(chan int, 1)
		go func() {
			code <- hit(h, heartbeatFrom(address, strings.NewReader(sealedHeartbeat(20_000)))).Code
		}()
		return code
	}
	var running []chan int
	for range wanLargePerAddress {
		running = append(running, send("203.0.113.6"))
		<-inside
	}
	if code := <-send("203.0.113.6"); code != http.StatusServiceUnavailable {
		t.Errorf("one more from the address: %d, want 503", code)
	}
	running = append(running, send("203.0.113.7"))
	<-inside
	close(leave)
	for _, code := range running {
		if got := <-code; got != http.StatusOK {
			t.Errorf("a heartbeat within the bounds: %d", got)
		}
	}
	// Their places are free again
	again := send("203.0.113.6")
	<-inside
	if code := <-again; code != http.StatusOK {
		t.Errorf("after they ended: %d", code)
	}

	rest := &countingReader{Reader: strings.NewReader(sealedHeartbeat(600_000))}
	for range wanPerDevice {
		go hit(h, heartbeatFrom("203.0.113.8", strings.NewReader(sealedHeartbeat(9000))))
		<-inside
	}
	if rec := hit(h, heartbeatFrom("203.0.113.8", rest)); rec.Code != http.StatusTooManyRequests || rest.n > 3*heartbeatsize.Plain {
		t.Errorf("a device over its budget: %d after %d bytes", rec.Code, rest.n)
	}
}

type countingReader struct {
	io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.n += n
	return n, err
}

// A sealed request may be as large as its content in base64 with the keys of
// format 2 beside it. The sizes are the ones of docs/hybrid-encryption.md.
func TestSealedRequestsHaveRoomForTheirEnvelope(t *testing.T) {
	h := wanHandler(WANOptions{}, nil)
	for _, c := range []struct {
		method, path  string
		plain, sealed int
	}{
		{"POST", "/api/audit/conn", 8192, 15019},
		{"POST", "/api/audit/alarm", 8192, 15019},
		{"POST", "/api/audit/file", 16384, 25942},
		{"POST", "/api/devices/register", 8192, 15019},
		{"GET", "/api/peers", 1024, 5462},
	} {
		for _, sealed := range []bool{false, true} {
			limit := c.plain
			if sealed {
				limit = c.sealed
			}
			for size, want := range map[int]int{limit: 200, limit + 1: 413} {
				r := httptest.NewRequest(c.method, c.path, strings.NewReader(`"`+strings.Repeat("A", size-2)+`"`))
				r.Header.Set("Content-Type", "application/json")
				if sealed {
					r.Header.Set("X-NeoDesk-Envelope", "1")
				}
				if rec := hit(h, r); rec.Code != want {
					t.Errorf("%s with %d bytes, sealed %v: %d, want %d", c.path, size, sealed, rec.Code, want)
				}
			}
		}
	}
}
