package cli

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	// The SQLite driver ("sqlite")
	_ "modernc.org/sqlite"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/files"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/fixedpath"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/sqliteuri"
)

// resetUsage: neodesk.ps1 finds out by "reset-password [--reset-two-factor]"
// whether a server has that option, so it stays the first one.
const resetUsage = "Usage: neodesk-server reset-password [--reset-two-factor] [--verbose] [--existing] [username]   (the new password is the first line of standard input)"

// resetOptions are what reset-password reads besides Env. Tests replace
// them.
type resetOptions struct {
	// random is the source of the password hash's salt.
	random io.Reader
	// terminal reports whether standard input is a terminal.
	terminal func(io.Reader) bool
	// exists reports whether a path exists (the data folder search).
	exists func(string) bool
	// cwd is the working folder.
	cwd string
	// files are the credentials files of the first password and
	// /.dockerenv; nil means the real files.
	files authn.FS
	// stderr takes the warnings about the database settings; nil means
	// standard error.
	stderr io.Writer
}

// ResetPassword is "reset-password [username]", what reset-password.js
// did: it sets the password of an account, or makes an admin account of
// that name when there is none (the name is "admin" when not given), on
// the database the server and its console use: DATABASE_URL as the
// server reads it, the type from its scheme (envvar.DatabaseFrom, which
// reads DB_URL and DB_TYPE for older installs), else the SQLite file
// DB_PATH, or db_v2.sqlite3 in KEYS_PATH, RUSTDESK_DIR or the data folder.
// It reads the console's env file for
// what the environment does not set, as the script read its .env: the
// file NEODESK_ENV_FILE names (main loads it), else the .env in
// CONSOLE_DIR. A database without a users table is first set up as a
// server start sets it up.
//
// The new password is the first line of standard input, without its line
// end. It is never taken from the arguments and never printed, and a
// terminal on standard input is refused, because the password would show
// as it is typed. The script's --delete-all is not taken. The password is
// stored as the API server stores it (auth.HashPasswordFrom, PBKDF2), so
// both sign-ins take it and neither replaces the hash.
//
// With --reset-two-factor it also turns the account's two-factor sign-in
// off and deletes its secret and recovery codes, as the console's reset
// does: the way back in for an install whose only admin lost both the
// authenticator and the recovery codes. Where two-factor sign-in is
// required, the account sets it up again at its next sign-in.
//
// An account of a directory or single sign-on never signs in with a
// password of its own, so it gets none: without --reset-two-factor the
// command changes nothing and exits with 1.
//
// With --existing it makes no account: when there is none of that name it
// changes nothing and exits with 4, so that the caller can ask first.
//
// It prints one line for the account (updated or created) and exits with
// 0 when the password was set and 1 otherwise. The database it used is
// printed when the run fails, and with --verbose also the hash's type and
// length. Once the password is set, the credentials file with the
// account's first password is removed as the console's password change
// removes it (removeFirstPassword), and the output names it.
func ResetPassword(args []string, env Env) int {
	cwd, _ := os.Getwd()
	return resetPassword(args, env, resetOptions{
		random:   rand.Reader,
		terminal: isTerminal,
		exists:   files.Exists,
		cwd:      cwd,
	})
}

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func resetPassword(args []string, env Env, opts resetOptions) (status int) {
	o, e := env.Stdout, env.Stderr
	// The database's line: printed when the run fails, or with --verbose
	dbLine := ""
	defer func() {
		if status != 0 && dbLine != "" {
			fmt.Fprint(o, dbLine)
		}
	}()
	usage := func(hint string) int {
		fmt.Fprintln(e, resetUsage)
		if hint != "" {
			fmt.Fprintln(e, hint)
		}
		return 1
	}
	getenv := consoleEnv(env.Getenv)

	username := "admin"
	resetTwoFactor, verbose, existing := false, false, false
	var names []string
	for _, a := range args {
		switch a {
		case "--reset-two-factor", "-reset-two-factor":
			resetTwoFactor = true
		case "--verbose", "-verbose", "-v":
			verbose = true
		case "--existing", "-existing":
			existing = true
		default:
			names = append(names, a)
		}
	}
	switch {
	case len(names) > 1:
		return usage("The password is read from standard input, not from the arguments.")
	case len(names) == 1 && strings.HasPrefix(names[0], "-"):
		return usage("")
	case len(names) == 1 && names[0] != "":
		username = names[0]
	}
	if opts.terminal(env.Stdin) {
		return usage(`Pipe it in, for example: printf '%s\n' "$PASSWORD" | neodesk-server reset-password admin`)
	}
	password, ok, err := firstLine(env.Stdin)
	if err != nil {
		fmt.Fprintf(e, "Error: %v\n", err)
		return 1
	}
	if !ok {
		return usage("")
	}
	// The password rule of every path (auth.CheckNewPassword), checked
	// before the database is opened, so a refused password leaves nothing
	// behind
	if err := auth.CheckNewPassword(password); err != nil {
		fmt.Fprintln(e, err.Error())
		return 1
	}

	ctx := context.Background()
	var users *sql.DB
	// The database is the one the server opens, then the console's keys
	dialect, dsn := "sqlite", ""
	database := envvar.DatabaseFrom(getenv)
	database.Warn(e)
	dbType := strings.ToLower(orElse(getenv("DB_TYPE"), "sqlite"))
	switch {
	case database.Postgres:
		dialect, dsn = "postgres", database.DSN
	case database.DSN == "" && (dbType == "postgres" || dbType == "postgresql"):
		fmt.Fprintln(e, "DB_TYPE=postgres but DATABASE_URL is not set")
		return 1
	}
	if dialect == "postgres" {
		u, err := url.Parse(dsn)
		if err != nil || u.Scheme == "" {
			fmt.Fprintln(e, "Error: Invalid URL")
			return 1
		}
		host := u.Hostname()
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		dbLine = fmt.Sprintf("Auth database (PostgreSQL): %s\n", host)
		cfg, err := pgx.ParseConfig(dsn)
		if err != nil {
			fmt.Fprintf(e, "Error: %v\n", err)
			return 1
		}
		users = stdlib.OpenDB(*cfg)
	} else {
		if dsn, err = sqlitePath(database.DSN, getenv, opts); err != nil {
			fmt.Fprintf(e, "Error: %v\n", err)
			return 1
		}
		dbLine = fmt.Sprintf("Auth database (SQLite): %s\n", dsn)
		if !opts.exists(filepath.Dir(dsn)) {
			fmt.Fprintln(e, "Error: Cannot open database because the directory does not exist")
			return 1
		}
		users, err = openResetSQLite(ctx, dsn)
		if err != nil {
			fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
			return 1
		}
	}
	defer users.Close()
	if verbose {
		fmt.Fprint(o, dbLine)
		dbLine = ""
	}

	// A database without accounts is set up as a server start sets it up,
	// so the console finds the users table it makes itself
	hasUsers, err := hasUsersTable(ctx, users, dialect)
	if err == nil && !hasUsers {
		err = migrateLikeTheServer(ctx, dsn)
	}
	if err != nil {
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}

	hash, err := auth.HashPasswordFrom(opts.random, auth.PasswordIterations, password)
	if err != nil {
		fmt.Fprintf(e, "Error: %v\n", err)
		return 1
	}
	if valid, err := authn.CheckPassword(ctx, password, hash); err != nil || !valid {
		fmt.Fprintln(e, "CRITICAL: password hash self-test failed! The generated hash cannot verify the password.")
		return 1
	}

	bind := func(query string) string {
		if dialect != "postgres" {
			return query
		}
		for n := 1; strings.Contains(query, "?"); n++ {
			query = strings.Replace(query, "?", fmt.Sprintf("$%d", n), 1)
		}
		return query
	}
	var id any
	provider := ""
	err = users.QueryRowContext(ctx, bind("SELECT id FROM users WHERE username = ?"), username).Scan(&id)
	if err == nil {
		provider, err = providerOf(ctx, users, bind, id)
	}
	switch {
	case err == nil && provider != "":
		if !resetTwoFactor {
			fmt.Fprintf(e, "%s signs in with %s, so a password set here would not sign it in. Nothing was changed.\n", username, provider)
			fmt.Fprintf(e, "To get in without it, make a new administrator with a name no account has: printf '%%s\\n' \"$PASSWORD\" | neodesk-server reset-password rescue\n"+
				"If password sign-in is off, turn it on first: neodesk-server password-sign-in on\n")
			return 1
		}
		if err := endConsoleSessions(ctx, users, dialect, bind, id); err != nil {
			fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
			return 1
		}
		if err := turnOffTwoFactor(ctx, users, dialect, bind, id); err != nil {
			fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
			return 1
		}
		fmt.Fprintf(o, "Two-factor sign-in turned off for %s; its console sessions were signed out. It signs in with %s, so no password was set.\n", username, provider)
		return 0
	case err == nil:
		if _, err := users.ExecContext(ctx, bind("UPDATE users SET password_hash = ? WHERE username = ?"), hash, username); err != nil {
			fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
			return 1
		}
		// Whoever held the old password is signed out of the console
		// everywhere, as a reset in the console does (A239)
		if err := endConsoleSessions(ctx, users, dialect, bind, id); err != nil {
			fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
			return 1
		}
		twoFactor := ""
		if resetTwoFactor {
			if err := turnOffTwoFactor(ctx, users, dialect, bind, id); err != nil {
				fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
				return 1
			}
			twoFactor = " and two-factor sign-in turned off"
		}
		fmt.Fprintf(o, "Password updated%s for %s; its console sessions were signed out.\n", twoFactor, username)
	case errors.Is(err, sql.ErrNoRows) && existing:
		fmt.Fprintf(e, "There is no account %s. Nothing was changed.\n", username)
		return 4
	case errors.Is(err, sql.ErrNoRows):
		if _, err := users.ExecContext(ctx, bind("INSERT INTO users (username, password_hash, role) VALUES (?, ?, ?)"), username, hash, "admin"); err != nil {
			fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
			return 1
		}
		fmt.Fprintf(o, "Created admin user: %s\n", username)
	default:
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}
	if verbose {
		fmt.Fprintf(o, "Hash type: pbkdf2-sha256, length: %d\n", len(hash))
	}
	if err := users.Close(); err != nil {
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}
	removeFirstPassword(env, getenv, opts, username)
	return 0
}

