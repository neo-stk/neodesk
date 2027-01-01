package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/static"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
)

const textsUsage = "texts [--lang CODE] [--within CODE,...] PREFIX   print KEY<TAB>TEXT lines for PREFIX in the saved default language"

// runTexts prints the embedded console translation strings under PREFIX as
// `<subkey>\t<text>` lines for tools outside the server (the VM appliance
// console screen). Without --lang, it reads the saved default language from
// the database (falling back to DEFAULT_LANGUAGE and then "en"), and falls
// back to "en" if the resolved language is not in --within.
func runTexts(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("texts", flag.ContinueOnError)
	flags.SetOutput(stderr)
	lang := flags.String("lang", "", "language code; empty uses the server's saved default language")
	within := flags.String("within", "", "comma-separated languages the caller can render; empty allows all")
	if err := flags.Parse(args); err != nil || flags.NArg() != 1 {
		fmt.Fprintln(stderr, "neodesk-server: usage: neodesk-server "+textsUsage)
		return 2
	}
	prefix := strings.TrimSuffix(flags.Arg(0), ".") + "."
	cfg, err := consoleconfig.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: configuration: %v\n", err)
		return 1
	}
	chosen := strings.TrimSpace(*lang)
	if chosen == "" {
		envvar.DatabaseFrom(os.Getenv).Warn(stderr)
		chosen = savedDefaultLanguage(cfg, os.Getenv)
	}
	if *within != "" && !slices.Contains(strings.Split(*within, ","), chosen) {
		chosen = "en"
	}

	bundle := i18n.New(cfg.LangDir, "en")
	if cfg.LangDir == "" {
		tree, err := static.Files()
		if err != nil {
			fmt.Fprintf(stderr, "neodesk-server: language files: %v\n", err)
			return 1
		}
		sub, err := fs.Sub(tree, "lang")
		if err != nil {
			fmt.Fprintf(stderr, "neodesk-server: language files: %v\n", err)
			return 1
		}
		bundle.FS = sub
		bundle.Dir = "(built in)/lang"
	}
	bundle.Logf = func(string, ...any) {}
	bundle.Load()
	if !bundle.Has(chosen) {
		chosen = "en"
	}

	esc := strings.NewReplacer("\n", `\n`, "\t", " ", "\r", "")
	for _, key := range bundle.Keys("en") {
		if rest, ok := strings.CutPrefix(key, prefix); ok {
			fmt.Fprintf(stdout, "%s\t%s\n", rest, esc.Replace(bundle.Translate(chosen, key, nil)))
		}
	}
	return 0
}

// savedDefaultLanguage returns the default language saved in the database, or
// cfg.DefaultLanguage ("en" fallback) when no database exists yet or cannot be
// read. It never creates or migrates a missing SQLite file.
func savedDefaultLanguage(cfg *consoleconfig.Config, getenv func(string) string) string {
	fallback := cfg.DefaultLanguage
	if fallback == "" {
		fallback = "en"
	}
	dbSpec := envvar.DatabaseFrom(getenv)
	dsn := dbSpec.DSN
	if dsn == "" {
		dsn = cfg.DBPath
	}
	if !dbSpec.Postgres {
		if dsn == "" {
			return fallback
		}
		if _, err := os.Stat(dsn); errors.Is(err, fs.ErrNotExist) {
			return fallback
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sdb, closeDB, err := openBackupStore(ctx, dsn)
	if err != nil {
		return fallback
	}
	defer closeDB()

	var lang string
	// Check console settings table first, then the primary admin's preferred_language.
	if err := sdb.QueryRow(ctx, `SELECT value FROM settings WHERE key = 'default_language' LIMIT 1`).Scan(&lang); err == nil {
		if l := strings.TrimSpace(lang); l != "" && i18n.ValidCode(l) {
			return l
		}
	}
	if err := sdb.QueryRow(ctx, `SELECT COALESCE(preferred_language, '') FROM users WHERE role = 'admin' ORDER BY id ASC LIMIT 1`).Scan(&lang); err == nil {
		if l := strings.TrimSpace(lang); l != "" && i18n.ValidCode(l) {
			return l
		}
	}
	return fallback
}
