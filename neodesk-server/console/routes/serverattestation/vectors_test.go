package serverattestation

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"

	"github.com/neodeskapp/neodesk/neodesk-server/console/attestation"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

type answer struct {
	Status int
	Body   string
}

// fakeSettings is a settings table in memory with failures on demand.
type fakeSettings struct {
	rows      map[string]string
	failWrite bool
}

func newFakeSettings() *fakeSettings {
	return &fakeSettings{rows: map[string]string{}}
}

func (f *fakeSettings) Get(_ context.Context, key string) (string, bool, error) {
	v, ok := f.rows[key]
	return v, ok, nil
}

func (f *fakeSettings) Set(_ context.Context, key, value string) error {
	if f.failWrite {
		return errors.New("SQLITE_READONLY: attempt to write a readonly database")
	}
	f.rows[key] = value
	return nil
}

type logged struct {
	action, details string
}

// testHandlers are the group's handlers on settings in memory, with a
// audit log that may fail.
func testHandlers(settings attestation.Settings, failLog bool, logs *[]logged) *handlers {
	return &handlers{
		svc: attestation.New(attestation.Options{Settings: settings}),
		log: kit.NewLogger("error", false).Child("ServerAttestation"),
		translate: func(*http.Request) attestation.Translate {
			return func(key string) string { return key }
		},
		brand: func(*http.Request) any { return "NeoDesk" },
		logAction: func(_ *http.Request, action, details string) error {
			if failLog {
				return errors.New("no such table: audit_log")
			}
			*logs = append(*logs, logged{action, details})
			return nil
		},
	}
}

// call sends a request to one handler, a body through the JSON parser.
func call(h http.HandlerFunc, method, body string) answer {
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	// The console's language files, so errors read as in the console
	r := kit.Begin(httptest.NewRequest(method, "/api/server-attestation/x", reader), httpx.TrustProxy{}, consoleLanguages())
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	middleware.Bodies(middleware.BodyOptions{})(h).ServeHTTP(w, r)
	return answer{w.Code, w.Body.String()}
}

// consoleLanguages are the console's language files (kit.T answers with
// the key without them).
var consoleLanguages = sync.OnceValue(func() *i18n.Bundle {
	b := i18n.New(filepath.Join("..", "..", "static", "files", "lang"), "en")
	b.Logf = func(string, ...any) {}
	b.Load()
	return b
})
