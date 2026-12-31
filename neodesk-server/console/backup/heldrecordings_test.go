package backup

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A restore leaves the recordings under a legal hold as they are, with
// their pieces and their hold, also when the backup has an older version
// of the row or none at all; the other recordings come from the backup.
func TestRestoreKeepsHeldRecordings(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			if dialect == "postgres" {
				needPostgres(t)
			}
			ctx := context.Background()
			in := newInstall(t, dialect)
			if err := recordings.Ensure(ctx, in.db); err != nil {
				t.Fatal(err)
			}
			insert := `INSERT INTO recording_recordings (id, device_id, kind, source, format, state, started_ms, last_ms, storage, hold_ms, hold_reason)
				VALUES (?, 'PC1', 'terminal', 'browser', 'cast', 'finished', 1, 1, 'folder', ?, ?)`
			mustExec(t, in.db, insert, "aaaaaaaaaaaaaaaa", 5, "case") // held, older in the backup
			mustExec(t, in.db, insert, "bbbbbbbbbbbbbbbb", 6, "case") // held, not in the backup
			mustExec(t, in.db, insert, "cccccccccccccccc", nil, "")   // not held, not in the backup
			mustExec(t, in.db, insert, "eeeeeeeeeeeeeeee", 0, "")     // hold 0 is no hold, in the backup
			piece := `INSERT INTO recording_pieces (recording_id, pos, length, stored) VALUES (?, 0, ?, ?)`
			mustExec(t, in.db, piece, "aaaaaaaaaaaaaaaa", 10, 10)
			mustExec(t, in.db, piece, "bbbbbbbbbbbbbbbb", 20, 20)
			mustExec(t, in.db, piece, "cccccccccccccccc", 30, 30)

			row := func(id, state string) string {
				return `{"id":"` + id + `","device_id":"PC1","kind":"terminal","source":"browser","format":"cast","state":"` + state +
					`","started_ms":1,"last_ms":1,"storage":"folder","hold_ms":null,"hold_reason":""}`
			}
			dump := parsedJSON(t, `{"tables":{`+
				`"recording_recordings":[`+row("aaaaaaaaaaaaaaaa", "recording")+`,`+row("dddddddddddddddd", "finished")+`,`+row("eeeeeeeeeeeeeeee", "interrupted")+`],`+
				`"recording_pieces":[{"recording_id":"aaaaaaaaaaaaaaaa","pos":0,"length":99,"stored":99},{"recording_id":"dddddddddddddddd","pos":0,"length":40,"stored":40}]}}`)
			res, err := importAllTables(ctx, in.db, dump, time.Now, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(res.Restored, ",") != "recording_recordings,recording_pieces" || len(res.Warnings) != 0 {
				t.Fatalf("result %+v", res)
			}

			got, err := store.ReadStrings(ctx, in.db, `SELECT id || ':' || state || ':' || COALESCE(CAST(hold_ms AS TEXT), '-') || ':' || hold_reason
				FROM recording_recordings ORDER BY id`)
			if err != nil {
				t.Fatal(err)
			}
			want := "aaaaaaaaaaaaaaaa:finished:5:case,bbbbbbbbbbbbbbbb:finished:6:case,dddddddddddddddd:finished:-:,eeeeeeeeeeeeeeee:interrupted:-:"
			if strings.Join(got, ",") != want {
				t.Errorf("recordings %v,\nwant %s", got, want)
			}
			pieces, err := store.ReadStrings(ctx, in.db, `SELECT recording_id || ':' || CAST(length AS TEXT) FROM recording_pieces ORDER BY recording_id`)
			if err != nil {
				t.Fatal(err)
			}
			if want := "aaaaaaaaaaaaaaaa:10,bbbbbbbbbbbbbbbb:20,dddddddddddddddd:40"; strings.Join(pieces, ",") != want {
				t.Errorf("pieces %v, want %s", pieces, want)
			}
		})
	}
}