// providerOf names what an account of a directory or single sign-on signs
// in with, "" for one with a password of its own. A users table without
// the column has only those.
func providerOf(ctx context.Context, users *sql.DB, bind func(string) string, id any) (string, error) {
	var provider sql.NullString
	err := users.QueryRowContext(ctx, bind("SELECT auth_provider FROM users WHERE id = ?"), id).Scan(&provider)
	if err != nil && (strings.Contains(err.Error(), "no such column") || strings.Contains(err.Error(), "does not exist")) {
		return "", nil
	}
	switch p := strings.ToLower(strings.TrimSpace(provider.String)); {
	case err != nil:
		return "", err
	case p == "" || p == db.AuthProviderLocal:
		return "", nil
	case p == "ldap":
		return "LDAP", nil
	default:
		return "single sign-on", nil
	}
}

// removeFirstPassword removes the first password of the account whose
// password was just set, where the console looks for it and as its
// password change does (authn.RemoveFirstPassword): the password in the
// file signs nobody in any more. A file it may not remove is named on
// standard error with the command that removes it; the password is set
// all the same.
func removeFirstPassword(env Env, getenv func(string) string, opts resetOptions, username string) {
	files := opts.files
	if files == nil {
		files = authn.OSFS
	}
	dataDir, keysPath := getenv("DATA_DIR"), getenv("KEYS_PATH")
	if cfg, err := consoleconfig.Load(getenv); err == nil {
		dataDir, keysPath = cfg.DataDir, cfg.KeysPath
	}
	now := time.Now
	if env.Now != nil {
		now = env.Now
	}
	set := authn.SettingsFromEnv(getenv, dataDir, keysPath)
	docker := envvar.SwitchOr(getenv("DOCKER"), false) || env.GOOS != "windows" && files.Exists("/.dockerenv")
	for _, f := range authn.RemoveFirstPassword(files, set, username, now(), "after a password reset") {
		switch {
		case f.Unread:
			fmt.Fprintf(env.Stderr, "Could not read %s, which may hold the first password of %s: %v\n", f.Path, username, f.Err)
			fmt.Fprintln(env.Stderr, "That password no longer signs in. "+removeCommand(f.Path, env.GOOS, docker))
			continue
		case f.Err != nil:
			fmt.Fprintf(env.Stderr, "The first password of %s in %s no longer signs in, but it could not be removed: %v\n",
				username, f.Path, f.Err)
			fmt.Fprintln(env.Stderr, removeCommand(f.Path, env.GOOS, docker))
			continue
		}
		fmt.Fprintf(env.Stdout, "Removed the first password of %s: %s\n", username, f.Path)
		if f.NoteErr != nil {
			fmt.Fprintf(env.Stderr, "Could not leave a note in %s: %v\n", filepath.Dir(f.Path), f.NoteErr)
		}
	}
}

