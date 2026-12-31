package main

import (
	"context"
	goflag "flag"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Devices for performance checks of the device list (the console's budget
// is measured with 5,000): ids from 950000000 and host names "perf-...",
// so removing them touches nothing of the demo.

const firstPerfID = 950000000

var (
	perfOSes   = []string{"Windows 11 Pro", "Windows 10 Enterprise", "Ubuntu 24.04", "macOS 15.1", "Android 14", "Debian 12", "ChromeOS 128"}
	perfPlaces = []string{"reception", "warehouse", "lab", "office", "kiosk", "branch", "lobby", "workshop"}
)

// perfPeer is the row of the i-th perf device. now gives the time each
// row's times count back from.
func perfPeer(i int, now func() float64) []col {
	place := perfPlaces[i%len(perfPlaces)]
	ago := func(minutes int) stamp { return stamp{now() - float64(minutes)*minute, sqlSeconds} }
	note, tags := "", ""
	if i%13 == 0 {
		note = "Perf note " + strconv.Itoa(i)
	}
	if i%5 == 0 {
		tags = "perf," + place
	}
	return []col{
		{"id", strconv.Itoa(firstPerfID + i)}, {"uuid", "perf-uuid-" + strconv.Itoa(i)},
		{"ip", fmt.Sprintf("10.%d.%d.%d", (i>>16)&255, (i>>8)&255, i&255)},
		{"user", "user" + strconv.Itoa(i%97)},
		{"hostname", fmt.Sprintf("perf-%s-%05d", place, i)},
		{"os", perfOSes[i%len(perfOSes)]}, {"version", "1.4.2"}, {"status", "OFFLINE"},
		{"last_online", ago(5 + i%10000)}, {"created_at", ago(60 * 24 * (i % 365))},
		{"banned", flag(i%211 == 0)}, {"ban_reason", ""}, {"banned_at", nil}, {"soft_deleted", flag(false)},
		{"deleted_at", nil}, {"note", note}, {"tags", tags}, {"device_type", "rustdesk"},
	}
}

func runManyDevices(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	fs := goflag.NewFlagSet("many-devices", goflag.ContinueOnError)
	goDB := fs.String("go-db", "", "the database")
	count := fs.Int("count", 5000, "how many devices, at most 20000")
	nowText := fs.String("now", "", "the time to seed at")
	remove := fs.Bool("remove", false, "remove the devices again")
	if err := fs.Parse(args); err != nil {
		return err
	}
	n := max(1, min(20000, *count))
	now := func() float64 { return float64(time.Now().UnixMilli()) }
	if *nowText != "" {
		at, err := seedTime(*nowText)
		if err != nil {
			return err
		}
		fixed := float64(at.UnixMilli())
		now = func() float64 { return fixed }
	}
	db, err := openDatabase(ctx, databaseFrom(*goDB, getenv))
	if err != nil {
		return err
	}
	defer db.Close()
	if err := requireMarker(ctx, db); err != nil {
		return err
	}

	if *remove {
		res, err := db.Exec(ctx, db.Pick(
			`DELETE FROM peers WHERE CAST(id AS INTEGER) >= ? AND hostname LIKE 'perf-%'`,
			`DELETE FROM peers WHERE (CASE WHEN id ~ '^[0-9]+$' THEN CAST(id AS NUMERIC) ELSE 0 END) >= ? AND hostname LIKE 'perf-%'`),
			float64(firstPerfID))
		if err != nil {
			return fmt.Errorf("remove the perf devices: %w", err)
		}
		removed, _ := res.RowsAffected()
		fmt.Fprintf(out, "removed %d perf devices\n", removed)
		return nil
	}

	w, err := newWriter(ctx, db.DB)
	if err != nil {
		return err
	}
	err = db.InTx(ctx, func(tx *store.Tx) error {
		for i := range n {
			if err := w.insert(ctx, tx, "peers", perfPeer(i, now), `ON CONFLICT(id) DO NOTHING`); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "added up to %d perf devices (IDs %d..%d)\n", n, firstPerfID, firstPerfID+n-1)
	return nil
}
