package signal

import (
	"io"
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"google.golang.org/protobuf/proto"
)

func httpProxyMessage(method, path string, body []byte, headers ...*pb.HeaderEntry) *pb.RendezvousMessage {
	return &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_HttpProxyRequest{
			HttpProxyRequest: &pb.HttpProxyRequest{Method: method, Path: path, Body: body, Headers: headers},
		},
	}
}

// TestHttpProxyRequestServedByTheAPI: a client with an empty API server
// sends its API calls through the signal connection (L246). The signal
// server answers them with the API port's handler in this process, with
// the client's address, method, headers and body.
func TestHttpProxyRequestServedByTheAPI(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	type seen struct {
		method, uri, remote, auth, forwarded, body string
	}
	var got []seen
	srv.SetAPIProxy(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, seen{r.Method, r.RequestURI, r.RemoteAddr, r.Header.Get("Authorization"), r.Header.Get("X-Forwarded-For"), string(b)})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	from := udpAddr("203.0.113.10", 52001)
	resp := srv.dispatchFrom(httpProxyMessage("POST", "/api/sysinfo?x=1", []byte(`{"id":"123456789"}`),
		&pb.HeaderEntry{Name: "Authorization", Value: "Bearer abc"},
		&pb.HeaderEntry{Name: "X-Forwarded-For", Value: "10.0.0.1"}), from, nil).GetHttpProxyResponse()
	if resp == nil || resp.GetError() != "" || resp.GetStatus() != http.StatusCreated || string(resp.GetBody()) != `{"ok":true}` {
		t.Fatalf("answer %+v", resp)
	}
	contentType := ""
	for _, h := range resp.GetHeaders() {
		if h.GetName() == "Content-Type" {
			contentType = h.GetValue()
		}
	}
	if contentType != "application/json" {
		t.Fatalf("headers %v", resp.GetHeaders())
	}
	want := seen{"POST", "/api/sysinfo?x=1", from.String(), "Bearer abc", "", `{"id":"123456789"}`}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("API saw %+v, want %+v", got, want)
	}
}

// TestHttpProxyRequestKeepsTheBodyOfAGet: the client API port passes a GET
// on without its body unless the request states a length, and a sealed GET
// has its envelope there. The client's own Content-Length doesn't count.
func TestHttpProxyRequestKeepsTheBodyOfAGet(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	var length []string
	srv.SetAPIProxy(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { length = r.Header["Content-Length"] }))
	from := udpAddr("203.0.113.10", 52001)
	srv.dispatchFrom(httpProxyMessage("GET", "/api/peers", []byte(`{"neodesk_envelope":{}}`), &pb.HeaderEntry{Name: "Content-Length", Value: "2"}), from, nil)
	if len(length) != 1 || length[0] != "23" {
		t.Errorf("Content-Length = %q, want 23", length)
	}
	srv.dispatchFrom(httpProxyMessage("GET", "/api/peers", nil), from, nil)
	if len(length) != 0 {
		t.Errorf("Content-Length = %q for a request without a body", length)
	}
}

// TestHttpProxyRequestOnlyForTheServersAPI: nothing but this server's
// /api/ paths is answered, and nothing reaches another host.
func TestHttpProxyRequestOnlyForTheServersAPI(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	calls := 0
	srv.SetAPIProxy(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	for _, c := range []struct{ method, path string }{
		{"GET", "http://169.254.169.254/api/latest"},
		{"GET", "//evil.example/api/x"},
		{"GET", "/api/../console/settings"},
		{"GET", "/api/%2e%2e/console"},
		{"GET", "/api/x/..%2Fy"},
		{"GET", "/console/api/x"},
		{"GET", "/api"},
		{"GET", "api/heartbeat"},
		{"GET", "/api/x#frag"},
		{"GET", `/api/x\..\y`},
		{"CONNECT", "/api/x"},
		{"TRACE", "/api/x"},
		{"", "/api/x"},
	} {
		resp := srv.dispatchFrom(httpProxyMessage(c.method, c.path, nil), udpAddr("203.0.113.10", 52001), nil).GetHttpProxyResponse()
		if resp == nil || resp.GetError() == "" || resp.GetStatus() != 0 {
			t.Errorf("%s %q: answer %+v, want an error", c.method, c.path, resp)
		}
	}
	if calls != 0 {
		t.Fatalf("the API got %d of the refused requests", calls)
	}
}

// TestHttpProxyAnswerTooLarge: an answer that does not fit one signal
// frame is an error, not a cut body.
func TestHttpProxyAnswerTooLarge(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.SetAPIProxy(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, codec.MaxFrameSize))
	}))
	resp := srv.dispatchFrom(httpProxyMessage("GET", "/api/ab", nil), udpAddr("203.0.113.10", 52001), nil).GetHttpProxyResponse()
	if resp == nil || resp.GetError() == "" || len(resp.GetBody()) != 0 {
		t.Fatalf("answer error %q with %d bytes", resp.GetError(), len(resp.GetBody()))
	}
}

