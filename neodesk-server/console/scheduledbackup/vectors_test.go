package scheduledbackup

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The vectors are what services/scheduledBackupService.js answered
// (recorded with the backup vectors, console/backup/testdata/README.md).

type jsErr struct {
	Name    string `json:"name"`
	Message string `json:"message"`
}

type scheduleVectors struct {
	DataDir string `json:"dataDir"`
	AppDir  string `json:"appDir"`
	Save    []struct {
		Body   json.RawMessage `json:"body"`
		Result json.RawMessage `json:"result"`
		Error  *jsErr          `json:"error"`
		Stored *string         `json:"stored"`
	} `json:"save"`
	Get []struct {
		Stored *string         `json:"stored"`
		Result json.RawMessage `json:"result"`
		Error  *jsErr          `json:"error"`
	} `json:"get"`
	Destination []struct {
		Body   json.RawMessage `json:"body"`
		Result *string         `json:"result"`
		Error  *jsErr          `json:"error"`
	} `json:"destination"`
}

func loadSchedule(t *testing.T) scheduleVectors {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "schedule.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	var v scheduleVectors
	if err := json.Unmarshal([]byte(withNewNames(string(raw))), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func parse(t *testing.T, raw []byte) any {
	t.Helper()
	v, err := branding.ParseJSON(raw)
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return v
}

// canon is JSON text as JavaScript writes it.
func canon(t *testing.T, raw []byte) string {
	t.Helper()
	return branding.Stringify(parse(t, raw))
}

func putSetting(t *testing.T, db *store.DB, key string, value *string) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Exec(ctx, `DELETE FROM settings WHERE key = ?`, key); err != nil {
		t.Fatal(err)
	}
	if value != nil {
		if _, err := db.Exec(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)`, key, *value); err != nil {
			t.Fatal(err)
		}
	}
}

func storedSetting(t *testing.T, s *Service, key string) *string {
	t.Helper()
	v, ok, err := store.Setting(context.Background(), s.o.Store, key)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return nil
	}
	return &v
}

func same(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func show(p *string) string {
	if p == nil {
		return "<none>"
	}
	return *p
}

func TestScheduleMatchesNode(t *testing.T) {
	v := loadSchedule(t)
	if len(v.Save) < 1000 || len(v.Get) < 300 || len(v.Destination) < 1000 {
		t.Fatal("too few vectors")
	}
	db := storetest.Migrated(t)
	s := New(Options{Store: db, DataDir: v.DataDir, AppDir: v.AppDir})
	ctx := context.Background()
	refused := 0
	for i, c := range v.Save {
		putSetting(t, db, ConfigKey, nil)
		body := parse(t, c.Body)
		got, err := s.SaveConfig(ctx, body)
		stored := storedSetting(t, s, ConfigKey)
		if keep := branding.Field(body, "retention_count"); keep != branding.Undefined && !retentionGiven(keep) {
			// BUGS L418: a number of archives Node turned into 1, 7 or 365
			// is refused, and nothing is stored
			if !errors.Is(err, ErrRetention) || stored != nil {
				t.Errorf("save %d %s: %v, stored %s, want ErrRetention and nothing stored", i, c.Body, err, show(stored))
			}
			refused++
			continue
		}
		if c.Error != nil {
			if err == nil || err.Error() != c.Error.Message {
				t.Errorf("save %d %s: want error %q, got %v", i, c.Body, c.Error.Message, err)
			}
		} else if err != nil || ConfigJSON(got) != canon(t, c.Result) {
			t.Errorf("save %d %s: got %s %v, want %s", i, c.Body, ConfigJSON(got), err, c.Result)
		}
		if !same(stored, c.Stored) {
			t.Errorf("save %d %s: stored %s, want %s", i, c.Body, show(stored), show(c.Stored))
		}
	}
	if refused == 0 {
		t.Error("no vector saves a number of archives the save refuses (L418)")
	}
	for i, c := range v.Get {
		putSetting(t, db, ConfigKey, c.Stored)
		got, err := s.GetConfig(ctx)
		if c.Error != nil {
			if err == nil || err.Error() != c.Error.Message {
				t.Errorf("get %d %s: want error %q, got %v", i, show(c.Stored), c.Error.Message, err)
			}
			continue
		}
		if err != nil || ConfigJSON(got) != canon(t, c.Result) {
			t.Errorf("get %d %s: got %s %v, want %s", i, show(c.Stored), ConfigJSON(got), err, c.Result)
		}
	}
	for i, c := range v.Destination {
		cfg, err := Normalize(parse(t, c.Body))
		var got string
		if err == nil {
			got, err = s.ResolveDestination(cfg)
		}
		if c.Error != nil {
			if err == nil || err.Error() != c.Error.Message {
				t.Errorf("destination %d %s: want error %q, got %q %v", i, c.Body, c.Error.Message, got, err)
			}
			continue
		}
		if err != nil || got != *c.Result {
			t.Errorf("destination %d %s: got %q %v, want %q", i, c.Body, got, err, *c.Result)
		}
	}
}

// nodeNames are the schedule's members as the Node console named them,
// with their names since 4.0.0.
var nodeNames = map[string]string{
	"intervalHours": "interval_hours", "retentionCount": "retention_count",
	"destinationType": "destination_type", "destinationPath": "destination_path",
	"timeOfDay": "time_of_day", "changedAt": "changed_at",
	"lastAttemptAt": "last_attempt_at", "lastSuccessAt": "last_success_at", "lastFile": "last_file",
	"lastSha256": "last_sha256", "lastValidation": "last_validation", "lastError": "last_error",
	"lastPruned": "last_pruned", "sizeBytes": "size_bytes",
}

// withNewNames is the recorded text with the schedule's members named as
// since 4.0.0, word by word.
func withNewNames(text string) string {
	return regexp.MustCompile(`[A-Za-z0-9_$]+`).ReplaceAllStringFunc(text, func(w string) string {
		if to, ok := nodeNames[w]; ok {
			return to
		}
		return w
	})
}
