package cluster

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/testports"
)

// valkeyURL is the address of the test Valkey; the test is skipped without
// one.
func valkeyURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("NEODESK_TEST_VALKEY_URL")
	if url == "" {
		if os.Getenv("NEODESK_TEST_REQUIRE_VALKEY") == "1" {
			t.Fatal("NEODESK_TEST_VALKEY_URL not set")
		}
		t.Skip("NEODESK_TEST_VALKEY_URL not set")
	}
	return url
}

func testValkey(t *testing.T) *Valkey {
	t.Helper()
	opts, err := redis.ParseURL(valkeyURL(t))
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(opts)
	t.Cleanup(func() { client.Close() })
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return NewForTest(client, "t"+hex.EncodeToString(b)+":")
}

func freePort(t *testing.T) int {
	t.Helper()
	return testports.Block(t, []int{0}, nil)
}

func startMesh(t *testing.T, v *Valkey, name, secret string) *Mesh {
	t.Helper()
	port := freePort(t)
	m, err := NewMesh(Config{Name: name, PodIP: "127.0.0.1", Port: port, Secret: secret}, v)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start(port); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	return m
}

func TestMeshCallsAndStreamsBetweenPods(t *testing.T) {
	v := testValkey(t)
	const secret = "0123456789abcdef0123456789abcdef"
	a := startMesh(t, v, "pod-a", secret)
	b := startMesh(t, v, "pod-b", secret)
	b.Handle("echo", func(_ context.Context, from string, body []byte) ([]byte, error) {
		return append([]byte(from+":"), body...), nil
	})
	got := make(chan string, 1)
	b.HandleStream("pipe", func(from string, meta map[string]string, conn net.Conn) {
		defer conn.Close()
		buf := make([]byte, 5)
		_, _ = io.ReadFull(conn, buf)
		got <- from + " " + meta["uuid"] + " " + string(buf)
		_, _ = conn.Write([]byte("world"))
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := a.Call(ctx, "pod-b", "echo", []byte("hi"))
	if err != nil || string(out) != "pod-a:hi" {
		t.Fatalf("call = %q, %v", out, err)
	}

	conn, err := a.Stream(ctx, "pod-b", "pipe", map[string]string{"uuid": "u-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("hello"))
	reply := make([]byte, 5)
	if _, err := io.ReadFull(conn, reply); err != nil || string(reply) != "world" {
		t.Fatalf("stream reply %q, %v", reply, err)
	}
	if s := <-got; s != "pod-a u-1 hello" {
		t.Fatalf("stream handler saw %q", s)
	}

	pods, err := a.Pods(ctx)
	if err != nil || len(pods) != 2 {
		t.Fatalf("pods %v, %v", pods, err)
	}
	if _, err := a.Call(ctx, "pod-gone", "echo", nil); !errors.Is(err, ErrNoPod) {
		t.Fatalf("call to an unknown pod: %v", err)
	}
}

// TestMeshStaysOffTheListAfterLeave: a pod that shuts down doesn't register
// again while it waits for its sessions.
func TestMeshStaysOffTheListAfterLeave(t *testing.T) {
	v := testValkey(t)
	port := freePort(t)
	m, err := NewMesh(Config{Name: "pod-a", PodIP: "127.0.0.1", Port: port, Secret: "0123456789abcdef0123456789abcdef"}, v)
	if err != nil {
		t.Fatal(err)
	}
	m.refresh = 5 * time.Millisecond
	if err := m.Start(port); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	m.Leave()
	for end := time.Now().Add(100 * time.Millisecond); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if pods, err := m.Pods(context.Background()); err != nil || len(pods) != 0 {
			t.Fatalf("pods after Leave: %v, %v", pods, err)
		}
	}
}

// TestMeshRefusesCallsSignedWithAnotherSecret: a pod with another secret
// (or anyone on the pod network without it) gets nothing through.
func TestMeshRefusesCallsSignedWithAnotherSecret(t *testing.T) {
	v := testValkey(t)
	a := startMesh(t, v, "pod-a", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	b := startMesh(t, v, "pod-b", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	called := false
	b.Handle("echo", func(context.Context, string, []byte) ([]byte, error) { called = true; return nil, nil })
	b.HandleStream("pipe", func(_ string, _ map[string]string, c net.Conn) { called = true; c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := a.Call(ctx, "pod-b", "echo", []byte("x")); err == nil {
		t.Fatal("call with the wrong secret went through")
	}
	if _, err := a.Stream(ctx, "pod-b", "pipe", nil); err == nil {
		t.Fatal("stream with the wrong secret went through")
	}
	if called {
		t.Fatal("a handler ran for a refused request")
	}
}

func TestMeshNeedsASecret(t *testing.T) {
	if _, err := NewMesh(Config{Name: "x", PodIP: "127.0.0.1"}, NewForTest(nil, "p:")); err == nil {
		t.Fatal("mesh without a secret")
	}
}

// TestMeshTakesASignedRequestOnce: a request counts for the pod and the
// start of it that it was signed for, and only the first time.
func TestMeshTakesASignedRequestOnce(t *testing.T) {
	v := testValkey(t)
	const secret = "0123456789abcdef0123456789abcdef"
	a := startMesh(t, v, "pod-a", secret)
	b := startMesh(t, v, "pod-b", secret)
	c := startMesh(t, v, "pod-c", secret)
	ran := 0
	for _, m := range []*Mesh{b, c} {
		m.Handle("note", func(context.Context, string, []byte) ([]byte, error) { ran++; return nil, nil })
	}
	toB, err := a.pod(t.Context(), "pod-b")
	if err != nil {
		t.Fatal(err)
	}
	signed := func(sign func(r *http.Request)) http.Header {
		r, _ := http.NewRequest(http.MethodPost, "http://pod/", nil)
		sign(r)
		return r.Header
	}
	send := func(m *Mesh, h http.Header) int {
		t.Helper()
		r, _ := http.NewRequest(http.MethodPost, "http://"+m.addr+"/v1/call/note", strings.NewReader("x"))
		r.Header = h.Clone()
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	want := func(what string, got, code, runs int) {
		t.Helper()
		if got != code || ran != runs {
			t.Errorf("%s: answer %d after %d calls ran, want %d after %d", what, got, ran, code, runs)
		}
	}

	h := signed(func(r *http.Request) { a.sign(r, "pod-b", toB, "call", "note", []byte("x")) })
	want("another pod", send(c, h), http.StatusForbidden, 0)
	want("the pod it is for", send(b, h), http.StatusOK, 1)
	want("the same again", send(b, h), http.StatusForbidden, 1)

	// A pod of an older version signs without the pod's name; no other may
	plain := func(from string) http.Header {
		return signed(func(r *http.Request) {
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			r.Header.Set("X-Neodesk-From", from)
			r.Header.Set("X-Neodesk-Time", ts)
			r.Header.Set("X-Neodesk-Sig", a.signPlain(from, ts, "call", "note", []byte("x")))
		})
	}
	old := plain("pod-old")
	want("an older pod", send(b, old), http.StatusOK, 2)
	want("an older pod's again", send(b, old), http.StatusForbidden, 2)
	want("the older form of a new pod", send(b, plain("pod-a")), http.StatusForbidden, 2)

	// The pod restarts: what was signed for its last start is refused, and
	// the next call finds the new one
	h = signed(func(r *http.Request) { a.sign(r, "pod-b", toB, "call", "note", []byte("x")) })
	b.run = "restarted"
	b.writeRegistration(t.Context())
	want("signed before the restart", send(b, h), http.StatusForbidden, 2)
	if _, err := a.Call(t.Context(), "pod-b", "note", []byte("x")); err != nil {
		t.Errorf("a call after the restart: %v", err)
	}
}

// TestMeshCallsAPodOfAnOlderVersion: during an update a pod that registered
// no start gets the signature it knows.
func TestMeshCallsAPodOfAnOlderVersion(t *testing.T) {
	v := testValkey(t)
	a := startMesh(t, v, "pod-a", "0123456789abcdef0123456789abcdef")
	older := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Neodesk-Sig") != a.signPlain("pod-a", r.Header.Get("X-Neodesk-Time"), "call", "echo", body) {
			http.Error(w, "bad signature", http.StatusForbidden)
			return
		}
		_, _ = w.Write(body)
	}))
	defer older.Close()
	if err := v.Client.Set(t.Context(), v.Key("pod", "pod-old"), older.Listener.Addr().String(), time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	if out, err := a.Call(t.Context(), "pod-old", "echo", []byte("hi")); err != nil || string(out) != "hi" {
		t.Errorf("call = %q, %v", out, err)
	}
}
