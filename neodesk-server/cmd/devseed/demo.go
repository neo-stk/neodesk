package main

import (
	"context"
	"errors"
	goflag "flag"
	"fmt"
	"io"
	"os"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/anylist"
)

func runDemo(ctx context.Context, args []string, getenv func(string) string, out, errOut io.Writer) error {
	fs := goflag.NewFlagSet("demo", goflag.ContinueOnError)
	port := getenv("PORT")
	if port == "" {
		port = "3375"
	}
	goDB := fs.String("go-db", "", "the database")
	panel := fs.String("panel", "http://127.0.0.1:"+port, "the console")
	adminUser := fs.String("admin-user", "admin", "the admin's name")
	adminPassword := fs.String("admin-password", "", "the admin's password (default ADMIN_PASSWORD)")
	cookieFile := fs.String("cookie-file", "", "a Playwright storage state file")
	onlineFile := fs.String("online-file", "/app/data/dev-online-ids.json", "where the ids for heartbeats go")
	nowText := fs.String("now", "", "the time to seed at")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *adminPassword == "" {
		*adminPassword = getenv("ADMIN_PASSWORD")
	}
	if *adminPassword == "" && *cookieFile == "" {
		return errors.New("pass --cookie-file <storageState.json> or --admin-password (or set ADMIN_PASSWORD)")
	}
	at, err := seedTime(*nowText)
	if err != nil {
		return err
	}
	d := newDemo(at)

	goStore, err := openDatabase(ctx, databaseFrom(*goDB, getenv))
	if err != nil {
		return err
	}
	defer goStore.Close()
	if err := requireMarker(ctx, goStore); err != nil {
		return err
	}

	mainWriter, err := newWriter(ctx, goStore.DB)
	if err != nil {
		return err
	}
	if err := d.seedGoDB(ctx, mainWriter, out); err != nil {
		return err
	}
	if err := d.seedAuthDB(ctx, mainWriter, goStore.label, out); err != nil {
		return err
	}

	c := newConsoleClient(*panel, out, errOut)
	if err := c.signIn(ctx, *cookieFile, *adminUser, *adminPassword); err != nil {
		return err
	}
	if err := d.seedViaAPI(ctx, c); err != nil {
		return err
	}
	orgIDs, err := d.seedOrganizations(ctx, c)
	if err != nil {
		return err
	}
	made, err := d.seedBilling(ctx, c, orgIDs)
	if err != nil {
		return err
	}
	if err := mainWriter.refresh(ctx); err != nil {
		return err
	}
	if err := d.seedBillingSessions(ctx, mainWriter, orgIDs, made, out); err != nil {
		return err
	}
	if err := d.seedSavedReports(ctx, c); err != nil {
		return err
	}
	ids := onlineIDs()
	if err := os.WriteFile(*onlineFile, []byte(mustStringify(anylist.Of(ids))), 0o666); err != nil {
		return fmt.Errorf("write the online ids: %w", err)
	}
	fmt.Fprintf(out, "%d device IDs for heartbeats written to %s\n", len(ids), *onlineFile)
	return nil
}
