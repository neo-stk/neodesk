package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/mail"
	"os"
	"os/user"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

const signOnAddressUsage = "Usage: neodesk-server signon-address <account> [<email address>]"

// SignOnAddress is "signon-address <account> [<email address>]": it enters
// the email address of a single sign-on account, as an administrator does
// on the People page, or prints the stored one. It is
// the way for a server without its console, and for one where nobody can
// sign in. It works on the database the server uses, found as
// reset-password finds it, and only for accounts of OpenID Connect and
// SCIM. An address another of these accounts has is refused, except for an
// account of OpenID Connect next to one of SCIM: the person signs in to the
// first.
//
// A new address ends the account's console sessions and app sign-ins and
// drops a change that waits for its link, and it writes an audit entry
// where the server has an audit log. Entering the stored address again only
// ends the sign-ins, for a run that could not end them.
//
// It exits with 0 on success and 1 otherwise.
func SignOnAddress(args []string, env Env) int {
	cwd, _ := os.Getwd()
	return signOnAddress(args, env, resetOptions{exists: func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}, cwd: cwd})
}

func signOnAddress(args []string, env Env, opts resetOptions) int {
	o, e := env.Stdout, env.Stderr
	if len(args) < 1 || len(args) > 2 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(e, signOnAddressUsage)
		return 1
	}
	fail := func(err error) int {
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}
	ctx := context.Background()
	users, dialect, err := openServerDatabase(ctx, consoleEnv(env.Getenv), opts)
	if err != nil {
		return fail(err)
	}
	defer users.Close()
	postgres := dialect == "postgres"
	bind := func(query string) string {
		if !postgres {
			return query
		}
		for n := 1; strings.Contains(query, "?"); n++ {
			query = strings.Replace(query, "?", fmt.Sprintf("$%d", n), 1)
		}
		return query
	}

	account := args[0]
	var id int64
	var provider string
	err = users.QueryRowContext(ctx, bind(`SELECT id, COALESCE(auth_provider, '') FROM users WHERE username = ?`), account).Scan(&id, &provider)
	if errors.Is(err, sql.ErrNoRows) {
		fmt.Fprintf(e, "There is no account %s.\n", account)
		return 1
	}
	if err != nil {
		return fail(err)
	}
	addresses, err := db.SignOnAddressesIn(ctx, users, postgres)
	if err != nil {
		return fail(err)
	}
	stored, ok := addresses[account]
	if !ok {
		fmt.Fprintf(e, "%s is no account of OpenID Connect or SCIM. The command is for those only.\n", account)
		return 1
	}
	if len(args) == 1 {
		if stored == "" {
			fmt.Fprintf(o, "%s has no confirmed email address.\n", account)
		} else {
			fmt.Fprintln(o, stored)
		}
		return 0
	}

	address := strings.TrimSpace(args[1])
	if parsed, err := mail.ParseAddress(address); err != nil || parsed.Address != address || parsed.Name != "" {
		fmt.Fprintf(e, "%q is no email address. Nothing was changed.\n", address)
		return 1
	}
	for _, name := range slices.Sorted(maps.Keys(addresses)) {
		if name == account || !auth.SameAddress(addresses[name], address) {
			continue
		}
		var other string
		if err := users.QueryRowContext(ctx, bind(`SELECT auth_provider FROM users WHERE username = ?`), name).Scan(&other); err != nil {
			return fail(err)
		}
		if provider != db.AuthProviderOIDC || other != db.AuthProviderSCIM {
			fmt.Fprintf(e, "%s has this email address already. Nothing was changed.\n", name)
			return 1
		}
	}
	when := "already"
	if !auth.SameAddress(stored, address) {
		when = "now"
		if err := db.EnterSignOnAddress(ctx, users, postgres, id, address); err != nil {
			return fail(err)
		}
		if err := noteSignOnAddress(ctx, users, bind, id, account, stored, address); noSuchTable(err) {
			fmt.Fprintln(e, "This server has no audit log, so there is no entry about it.")
		} else if err != nil {
			fmt.Fprintf(e, "Warning: the audit entry was not written: %s\n", sqliteMessage(err))
		}
	}
	// The account's sign-ins end with the old address
	if err := endSignIns(ctx, users, dialect, bind, id); err != nil {
		fmt.Fprintf(e, "%s has the email address %s %s, but its console sessions and app sign-ins were not ended: %s\nRun the command again to end them.\n", account, address, when, sqliteMessage(err))
		return 1
	}
	fmt.Fprintf(o, "%s has the email address %s %s. Its console sessions and app sign-ins were ended.\n", account, address, when)
	return 0
}

// noteSignOnAddress writes the audit entry about a changed address.
func noteSignOnAddress(ctx context.Context, users *sql.DB, bind func(string) string, id int64, account, from, to string) error {
	who := "unknown"
	if u, err := user.Current(); err == nil && u.Username != "" {
		who = u.Username
	}
	host, _ := os.Hostname()
	if from == "" {
		from = "(none)"
	}
	details := fmt.Sprintf("Changed the email address of user %s from %s to %s from the server's command line (system user %s on %s)", account, from, to, who, host)
	_, err := users.ExecContext(ctx, bind(`INSERT INTO audit_log (user_id, action, details, ip_address, target_user_id) VALUES (NULL, ?, ?, ?, ?)`), "email_changed", details, "local", id)
	return err
}

// endSignIns ends the account's console sessions and app sign-ins, and
// drops a change of its address that waits for its link. A server without
// its console has only some of the tables.
func endSignIns(ctx context.Context, users *sql.DB, dialect string, bind func(string) string, id int64) error {
	if err := endConsoleSessions(ctx, users, dialect, bind, id); err != nil {
		return err
	}
	revoked := "1"
	if dialect == "postgres" {
		revoked = "TRUE"
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		// Sign-ins from before this time are refused. It counts in seconds,
		// so the next one covers a sign-in of this second.
		{`UPDATE users SET credentials_changed_at = ? WHERE id = ?`, []any{time.Now().Unix() + 1, id}},
		{`UPDATE access_tokens SET revoked = ` + revoked + ` WHERE user_id = ? AND token_kind <> 'device'`, []any{id}},
		{`DELETE FROM email_changes WHERE user_id = ? AND used_ms IS NULL`, []any{id}},
	} {
		if _, err := users.ExecContext(ctx, bind(statement.query), statement.args...); err != nil && !noSuchTable(err) {
			return err
		}
	}
	return nil
}

// noSuchTable reports whether err is about a table the database lacks.
func noSuchTable(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "42P01" // undefined_table
	}
	return err != nil && strings.Contains(err.Error(), "no such table")
}
