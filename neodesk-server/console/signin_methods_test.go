package console

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/saml"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func TestSignInWithoutPassword(t *testing.T) {
	// The server's own tables hold the settings
	db := storetest.Migrated(t)
	storetest.GoServer(t, db)
	w := newWorld(t, setup{db: db})
	ctx := context.Background()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := w.db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	samlService := saml.New(w.db, w.s.Deps().KV, nil)
	for _, step := range []struct {
		name  string
		apply func()
		want  bool
	}{
		{"nothing is set up", func() {}, false},
		{"a disabled account has the only passkey", func() {
			exec(`INSERT INTO passkey_credentials (user_id, credential_id, rp_id, name, record, passwordless, created_ms) VALUES (5, 'cred-5', 'desk.example.test', 'Key', '{}', 1, 1)`)
			exec(`UPDATE users SET disabled = 1 WHERE id = 5`)
		}, false},
		{"its account may sign in", func() { exec(`UPDATE users SET disabled = 0 WHERE id = 5`) }, true},
		{"the key works as a second step only", func() { exec(`UPDATE passkey_credentials SET passwordless = 0`) }, false},
		{"passkeys may not sign in alone", func() {
			exec(`UPDATE passkey_credentials SET passwordless = 1`)
			exec(`INSERT INTO server_config (key, value) VALUES (?, 'false')`, authn.PasskeySignInKey)
		}, false},
		{"SAML has no metadata yet", func() {
			if err := samlService.Save(ctx, saml.Config{Enabled: true}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"SAML is on", func() {
			if err := samlService.Save(ctx, saml.Config{Enabled: true, MetadataXML: "<EntityDescriptor/>"}); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		step.apply()
		if got := w.s.SignInWithoutPassword(ctx); got != step.want {
			t.Errorf("%s: %v, want %v", step.name, got, step.want)
		}
	}
}
