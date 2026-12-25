package cli

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/mail"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

const signOnAddressUsage = `Usage: neodesk-server signon-address <account> [<email address>]
       neodesk-server signon-address --domain <domain> --dry-run
       neodesk-server signon-address --domain <domain>

With --domain every account without an address gets NAME@<domain>. First
enter the address of everybody whose address is not NAME@<domain>: the
command leaves an account alone once it has one, and a wrong address is
changed only one account at a time. --dry-run shows the list.`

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
// "signon-address --domain <domain> [--dry-run]" does that for every
// account without an address at once, see signOnDomain.
//
// It exits with 0 on success and 1 otherwise, also when --domain had to
// skip an account.
func SignOnAddress(args []string, env Env) int {
	cwd, _ := os.Getwd()
	return signOnAddress(args, env, resetOptions{exists: func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}, cwd: cwd})
}

func signOnAddress(args []string, env Env, opts resetOptions) int {
	o, e := env.Stdout, env.Stderr
	flags := flag.NewFlagSet("signon-address", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	domain := flags.String("domain", "", "")
	dryRun := flags.Bool("dry-run", false, "")
	newDomain := flags.Bool("new-domain", false, "")
	err := flags.Parse(args)
	args = flags.Args()
	forAll := *domain != "" && len(args) == 0
	forOne := *domain == "" && !*dryRun && !*newDomain && (len(args) == 1 || len(args) == 2) && args[0] != ""
	if err != nil || !forAll && !forOne {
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
	if forAll {
		skipped, err := signOnDomain(ctx, users, postgres, bind, strings.ToLower(strings.TrimSpace(*domain)), *newDomain, *dryRun, o)
		if changedMeanwhile(err) {
			fmt.Fprintln(e, "The database changed meanwhile, nothing was entered. Run the command again.")
			return 1
		}
		if err != nil {
			return fail(err)
		}
		if skipped > 0 {
			return 1
		}
		return 0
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
	if !isAddress(address) {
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

// isAddress reports whether address is a bare email address.
func isAddress(address string) bool {
	parsed, err := mail.ParseAddress(address)
	return err == nil && parsed.Address == address && parsed.Name == ""
}

// domainOf returns the domain of an address in lower case.
func domainOf(address string) string {
	return strings.ToLower(strings.TrimSpace(address[strings.LastIndex(address, "@")+1:]))
}

// changedMeanwhile reports whether err ended a transaction because another
// one changed or holds the database.
func changedMeanwhile(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "40001" // serialization_failure
	}
	return err != nil && strings.Contains(err.Error(), "database is locked")
}

// signOnDomain enters an address on every account of OpenID Connect or SCIM
// that has none: the account's name when it is an address of the domain,
// else NAME@domain. An account with any address stays as it is, and one
// whose new address another account has or would get is skipped, except for
// an account of OpenID Connect next to one of SCIM. No sign-in ends,
// because no address changes hands.
//
// When other accounts have addresses and none is of the domain, it is taken
// for a slip and refused, unless newDomain is set: a wrong domain can't be
// corrected by another run.
//
// All addresses are entered, each with its audit entry, or none. dryRun
// only prints them. It returns how many accounts were skipped.
func signOnDomain(ctx context.Context, users *sql.DB, postgres bool, bind func(string) string, domain string, newDomain, dryRun bool, o io.Writer) (skipped int, err error) {
	if !isAddress("name@" + domain) {
		return 0, fmt.Errorf("%q is no mail domain. Nothing was changed", domain)
	}
	_, err = users.ExecContext(ctx, `SELECT 1 FROM audit_log WHERE 1 = 0`)
	audited := !noSuchTable(err)
	if err != nil && audited {
		return 0, err
	}
	// An address a sign-in stores meanwhile makes this fail, not disappear
	tx, err := users.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	accounts, err := db.SignOnAccounts(ctx, tx, postgres)
	if err != nil {
		return 0, err
	}

	planned := make([]string, len(accounts))
	known := map[string]bool{}
	for i, a := range accounts {
		if a.Address != "" {
			known[domainOf(a.Address)] = true
		}
		if a.Address != "" || a.Unconfirmed {
			continue
		}
		address := a.Name
		if !strings.Contains(address, "@") {
			address += "@" + domain
		}
		if isAddress(address) && domainOf(address) == domain {
			planned[i] = address
		}
	}
	if len(known) > 0 && !known[domain] && !newDomain {
		return 0, fmt.Errorf("no account has an address at %s yet, the others are at %q. Nothing was changed. If it is right, add --new-domain", domain, slices.Sorted(maps.Keys(known)))
	}
	var list strings.Builder
	entered := 0
	for i, a := range accounts {
		if a.Address != "" {
			continue
		}
		why := ""
		switch {
		case a.Unconfirmed:
			why = "it has an address the provider did not confirm"
		case planned[i] == "":
			why = "its name gives no address of " + domain
		}
		for j, b := range accounts {
			if why != "" || i == j {
				continue
			}
			switch {
			case auth.SameAddress(b.Address, planned[i]) && (a.Provider != db.AuthProviderOIDC || b.Provider != db.AuthProviderSCIM):
				why = fmt.Sprintf("%q has the address %s", b.Name, planned[i])
			case auth.SameAddress(planned[j], planned[i]) && a.Provider == b.Provider:
				why = fmt.Sprintf("%q would get the address %s too", b.Name, planned[i])
			}
		}
		name := strconv.Quote(a.Name)
		if a.Disabled {
			name += " (disabled)"
		}
		if why != "" {
			skipped++
			fmt.Fprintf(&list, "%s: skipped, %s\n", name, why)
			continue
		}
		entered++
		fmt.Fprintf(&list, "%s: %s\n", name, planned[i])
		if dryRun {
			continue
		}
		if err := db.EnterSignOnAddressIn(ctx, tx, postgres, a.ID, planned[i]); err != nil {
			return 0, err
		}
		if audited {
			if err := noteSignOnAddress(ctx, tx, bind, a.ID, a.Name, "", planned[i]); err != nil {
				return 0, err
			}
		}
	}
	if dryRun {
		fmt.Fprintf(o, "%sTo enter: %d at %s. To skip: %d. Nothing was changed.\n", list.String(), entered, domain, skipped)
		return skipped, nil
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	fmt.Fprintf(o, "%sEntered: %d at %s. Skipped: %d. A wrong address is changed with \"signon-address ACCOUNT ADDRESS\".\n", list.String(), entered, domain, skipped)
	if !audited {
		fmt.Fprintln(o, "This server has no audit log, so there is no entry about it.")
	}
	return skipped, nil
}

// noteSignOnAddress writes the audit entry about a changed address.
func noteSignOnAddress(ctx context.Context, users interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, bind func(string) string, id int64, account, from, to string) error {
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
