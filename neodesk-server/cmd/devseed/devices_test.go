package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func TestManyDevicesAddsAndRemovesOnlyPerfDevices(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		storetest.Prepare(t, db, storetest.GoServerFirst)
		markStack(t, db)
		ctx := context.Background()
		if _, err := db.Exec(ctx, `INSERT INTO peers (id, hostname) VALUES ('900100001', 'demo-reception-01'), ('960000000', 'not-perf')`); err != nil {
			t.Fatal(err)
		}
		dsn := testDSN(t, db)
		var out bytes.Buffer
		if err := run(ctx, []string{"many-devices", "--go-db", dsn, "--count", "250", "--now", "1795083630456"}, func(string) string { return "" }, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "added up to 250 perf devices (IDs 950000000..950000249)") {
			t.Errorf("output: %s", out.String())
		}
		var n, banned int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM peers WHERE hostname LIKE 'perf-%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, db.Pick(`SELECT COUNT(*) FROM peers WHERE banned = 1`, `SELECT COUNT(*) FROM peers WHERE banned`)).Scan(&banned); err != nil {
			t.Fatal(err)
		}
		// Every 211th device is banned: 0 and 211
		if n != 250 || banned != 2 {
			t.Errorf("%d perf devices, %d banned", n, banned)
		}
		out.Reset()
		if err := run(ctx, []string{"many-devices", "--go-db", dsn, "--remove"}, func(string) string { return "" }, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM peers`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 2 || !strings.Contains(out.String(), "removed 250 perf devices") {
			t.Errorf("%d devices left, output %q", n, out.String())
		}
	})
}

// testDSN is what devseed is given to reach a test database: the SQLite
// file, or the PostgreSQL address with the test's database and schema.
func testDSN(t *testing.T, db *store.DB) string {
	t.Helper()
	return storetest.DSN(t, db)
}

func TestRegisterPeerIsTheHandEncodedMessage(t *testing.T) {
	got := registerPeer("900100001")
	want := append([]byte{0x32, 13, 0x0a, 9}, "900100001"...)
	want = append(want, 0x10, 0x01)
	if !bytes.Equal(got, want) {
		t.Errorf("% x, want % x", got, want)
	}
}

func TestHeartbeatsSendEveryOnlineDevice(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ids := filepath.Join(t.TempDir(), "ids.json")
	if err := os.WriteFile(ids, []byte(`["900100001","900100003"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	env := map[string]string{"SIGNAL_HOST": "127.0.0.1", "SIGNAL_PORT": strconv.Itoa(port)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"heartbeats", ids}, func(k string) string { return env[k] }, io.Discard, io.Discard)
	}()
	got := map[string]bool{}
	buf := make([]byte, 64)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for len(got) < 2 {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("after %v: %v", got, err)
		}
		got[string(buf[4:n-2])] = bytes.Equal(buf[:n], registerPeer(string(buf[4:n-2])))
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !got["900100001"] || !got["900100003"] {
		t.Errorf("heartbeats: %v", got)
	}
}