// removeCommand names the command that removes path: in the container as
// the user neodesk, which owns the data, on Windows from an administrator's
// PowerShell, else with sudo.
func removeCommand(path, goos string, docker bool) string {
	switch {
	case docker:
		return "Remove it on the Docker host, as the user neodesk: docker compose exec -u neodesk neodesk rm " + path
	case goos == "windows":
		return "Remove it from a PowerShell run as administrator: Remove-Item -LiteralPath '" + path + "'"
	default:
		return "Remove it as root: sudo rm " + path
	}
}

// consoleEnv reads the environment and, for what it does not set, the
// console's env file: NEODESK_ENV_FILE when set (main has loaded it
// already), else the .env in the console's folder, read with the loader's
// rule (the first value of a key that is not empty).
func consoleEnv(getenv func(string) string) func(string) string {
	if getenv("NEODESK_ENV_FILE") != "" {
		return getenv
	}
	cfg, err := consoleconfig.Load(getenv)
	if err != nil {
		return getenv
	}
	raw, err := os.ReadFile(cfg.EnvPath)
	if err != nil {
		return getenv
	}
	file := map[string]string{}
	for _, line := range serverinfo.ParseEnvLines(httpx.DecodeUTF8(raw)).Entries {
		if line.Type == serverinfo.EnvPair && file[line.Key] == "" {
			file[line.Key] = line.Value
		}
	}
	return func(key string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return file[key]
	}
}

