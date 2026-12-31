package db

import "testing"

// SetConfigValues stores all of its values or none: settings that belong
// together, such as a server and its password, never mix with older ones.
func TestSetConfigValuesStoresAllOrNone(t *testing.T) {
	database, err := OpenSQLite(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	old := map[string]string{"x.a": "old", "x.b": "old", "x.c": "old", "x.d": "old"}
	if err := database.SetConfigValues(old); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.Exec(`CREATE TRIGGER refuse BEFORE UPDATE ON server_config WHEN NEW.key = 'x.c' AND NEW.value = 'new'
		BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	if err := database.SetConfigValues(map[string]string{"x.a": "new", "x.b": "new", "x.c": "new", "x.d": "new"}); err == nil {
		t.Fatal("the refused save reports success")
	}
	for key, want := range old {
		if got, err := database.GetConfig(key); err != nil || got != want {
			t.Errorf("%s after a save that failed: %q %v, want %q", key, got, err, want)
		}
	}
}

// AddConfig stores a value once: a key that is there, also with an empty
// value, keeps what it has.
func TestAddConfigKeepsWhatIsThere(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		if err := store.SetConfig("x.empty", ""); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			key, value, want string
			added            bool
		}{{"x.new", "first", "first", true}, {"x.new", "second", "first", false}, {"x.empty", "value", "", false}} {
			added, err := store.AddConfig(c.key, c.value)
			if err != nil || added != c.added {
				t.Errorf("%s=%s: added %v, %v, want %v", c.key, c.value, added, err, c.added)
			}
			if got, err := store.GetConfig(c.key); err != nil || got != c.want {
				t.Errorf("%s holds %q, %v, want %q", c.key, got, err, c.want)
			}
		}
	})
}
