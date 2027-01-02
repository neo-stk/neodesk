package mail

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// A stored SMTP configuration from before 4.0.0 has its tlsVerify renamed
// to tls_verify at the start, in its place and with its value; the second
// start changes nothing, and the settings answer reads the converted row.
func TestEnsureNamesConvertsTheStoredSMTPConfiguration(t *testing.T) {
	ctx := context.Background()
	db := storetest.SQLite(t)
	if _, err := db.Exec(ctx, "CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)"); err != nil {
		t.Fatal(err)
	}
	old := `{"host":"mail.example.org","port":465,"secure":true,"user":"u","pass":"p","from":"f@example.org","alert_email":"","tlsVerify":false}`
	if err := store.SetSetting(ctx, db, settingKey, old); err != nil {
		t.Fatal(err)
	}
	want := `{"host":"mail.example.org","port":465,"secure":true,"user":"u","pass":"p","from":"f@example.org","alert_email":"","tls_verify":false}`
	for start := 1; start <= 2; start++ {
		if err := EnsureNames(ctx, db); err != nil {
			t.Fatalf("start %d: %v", start, err)
		}
		if got, _, err := getSetting(ctx, db, settingKey); err != nil || got != want {
			t.Fatalf("after start %d: %s %v, want %s", start, got, err, want)
		}
	}
	s := New(Options{DB: db})
	if got := marshal(t, s.GetSMTPSettings(ctx).Body); got != `{"configured":true,"host":"mail.example.org","port":465,"secure":true,"user":"u","pass":"********","from":"f@example.org","alert_email":"","tls_verify":false}` {
		t.Errorf("settings answer %s", got)
	}
}

// A row with both names keeps the value of the new one; a row without the
// old name and no row at all are left alone.
func TestEnsureNamesKeepsTheNewName(t *testing.T) {
	ctx := context.Background()
	db := storetest.SQLite(t)
	if _, err := db.Exec(ctx, "CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := EnsureNames(ctx, db); err != nil {
		t.Fatalf("no row: %v", err)
	}
	if err := store.SetSetting(ctx, db, settingKey, `{"host":"h","tls_verify":true,"tlsVerify":false}`); err != nil {
		t.Fatal(err)
	}
	if err := EnsureNames(ctx, db); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := getSetting(ctx, db, settingKey); got != `{"host":"h","tls_verify":true}` {
		t.Errorf("both names: %s", got)
	}
}
