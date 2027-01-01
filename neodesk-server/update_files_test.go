package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	"github.com/neodeskapp/neodesk/neodesk-server/signal"
)

// deadlineRecorder keeps the last write deadline the answer got.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	write time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(t time.Time) error { r.write = t; return nil }

// The API port's update files have the client API port's limits: 3000
// requests a minute per address, and a minute for every piece of an answer.
func TestUpdateFilesOnTheAPIPortAreLimited(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, consolePort, _ := net.SplitHostPort(free.Addr().String())
	_ = free.Close()
	dir := t.TempDir()
	for name, value := range map[string]string{
		"CONSOLE_PORT": consolePort, "HOST": "127.0.0.1", "API_ENABLED": "false",
		"CONSOLE_DIR": dir, "DATA_DIR": dir, "RUSTDESK_DIR": dir,
		"NEODESK_COMPANION_AUTO_IMPORT": "off",
	} {
		t.Setenv(name, value)
	}
	cfg := config.DefaultConfig()
	cfg.DBPath = filepath.Join(dir, "test.db")
	database, err := db.OpenSQLite(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	// With an account there, the console doesn't wait for the first one
	if err := database.CreateUser(&db.User{Username: "admin", PasswordHash: "x", Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	apiSrv := api.New(cfg, database, peer.NewMap(), nil, "test")
	stop, err := startConsole(t.Context(), cfg, database, apiSrv, nil, nil,
		func(signal.ControllerFeatures) {}, func(http.Handler) {}, console.ClientSockets{}, nil, func() {}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	port := apiSrv.PortHandler()
	get := func(address string) *deadlineRecorder {
		req := httptest.NewRequest("GET", "/api/companion-update/generic/latest/manifest.json", nil)
		req.RemoteAddr = address + ":40000"
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		port.ServeHTTP(rec, req)
		return rec
	}
	start := time.Now()
	first := get("203.0.113.7")
	if first.Code != http.StatusNotFound || first.Header().Get("RateLimit-Limit") != "3000" {
		t.Fatalf("%d %v", first.Code, first.Header())
	}
	if first.write.Before(start.Add(time.Minute)) || first.write.After(time.Now().Add(time.Minute)) {
		t.Errorf("write deadline %v after the request, want a minute", first.write.Sub(start))
	}
	for i := 2; i <= 3000; i++ {
		if rec := get("203.0.113.7"); rec.Code != http.StatusNotFound {
			t.Fatalf("request %d: %d", i, rec.Code)
		}
	}
	if rec := get("203.0.113.7"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("request 3001: %d, want 429", rec.Code)
	}
	if rec := get("203.0.113.8"); rec.Code != http.StatusNotFound {
		t.Errorf("another address: %d", rec.Code)
	}
}