func TestLogAndCheckKeepAliveHttpProxyAndPunch(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)

	httpMsg := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_HttpProxyRequest{
			HttpProxyRequest: &pb.HttpProxyRequest{Method: "GET", Path: "/api/ab"},
		},
	}
	if srv.logAndCheckKeepAlive(httpMsg, "203.0.113.10:52001", true) {
		t.Fatal("HttpProxyRequest must not keep TCP punch connection alive")
	}

	punchMsg := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_PunchHoleRequest{
			PunchHoleRequest: &pb.PunchHoleRequest{Id: "TARGET01"},
		},
	}
	if !srv.logAndCheckKeepAlive(punchMsg, "203.0.113.10:52001", true) {
		t.Fatal("PunchHoleRequest must keep TCP connection alive")
	}

	relayMsg := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_RequestRelay{
			RequestRelay: &pb.RequestRelay{Id: "TARGET01", Uuid: "uuid-1"},
		},
	}
	if !srv.logAndCheckKeepAlive(relayMsg, "203.0.113.10:52001", true) {
		t.Fatal("RequestRelay must keep TCP connection alive")
	}

	registerPkMsg := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_RegisterPk{
			RegisterPk: &pb.RegisterPk{Id: "VIEW01"},
		},
	}
	if !srv.logAndCheckKeepAlive(registerPkMsg, "203.0.113.10:52001", true) {
		t.Fatal("RegisterPk must keep TCP connection alive for the session bind")
	}
}

func TestHandleEmptyOrUnknownUnion(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)

	empty := &pb.RendezvousMessage{}
	skip, closeConn := srv.handleEmptyOrUnknownUnion(empty, "203.0.113.10:1", true)
	if !skip || closeConn {
		t.Fatalf("empty Union: skip=%v close=%v, want skip=true close=false", skip, closeConn)
	}

	full := &pb.RendezvousMessage{
		Union: &pb.RendezvousMessage_HttpProxyRequest{
			HttpProxyRequest: &pb.HttpProxyRequest{Method: "GET", Path: "/x"},
		},
	}
	raw, err := proto.Marshal(full)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	nums := unknownProtobufFieldNumbers(raw)
	if len(nums) == 0 || nums[0] != 27 {
		t.Fatalf("unknownProtobufFieldNumbers(%x) = %v, want leading field 27", raw, nums)
	}

	skip, closeConn = srv.handleEmptyOrUnknownUnion(full, "203.0.113.10:1", true)
	if skip || closeConn {
		t.Fatalf("typed HttpProxyRequest: skip=%v close=%v, want both false", skip, closeConn)
	}

	// Schema-drift simulation: unknown bytes only (Union stays nil).
	drift := &pb.RendezvousMessage{}
	drift.ProtoReflect().SetUnknown(raw)
	skip, closeConn = srv.handleEmptyOrUnknownUnion(drift, "203.0.113.10:1", true)
	if !skip || !closeConn {
		t.Fatalf("unknown fields: skip=%v close=%v, want skip=true close=true", skip, closeConn)
	}
}

func TestSecureTCPHttpProxyRoundTrip(t *testing.T) {
	// End-to-end: KeyExchange → encrypted HttpProxyRequest → HttpProxyResponse error.
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	addr := serveTCPOnLoopback(t, srv)
	c := dialKx(t, addr, srv.kp.PublicKey, 0)
	c.write(t, httpProxyMessage("GET", "/api/current-user", nil))
	resp := c.read(t)
	hr := resp.GetHttpProxyResponse()
	if hr == nil {
		t.Fatalf("expected HttpProxyResponse, got %v (field 27 left Union nil)", resp)
	}
	if hr.GetError() != "not supported" {
		t.Fatalf("error = %q", hr.GetError())
	}
}
