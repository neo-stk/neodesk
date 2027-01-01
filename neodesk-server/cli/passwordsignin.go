package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/files"
)

const passwordSignInUsage = "Usage: neodesk-server password-sign-in on | status"

// PasswordSignInNoticeKey is the server_config key the command leaves for
// the console: the console mails the super admins that password sign-in
// is back on, and removes the key (console/routes/settings).
const PasswordSignInNoticeKey = "password_signin_notice"

// PasswordSignIn is "password-sign-in on | status", the way back in when
// a super admin turned password sign-in off (Settings, Sign-in; A286) and
// the identity provider is down. It needs a shell on the server: it works
// on the database the server uses, found as reset-password finds it.
//
//   - on: password sign-in works again for every account. It writes an
//     audit entry (password_signin_on, "turned back on from the server's
//     command line") and leaves a note the console turns into a mail to
//     every super admin.
//   - status: prints whether password sign-in is on or off.
//
// It exits with 0 on success and 1 otherwise.
func PasswordSignIn(args []string, env Env) int {
	cwd, _ := os.Getwd()
	return passwordSignIn(args, env, resetOptions{exists: files.Exists, cwd: cwd})
}

func passwordSignIn(args []string, env Env, opts resetOptions) int {
	o, e := env.Stdout, env.Stderr
	if len(args) != 1 || (args[0] != "on" && args[0] != "status") {
		fmt.Fprintln(e, passwordSignInUsage)
		return 1
	}
	ctx := context.Background()
	opts.stderr = env.Stderr
	db, dialect, err := openServerDatabase(ctx, consoleEnv(env.Getenv), opts)
	if err != nil {
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}
	defer db.Close()
	bind := func(query string) string {
		if dialect != "postgres" {
			return query
		}
		for n := 1; strings.Contains(query, "?"); n++ {
			query = strings.Replace(query, "?", fmt.Sprintf("$%d", n), 1)
		}
		return query
	}
	var value string
	err = db.QueryRowContext(ctx, bind(`SELECT value FROM server_config WHERE key = ?`), "password_signin_off").Scan(&value)
	if err != nil && err != sql.ErrNoRows {
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}
	off := value == "true"
	if args[0] == "status" {
		if off {
			fmt.Fprintln(o, "Password sign-in is off: accounts sign in with single sign-on or a passkey.")
		} else {
			fmt.Fprintln(o, "Password sign-in is on.")
		}
		return 0
	}
	if !off {
		fmt.Fprintln(o, "Password sign-in is on already. Nothing changed.")
		return 0
	}
	who := "unknown"
	if u, err := user.Current(); err == nil && u.Username != "" {
		who = u.Username
	}
	host, _ := os.Hostname()
	now := time.Now().UnixMilli()
	for _, kv := range [][2]string{{"password_signin_off", "false"}, {PasswordSignInNoticeKey, "on:" + strconv.FormatInt(now, 10)}} {
		if _, err := db.ExecContext(ctx, bind(`INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`), kv[0], kv[1]); err != nil {
			fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
			return 1
		}
	}
	details := fmt.Sprintf("Password sign-in turned back on from the server's command line (system user %s on %s)", who, host)
	if _, err := db.ExecContext(ctx, bind(`INSERT INTO audit_log (user_id, action, details, ip_address) VALUES (NULL, ?, ?, ?)`), "password_signin_on", details, "local"); err != nil {
		fmt.Fprintf(e, "Warning: the audit entry was not written: %s\n", sqliteMessage(err))
	}
	fmt.Fprintln(o, "Password sign-in is on again. The super admins get a mail about it once the console runs.")
	return 0
}

// openServerDatabase opens the database the server uses, as
// reset-password finds it: DATABASE_URL (PostgreSQL) or the SQLite file
// of DB_PATH, KEYS_PATH, RUSTDESK_DIR or the data folder. It makes no
// database: a missing file, or a database without the server's settings,
// is an error that says where it looked.
func openServerDatabase(ctx context.Context, getenv func(string) string, opts resetOptions) (*sql.DB, string, error) {
	database := envvar.DatabaseFrom(getenv)
	if opts.stderr == nil {
		opts.stderr = os.Stderr
	}
	database.Warn(opts.stderr)
	if database.Postgres {
		u, err := url.Parse(database.DSN)
		if err != nil || u.Scheme == "" {
			return nil, "", fmt.Errorf("invalid DATABASE_URL")
		}
		cfg, err := pgx.ParseConfig(database.DSN)
		if err != nil {
			return nil, "", err
		}
		return withServerSettings(ctx, stdlib.OpenDB(*cfg), "postgres", "the one DATABASE_URL names")
	}
	dsn, err := sqlitePath(database.DSN, getenv, opts)
	if err != nil {
		return nil, "", err
	}
	if !opts.exists(dsn) {
		return nil, "", fmt.Errorf("found no database at %s. Set DB_PATH to the server's database, and run the command as a user who may open it", dsn)
	}
	db, err := openResetSQLite(ctx, dsn)
	if err != nil {
		return nil, "", err
	}
	return withServerSettings(ctx, db, "sqlite", dsn)
}

// withServerSettings answers db when it has the server_config table, and
// closes it otherwise. name is what the error calls the database.
func withServerSettings(ctx context.Context, db *sql.DB, dialect, name string) (*sql.DB, string, error) {
	var n int
	err := db.QueryRowContext(ctx, "SELECT count(*) FROM server_config").Scan(&n)
	if err == nil {
		return db, dialect, nil
	}
	_ = db.Close()
	var pgErr *pgconn.PgError
	if strings.Contains(err.Error(), "no such table") || errors.As(err, &pgErr) && pgErr.Code == "42P01" {
		err = fmt.Errorf("the database is not the server's, it has no server_config table: %s", name)
	}
	return nil, "", err
}
