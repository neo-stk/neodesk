package wazuh

import (
	"errors"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A save of a connection's settings (#1110): it waits for a setup that is
// about to end, goes through on a row a sync moved on under it, and names
// the setup or the content pack's run that keeps it waiting instead of
// blaming a change nobody made.
func TestSavingAConnectionInUse(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 1)
		id, ctx := b.c.ID, t.Context()
		saves := map[string]func() error{
			"the connection": func() error {
				_, _, err := b.s.Update(ctx, id, Input{Name: ptr("n" + time.Now().Format("150405.000000"))})
				return err
			},
			"the alert import": func() error {
				st, _, err := b.s.alertSettings(ctx, db, id)
				if err != nil {
					return err
				}
				_, _, err = b.s.UpdateAlertImport(ctx, id, AlertImportInput{KeepDays: ptr(st.KeepDays%100 + 1)})
				return err
			},
			"the event target": func() error {
				c, err := b.s.Connection(ctx, id)
				if err != nil {
					return err
				}
				st, err := b.s.eventSettings(ctx, id)
				if err != nil {
					return err
				}
				// The row moves on between the request's read and its write
				b.exec(`UPDATE wazuh_connections SET revision = revision + 1 WHERE id = ?`, id)
				_, _, err = b.s.UpdateEventTarget(ctx, c, EventInput{IncludeFileNames: ptr(!st.IncludeFileNames)})
				return err
			},
		}
		for name, save := range saves {
			if err := claimSetup(ctx, db, id, "setup", time.Minute); err != nil {
				t.Fatal(err)
			}
			withVar(t, &saveWait, 20*time.Second)
			done := time.AfterFunc(300*time.Millisecond, func() { releaseSetup(ctx, db, id, "setup") })
			if err := save(); err != nil {
				t.Errorf("%s, while a setup ends: %v", name, err)
			}
			done.Stop()

			if err := claimSetup(ctx, db, id, "setup", time.Minute); err != nil {
				t.Fatal(err)
			}
			withVar(t, &saveWait, 50*time.Millisecond)
			if err := save(); !errors.Is(err, ErrBusy) {
				t.Errorf("%s, while a setup runs on: %v, want ErrBusy", name, err)
			}
			b.exec(`UPDATE wazuh_connections SET pack_snapshot = 'x' WHERE id = ?`, id)
			if err := save(); !errors.Is(err, ErrPackInWork) {
				t.Errorf("%s, while a pack run holds it: %v, want ErrPackInWork", name, err)
			}
			b.exec(`UPDATE wazuh_connections SET pack_snapshot = '' WHERE id = ?`, id)
			releaseSetup(ctx, db, id, "setup")
		}
	})
}