// firstLine reads the first line of r without its line end, and without the
// byte order mark Windows PowerShell puts in front when its console is in
// UTF-8: it can't be typed at a sign-in. ok is false when r has nothing at
// all.
func firstLine(r io.Reader) (line string, ok bool, err error) {
	reader := bufio.NewReader(io.LimitReader(r, 1<<20))
	text, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", false, fmt.Errorf("read the password: %w", err)
	}
	if text == "" {
		return "", false, nil
	}
	text = strings.TrimPrefix(text, "\uFEFF")
	text = strings.TrimSuffix(text, "\n")
	text = strings.TrimSuffix(text, "\r")
	// What is no UTF-8 reached the script as U+FFFD
	return httpx.DecodeUTF8([]byte(text)), true, nil
}

// sqlitePath is the SQLite file of the server and the console: the one the
// environment names (envvar.DatabaseFrom), else DB_PATH, else
// db_v2.sqlite3 in KEYS_PATH, RUSTDESK_DIR or the data folder.
func sqlitePath(named string, getenv func(string) string, opts resetOptions) (string, error) {
	if p := orElse(named, getenv("DB_PATH")); p != "" {
		return p, nil
	}
	dir := orElse(orElse(getenv("KEYS_PATH"), getenv("RUSTDESK_DIR")), getenv("DATA_DIR"))
	if dir == "" {
		var err error
		if dir, err = findDataDir(getenv, opts); err != nil {
			return "", err
		}
	}
	return filepath.Join(dir, "db_v2.sqlite3"), nil
}

// usable is fixedpath.Usable. Tests replace it.
var usable = fixedpath.Usable

