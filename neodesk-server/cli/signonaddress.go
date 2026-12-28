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
       neodesk-server signon-address --clear-link <account>
       neodesk-server signon-address --clear-link --all [--dry-run]

With --domain every account without an address gets NAME@<domain>. First
enter the address of everybody whose address is not NAME@<domain>: the
command leaves an account alone once it has one, and a wrong address is
changed only one account at a time. --dry-run shows the list.

An account belongs to the person who signed in to it with single sign-on,
by the provider's own id of them, until somebody enters another address.
--clear-link is for a person the provider made anew: the next one the
account's name or address fits gets it. With --all it is for a provider that
gave everybody a new id. It ends the sign-ins of the accounts.`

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
// where the server has an audit log. Entering the stored address again
// ends the sign-ins too, for a run that could not end them.
//
// "signon-address --domain <domain> [--dry-run]" does that for every
// account without an address at once, see signOnDomain.
//
// An address entered also takes the account's link to its person at the provider
// away (db.SignOnLink), --domain does not. "signon-address --clear-link
// <account>" does it without an address and ends the account's sign-ins, as
// Clear link on the account's page does, also for an account of SAML.
// "--clear-link --all [--dry-run]" does it for every account with a link.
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
	clearLink := flags.Bool("clear-link", false, "")
	all := flags.Bool("all", false, "")
	err := flags.Parse(args)
	args = flags.Args()
	forAll := *domain != "" && len(args) == 0 && !*clearLink && !*all
	allLinks := *clearLink && *all && *domain == "" && !*newDomain && len(args) == 0
	forOne := *domain == "" && !*dryRun && !*newDomain && !*all && (len(args) == 1 || len(args) == 2 && !*clearLink) && args[0] != ""
	if err != nil || !forAll && !allLinks && !forOne {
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
	if allLinks {
		return clearAllLinks(ctx, users, dialect, bind, *dryRun, o, e)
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
	if *clearLink {
		return clearOneLink(ctx, users, dialect, bind, linkedAccount{id, account}, provider, o, e)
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
	when, unlinked := "already", ""
	var cleared bool
	var noted error
	if auth.SameAddress(stored, address) {
		cleared, noted, err = linkedAccount{id, account}.clear(ctx, users, bind)
	} else {
		when = "now"
		if cleared, err = enterAddress(ctx, users, postgres, bind, id, address); err == nil {
			noted = noteSignOnAddress(ctx, users, bind, id, account, stored, address)
		}
		if noted == nil && cleared {
			noted = noteOnAccount(ctx, users, bind, id, linkCleared, "Cleared the single sign-on link of user "+account+" with the new email address")
		}
	}
	if err != nil {
		return fail(err)
	}
	sayNoted(e, noted)
	if cleared {
		unlinked = " It is no longer linked to the person who signed in to it."
	}
	// The account's sign-ins end with the old address
	if err := endSignIns(ctx, users, dialect, bind, id); err != nil {
		fmt.Fprintf(e, "%s has the email address %s %s, but its console sessions and app sign-ins were not ended: %s\nRun the command again to end them.\n", account, address, when, sqliteMessage(err))
		return 1
	}
	fmt.Fprintf(o, "%s has the email address %s %s. Its console sessions and app sign-ins were ended.%s\n", account, address, when, unlinked)
	return 0
}

// linkCleared is the audit action of a cleared link.
const linkCleared = "signon_link_cleared"

// clearLinkQuery takes the link of the account with the id away.
const clearLinkQuery = `UPDATE users SET sso_issuer = NULL, sso_subject = NULL WHERE id = ? AND sso_issuer IS NOT NULL`

// enterAddress makes address the one the account belongs to and clears its
// link, in one transaction, and reports whether there was one.
func enterAddress(ctx context.Context, users *sql.DB, postgres bool, bind func(string) string, id int64, address string) (cleared bool, err error) {
	tx, err := users.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := db.EnterSignOnAddressIn(ctx, tx, postgres, id, address); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, bind(clearLinkQuery), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, tx.Commit()
}

// sayNoted says when an audit entry could not be written.
func sayNoted(e io.Writer, err error) {
	if noSuchTable(err) {
		fmt.Fprintln(e, "This server has no audit log, so there is no entry about it.")
	} else if err != nil {
		fmt.Fprintf(e, "Warning: the audit entry was not written: %s\n", sqliteMessage(err))
	}
}

// linkedAccount is an account whose link is to be cleared.
type linkedAccount struct {
	id   int64
	name string
}

// clear takes the link of the account to its person at the provider away
// and writes the audit entry. noted is what writing it said.
func (a linkedAccount) clear(ctx context.Context, users *sql.DB, bind func(string) string) (cleared bool, noted, err error) {
	res, err := users.ExecContext(ctx, bind(clearLinkQuery), a.id)
	if err != nil {
		return false, nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, nil, err
	}
	return true, noteOnAccount(ctx, users, bind, a.id, linkCleared, "Cleared the single sign-on link of user: "+a.name), nil
}

// clearOneLink clears the link of an account and ends its sign-ins. Without
// a link it only ends them, for a run that could not.
func clearOneLink(ctx context.Context, users *sql.DB, dialect string, bind func(string) string, a linkedAccount, provider string, o, e io.Writer) int {
	cleared, noted, err := a.clear(ctx, users, bind)
	if err != nil {
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}
	sayNoted(e, noted)
	did := "is no longer linked to a person at the provider"
	if !cleared {
		if !slices.Contains([]string{db.AuthProviderOIDC, db.AuthProviderSCIM, db.AuthProviderSAML}, provider) {
			fmt.Fprintf(e, "%s is no account of single sign-on. Nothing was changed.\n", a.name)
			return 1
		}
		did = "was linked to nobody at the provider"
	}
	if err := endSignIns(ctx, users, dialect, bind, a.id); err != nil {
		fmt.Fprintf(e, "%s %s, but its console sessions and app sign-ins were not ended: %s\nRun the command again to end them.\n", a.name, did, sqliteMessage(err))
		return 1
	}
	fmt.Fprintf(o, "%s %s. Its console sessions and app sign-ins were ended.\n", a.name, did)
	return 0
}

// clearAllLinks clears the link of every account that has one and ends
// their sign-ins, one account after the other. dryRun only names them.
func clearAllLinks(ctx context.Context, users *sql.DB, dialect string, bind func(string) string, dryRun bool, o, e io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(e, "Error: %s\n", sqliteMessage(err))
		return 1
	}
	rows, err := users.QueryContext(ctx, `SELECT id, username FROM users WHERE sso_issuer IS NOT NULL ORDER BY username`)
	if err != nil {
		return fail(err)
	}
	var accounts []linkedAccount
	for rows.Next() {
		var a linkedAccount
		if err = rows.Scan(&a.id, &a.name); err != nil {
			break
		}
		accounts = append(accounts, a)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return fail(err)
	}
	if dryRun {
		for _, a := range accounts {
			fmt.Fprintln(o, a.name)
		}
		fmt.Fprintf(o, "Accounts linked to a person at the provider: %d. Nothing was changed.\n", len(accounts))
		return 0
	}
	var unnoted error
	for i, a := range accounts {
		_, noted, err := a.clear(ctx, users, bind)
		if err == nil {
			err = endSignIns(ctx, users, dialect, bind, a.id)
		}
		if err != nil {
			fmt.Fprintf(e, "Stopped at %s, account %d of %d: %s\nRun the command again with --clear-link %s, then with --clear-link --all.\n", a.name, i+1, len(accounts), sqliteMessage(err), a.name)
			return 1
		}
		if noted != nil {
			unnoted = noted
		}
	}
	sayNoted(e, unnoted)
	fmt.Fprintf(o, "Links cleared: %d. The console sessions and app sign-ins of these accounts were ended.\n", len(accounts))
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
	if from == "" {
		from = "(none)"
	}
	return noteOnAccount(ctx, users, bind, id, "email_changed", fmt.Sprintf("Changed the email address of user %s from %s to %s", account, from, to))
}

// noteOnAccount writes an audit entry about an account, with who ran the
// command.
func noteOnAccount(ctx context.Context, users interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, bind func(string) string, id int64, action, details string) error {
	who := "unknown"
	if u, err := user.Current(); err == nil && u.Username != "" {
		who = u.Username
	}
	host, _ := os.Hostname()
	details += fmt.Sprintf(" from the server's command line (system user %s on %s)", who, host)
	_, err := users.ExecContext(ctx, bind(`INSERT INTO audit_log (user_id, action, details, ip_address, target_user_id) VALUES (NULL, ?, ?, ?, ?)`), action, details, "local", id)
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