// findDataDir is the script's search for a data folder: the first of these
// that exists, else data in the working folder. The Windows names are
// looked up as they are on every system. When the database in one of them
// may not be used (fixedpath), the search ends there: the next folder
// would hold another one than the server's.
func findDataDir(getenv func(string) string, opts resetOptions) (string, error) {
	if p := getenv("RUSTDESK_DATA"); p != "" && opts.exists(p) {
		return p, nil
	}
	for _, p := range []string{
		`C:\NeoDeskConsole\data`,
		`C:\NeoDesk\NeoDeskConsole\data`,
		`C:\NeoDesk\data`,
		"/opt/NeoDeskConsole/data",
		"/opt/neodesk/data",
		"/opt/rustdesk",
		"/var/lib/rustdesk",
		`C:\RustDesk`,
	} {
		if !opts.exists(p) {
			continue
		}
		used := p
		if db := filepath.Join(p, "db_v2.sqlite3"); opts.exists(db) {
			used = db
		}
		if usable(used, "DATA_DIR") {
			return p, nil
		}
		// A Linux name is nothing on Windows
		if !strings.HasPrefix(p, "/") {
			return "", fmt.Errorf("%s is not used, and no other folder is tried. Set DATA_DIR to the folder of the server's database and start the command again", p)
		}
	}
	return filepath.Join(opts.cwd, "data"), nil
}

func openResetSQLite(ctx context.Context, path string) (*sql.DB, error) {
	sdb, err := sql.Open("sqlite", sqliteuri.File(path, "_pragma=busy_timeout(5000)"))
	if err != nil {
		return nil, err
	}
	sdb.SetMaxOpenConns(1)
	if _, err := sdb.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
		_ = sdb.Close()
		return nil, err
	}
	return sdb, nil
}

// hasUsersTable reports whether the database has a users table.
func hasUsersTable(ctx context.Context, users *sql.DB, dialect string) (bool, error) {
	if dialect == "postgres" {
		var name sql.NullString
		if err := users.QueryRowContext(ctx, "SELECT to_regclass('users')::text").Scan(&name); err != nil {
			return false, err
		}
		return name.Valid, nil
	}
	var n int
	if err := users.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'users'").Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// migrateLikeTheServer sets the database dsn up as a server start does:
// the signal server's tables first, then the console's.
func migrateLikeTheServer(ctx context.Context, dsn string) error {
	database, err := db.Open(dsn)
	if err != nil {
		return err
	}
	defer database.Close()
	if err := database.Migrate(); err != nil {
		return fmt.Errorf("server schema: %w", err)
	}
	var console *store.DB
	if pg, ok := database.(*db.PostgresDB); ok {
		console = store.OpenPostgres(pg.Pool())
	} else if console, err = store.OpenSQLite(dsn); err != nil {
		return err
	}
	defer console.Close()
	return console.Migrate(ctx)
}

// sqliteCode is the " (26)" the SQLite driver puts after a message;
// better-sqlite3 gave the message alone.
var sqliteCode = regexp.MustCompile(` \(\d+\)$`)

func sqliteMessage(err error) string { return sqliteCode.ReplaceAllString(err.Error(), "") }

func orElse(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// endConsoleSessions ends the account's live console sessions (the
// panel_sessions rows the console keeps) with the reason "revoked". A
// database without the table has none.
func endConsoleSessions(ctx context.Context, db *sql.DB, dialect string, bind func(string) string, id any) error {
	active, inactive := "1", "0"
	if dialect == "postgres" {
		active, inactive = "TRUE", "FALSE"
	}
	_, err := db.ExecContext(ctx, bind("UPDATE panel_sessions SET is_active = "+inactive+
		", ended_at = ?, end_reason = 'revoked', session_json = '{}' WHERE user_id = ? AND is_active = "+active),
		time.Now().UnixMilli(), id)
	if err != nil && (strings.Contains(err.Error(), "no such table") || strings.Contains(err.Error(), "does not exist")) {
		return nil
	}
	return err
}

// turnOffTwoFactor turns the account's two-factor sign-in off and deletes
// its secret, recovery codes and passkeys, as the console's reset does
// (authn.DisableTOTP, passkeys.RemoveAll). The account's sessions end with
// the password reset.
func turnOffTwoFactor(ctx context.Context, db *sql.DB, dialect string, bind func(string) string, id any) error {
	off := "0"
	if dialect == "postgres" {
		off = "FALSE"
	}
	if _, err := db.ExecContext(ctx, bind("UPDATE users SET totp_enabled = "+off+", totp_secret = '', totp_recovery_codes = NULL WHERE id = ?"), id); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, bind("DELETE FROM passkey_credentials WHERE user_id = ?"), id)
	if err != nil && (strings.Contains(err.Error(), "no such table") || strings.Contains(err.Error(), "does not exist")) {
		return nil
	}
	return err
}
