package backup

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	gosrvdb "github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A restore brings back data, not access that ended since the backup. What
// the running server knows as revoked, disabled or used stays so, and
// every sign-in ends:
//
//   - Always, also on a new server: console sessions, the apps' sign-ins
//     and the API's tokens end, and links to set a password or to change an
//     address are gone (neverRestored, endSignIns).
//   - What has ended here stays ended. It is found by its hash or random
//     id (accessRules), so on a new server there is nothing to find.
//   - Some of it ends by being removed. What the backup has and this server
//     doesn't goes again, but only when the backup was made on this server
//     (origin): on another one that would be everything.
//   - An account is found by its number, so accounts too are compared only
//     with a backup made here: disabled ones stay disabled, and the one of
//     the person who restores stays as it is (keepAccount), with its
//     password and passkeys, so that person can sign in afterwards.
//   - An account that had been deleted here comes back switched off
//     (accountsBack), and the result names it.
//   - The note on an account's email address for single sign-on goes with
//     the account (bringNotes).
//
// A table that can't be read knows nothing: the restore goes on, as a
// broken database is what people restore for, and a warning names it.

// neverRestored are the tables of sign-ins and links: a restore leaves
// their rows out and ends what is there (endSignIns).
var neverRestored = map[string]bool{
	"panel_sessions": true, "client_sessions": true, "password_links": true, "email_changes": true,
}

// credentialsChangedColumn is the column of users the API compares a
// sign-in token's time with.
const credentialsChangedColumn = "credentials_changed_at"

// accessRule says what the restored rows of a table take over from the
// rows that were there before.
type accessRule struct {
	table string
	// key are the columns that name a row
	key []string
	// rows are the rows that give access, "" for the whole table
	rows string
	// carry are the columns an ended row passes on, fill those it passes
	// on only where the backup has nothing
	carry, fill []string
	// ended is the condition of an ended row; "" passes on every row, for
	// a table whose rows count their uses
	ended string
	// flags are columns that end a row by being set, in place of ended
	flags []string
	// removed: rows here end by being removed
	removed bool
	// add: rows the backup doesn't have come back
	add bool
	// numbered: key is a number, another server's row 1 is something else
	numbered bool
}

// credentialRows are the rows of server_config that let somebody in:
// invites and pairing codes, guest links and quick support sessions.
const credentialRows = `(substr(key, 1, 13) = 'pairing_code_' OR substr(key, 1, 4) = 'gal_'
	OR substr(key, 1, 16) = 'support_session_')`

var accessRules = map[string]*accessRule{}

func init() {
	for _, r := range []accessRule{
		{table: "users", key: []string{"id"}, flags: []string{"disabled"}, carry: []string{"disabled"}, numbered: true},
		{table: "org_users", key: []string{"id"}, ended: "password_hash = ''", carry: []string{"password_hash"}},
		{table: "passkey_credentials", key: []string{"credential_id"}, removed: true},
		{table: "admin_tokens", key: []string{"public_id"}, ended: "revoked_at IS NOT NULL", carry: []string{"revoked_at", "revoked_by", "ended_at"}},
		{table: "api_keys", key: []string{"key_hash"}, removed: true},
		{table: "device_tokens", key: []string{"token_hash"}, carry: []string{"status", "revoked_at", "use_count"}, fill: []string{"peer_id"}},
		{table: "org_invitations", key: []string{"token"}, carry: []string{"used_at"}, removed: true},
		{table: "site_enrollment_tokens", key: []string{"token_hash"}, carry: []string{"used_at", "used_by_node"}, removed: true},
		{table: "relay_nodes", key: []string{"public_key"}, ended: "revoked_at IS NOT NULL", carry: []string{"revoked_at"}, removed: true},
		{table: "server_config", key: []string{"key"}, rows: credentialRows, carry: []string{"value"}, removed: true},
		{table: "peers", key: []string{"id"}, flags: []string{"banned", "soft_deleted", "disabled"},
			carry: []string{"banned", "ban_reason", "banned_at", "soft_deleted", "deleted_at", "disabled"}},
		{table: "blocklist_entries", key: []string{"kind", "value"}, carry: []string{"reason", "created_at"}, add: true},
	} {
		accessRules[r.table] = &r
	}
}

// columns are the columns a table needs for the rule.
func (r *accessRule) columns() []string { return slices.Concat(r.key, r.carry, r.fill) }

// before is the temporary table with what the server knew.
func (r *accessRule) before() string { return "access_before_" + r.table }

// sqlRunner runs statements in a transaction of the store or of a file.
type sqlRunner struct {
	query    func(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	exec     func(ctx context.Context, query string, args ...any) (sql.Result, error)
	postgres bool
}

func runnerOf(tx *store.Tx) sqlRunner {
	return sqlRunner{query: tx.Query, exec: tx.Exec, postgres: tx.Dialect() == store.Postgres}
}

func (q sqlRunner) run(ctx context.Context, statements ...string) error {
	for _, s := range statements {
		if _, err := q.exec(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

func (q sqlRunner) texts(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := q.query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s.String)
	}
	return out, rows.Err()
}

// flagged is the condition of a set flag, a number on SQLite and a boolean
// on PostgreSQL.
func (q sqlRunner) flagged(column string) string {
	if q.postgres {
		return "COALESCE(" + column + ", FALSE)"
	}
	return "COALESCE(" + column + ", 0) <> 0"
}

// note keeps what the server knows in a temporary table, before the
// restore empties the rule's one. from is "", or the name of an attached
// database with its dot.
func (r *accessRule) note(ctx context.Context, q sqlRunner, from string) error {
	ended := r.ended
	if len(r.flags) > 0 {
		set := make([]string, len(r.flags))
		for i, f := range r.flags {
			set[i] = q.flagged(f)
		}
		ended = strings.Join(set, " OR ")
	}
	if ended == "" {
		ended = "1 = 1"
	}
	where, drop := "", ""
	if r.rows != "" {
		where = " WHERE " + r.rows
	}
	if q.postgres {
		drop = "ON COMMIT DROP "
	}
	return q.run(ctx,
		`DROP TABLE IF EXISTS `+r.before(),
		`CREATE TEMP TABLE `+r.before()+` `+drop+`AS SELECT `+strings.Join(r.columns(), ", ")+
			`, CASE WHEN `+ended+` THEN 1 ELSE 0 END AS has_ended FROM `+from+r.table+where)
}

// apply gives the restored rows what note kept. here says that the backup
// was made on this server.
func (r *accessRule) apply(ctx context.Context, q sqlRunner, here bool) error {
	var same, set []string
	for _, k := range r.key {
		same = append(same, "b."+k+" = "+r.table+"."+k)
	}
	for _, c := range r.carry {
		set = append(set, c+" = b."+c)
	}
	for _, c := range r.fill {
		set = append(set, c+" = CASE WHEN COALESCE("+r.table+"."+c+", '') = '' THEN b."+c+" ELSE "+r.table+"."+c+" END")
	}
	match := strings.Join(same, " AND ")
	var statements []string
	if len(set) > 0 && (here || !r.numbered) {
		statements = append(statements, `UPDATE `+r.table+` SET `+strings.Join(set, ", ")+
			` FROM `+r.before()+` b WHERE b.has_ended = 1 AND `+match)
	}
	if r.removed && here {
		where := `NOT EXISTS (SELECT 1 FROM ` + r.before() + ` b WHERE ` + match + `)`
		if r.rows != "" {
			where = r.rows + ` AND ` + where
		}
		statements = append(statements, `DELETE FROM `+r.table+` WHERE `+where)
	}
	if r.add {
		cols := strings.Join(r.columns(), ", ")
		statements = append(statements, `INSERT INTO `+r.table+` (`+cols+`) SELECT `+cols+` FROM `+r.before()+` b
			WHERE NOT EXISTS (SELECT 1 FROM `+r.table+` WHERE `+match+`)`)
	}
	return q.run(ctx, statements...)
}

// origins are values no two servers share, for the console's tables and
// for the server's own. Their parts of a backup can come back one after
// the other, so each is compared by itself.
var origins = []struct {
	server       bool
	table, where string
	columns      []string
}{
	{table: "users", columns: []string{"id", "password_hash"}, where: "length(password_hash) >= 40"},
	{table: "admin_tokens", columns: []string{"public_id"}},
	{table: "panel_sessions", columns: []string{"sid"}},
	{server: true, table: "server_config", columns: []string{"key", "value"}, where: "key = 'jwt_secret' AND value <> ''"},
	{server: true, table: "device_tokens", columns: []string{"token_hash"}},
}

// origin says which tables of a backup were made on this server: the
// console's, the server's own.
type origin struct{ console, server bool }

func (o origin) of(table string) bool {
	if serverTables[table] {
		return o.server
	}
	return o.console
}

// originOf compares the values of origins. here and backup read them, by
// the position in origins; one that can't be read has none.
func originOf(here, backup func(i int) []string) origin {
	var out origin
	for i, o := range origins {
		if o.server && out.server || !o.server && out.console {
			continue
		}
		known := map[string]bool{}
		for _, v := range here(i) {
			known[v] = true
		}
		if len(known) > 0 && slices.ContainsFunc(backup(i), func(v string) bool { return known[v] }) {
			out.server, out.console = out.server || o.server, out.console || !o.server
		}
	}
	return out
}

// originQuery reads the values of an origin, its columns with a line break
// between them.
func originQuery(i int, from string) string {
	o := origins[i]
	parts := make([]string, len(o.columns))
	for n, c := range o.columns {
		parts[n] = "CAST(" + c + " AS TEXT)"
	}
	query := `SELECT ` + strings.Join(parts, ` || '`+"\n"+`' || `) + ` FROM ` + from + o.table
	if o.where != "" {
		query += ` WHERE ` + o.where
	}
	return query
}

// originOfDump compares a dump with the database.
func originOfDump(ctx context.Context, db *store.DB, live map[string]bool, tables any) origin {
	return originOf(func(i int) []string {
		if !live[origins[i].table] {
			return nil
		}
		values, _ := store.ReadStrings(ctx, db, originQuery(i, ""))
		return values
	}, func(i int) []string {
		rows, _ := branding.Field(tables, origins[i].table).([]any)
		values := make([]string, 0, len(rows))
		for _, row := range rows {
			parts := make([]string, len(origins[i].columns))
			for n, c := range origins[i].columns {
				parts[n] = idText(branding.Field(row, c))
			}
			values = append(values, strings.Join(parts, "\n"))
		}
		return values
	})
}

// idText is a dumped number or text as the database writes it as text.
func idText(v any) string {
	if n, ok := v.(float64); ok {
		return fmt.Sprintf("%.0f", n)
	}
	s, _ := v.(string)
	return s
}

// keepAccount makes a restore of a backup made here leave the account id
// as it is, with its passkeys and its expiry date: the person who restores
// signs in as before. An account of the backup that has its name under
// another number is left out, and so is one linked to the same person at the
// single sign-on's provider (db.SignOnLink): a person has one account.
func keepAccount(ctx context.Context, db *store.DB, jobs []*tableJob, id int64) error {
	names, err := store.ReadStrings(ctx, db, `SELECT username FROM users WHERE id = ?`, id)
	if err != nil || len(names) != 1 {
		return err
	}
	links, err := store.ReadStrings(ctx, db, `SELECT sso_issuer || CAST(? AS TEXT) || sso_subject FROM users WHERE id = ? AND sso_issuer IS NOT NULL AND sso_subject IS NOT NULL`, "\n", id)
	if err != nil {
		return err
	}
	number := fmt.Sprint(id)
	for _, j := range jobs {
		column := ""
		switch j.name {
		case "users":
			column = "id"
		case "passkey_credentials", "passkey_user_handles", "account_lifecycle":
			column = "user_id"
		default:
			continue
		}
		j.keep = column + " = " + number
		if j.name == "users" {
			j.keptNote = gosrvdb.SignOnAddressKey(id)
		}
		j.skip = func(row any) bool {
			return idText(branding.Field(row, column)) == number || column == "id" && (idText(branding.Field(row, "username")) == names[0] ||
				slices.Contains(links, idText(branding.Field(row, "sso_issuer"))+"\n"+idText(branding.Field(row, "sso_subject"))))
		}
	}
	return nil
}

// endSignIns ends every sign-in at now and removes the links to set a
// password or change an address. It returns the ids of the console
// sessions it ended. The rows of those stay: a request that still runs
// can't write an ended session back to life. moved says that the accounts
// are another server's now, whose numbers the rows don't mean. has says
// which tables there are.
func endSignIns(ctx context.Context, q sqlRunner, has func(table string) bool, now time.Time, moved bool) ([]string, error) {
	no, yes := "0", "1"
	if q.postgres {
		no, yes = "FALSE", "TRUE"
	}
	if moved && has("panel_sessions") {
		if err := q.run(ctx, `UPDATE panel_sessions SET user_id = NULL, username = NULL`); err != nil {
			return nil, fmt.Errorf("end the sessions: %w", err)
		}
	}
	var ended []string
	if has("panel_sessions") {
		var err error
		if ended, err = q.texts(ctx, `UPDATE panel_sessions SET is_active = `+no+`, ended_at = ?, end_reason = 'revoked', session_json = '{}'
			WHERE is_active = `+yes+` RETURNING sid`, now.UnixMilli()); err != nil {
			return nil, fmt.Errorf("end the sessions: %w", err)
		}
	}
	for _, s := range []struct {
		table, query string
		args         []any
	}{
		{"access_tokens", `UPDATE access_tokens SET revoked = ` + yes + ` WHERE token_kind <> 'device'`, nil},
		{"client_sessions", `DELETE FROM client_sessions`, nil},
		{"password_links", `DELETE FROM password_links`, nil},
		{"email_changes", `DELETE FROM email_changes`, nil},
		{"users", `UPDATE users SET ` + credentialsChangedColumn + ` = ?`, []any{now.Unix()}},
		{"server_config", `INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
			[]any{gosrvdb.SignInsEndedKey, fmt.Sprint(now.Unix())}},
	} {
		if !has(s.table) {
			continue
		}
		if _, err := q.exec(ctx, s.query, s.args...); err != nil {
			return nil, fmt.Errorf("end the sign-ins (%s): %w", s.table, err)
		}
	}
	return ended, nil
}

// hasSignIns says for endSignIns which tables the database has; accounts
// count only with the column their tokens end by.
func hasSignIns(ctx context.Context, db *store.DB, live map[string]bool) func(table string) bool {
	users, err := tableColumns(ctx, db, "users")
	return func(table string) bool {
		return live[table] && (table != "users" || err != nil || users[credentialsChangedColumn] != "")
	}
}

// signOnNotes are the rows of server_config with a note on the email address
// of a single sign-on account, under the account's number
// (gosrvdb.SignOnAddressKey). They belong to the accounts and not to the
// table: a restore of the server's own tables leaves them as they are, and
// one of the accounts brings theirs (bringNotes).
const (
	signOnNotePrefix = "signon_address_"
	signOnNotes      = `substr(key, 1, 15) = '` + signOnNotePrefix + `'`
	// signOnNoteMember is the note in an account of a settings file
	signOnNoteMember = "signon_address"
)

// isSignOnNote reports whether a dumped row of server_config is a note.
func isSignOnNote(row any) bool {
	key, _ := branding.Field(row, "key").(string)
	return strings.HasPrefix(key, signOnNotePrefix)
}

// notesOfDump are the notes of a dump by their key.
func notesOfDump(tables any) map[string]string {
	notes := map[string]string{}
	rows, _ := branding.Field(tables, "server_config").([]any)
	for _, row := range rows {
		if isSignOnNote(row) {
			notes[idText(branding.Field(row, "key"))] = idText(branding.Field(row, "value"))
		}
	}
	return notes
}

// notesOfUsers are the notes of the accounts of a settings file.
func notesOfUsers(users []any) map[string]string {
	notes := map[string]string{}
	for _, u := range users {
		if note, _ := branding.Field(u, signOnNoteMember).(string); note != "" {
			notes[signOnNotePrefix+idText(branding.Field(u, "id"))] = note
		}
	}
	return notes
}

// bringNotes gives the restored accounts the notes the backup has for them.
// The other notes stay with a backup made here: a note counts only while the
// account has the address it was written for. With one of another server
// they go, as the numbers are other people's. The note of the account that
// stays as it is (keepAccount) is left alone.
func (j *tableJob) bringNotes(ctx context.Context, q sqlRunner) error {
	if j.notes == nil {
		return nil
	}
	if !j.here {
		if err := q.run(ctx, `DELETE FROM server_config WHERE `+signOnNotes); err != nil {
			return fmt.Errorf("the notes on email addresses: %w", err)
		}
	}
	for key, note := range j.notes {
		if key == j.keptNote {
			continue
		}
		if _, err := q.exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, key, note); err != nil {
			return fmt.Errorf("the notes on email addresses: %w", err)
		}
	}
	return nil
}

// hasAccounts says that accountsBack knows the table.
func hasAccounts(table string) bool { return table == "users" || table == "org_users" }

// accountsBack switches off the accounts that a restore of a backup made
// here brought back, the ones deleted here since. It returns their names:
// off are switched off, on can sign in. A server account is disabled. An
// organization's account loses its password, which an administrator can set
// anew; one that is linked to a server account has none and signs in as that
// one.
//
// All of them stay as the backup has them, and go unnamed, when nothing says
// that they were deleted, as the table was empty here. Server accounts also
// stay so when no administrator is left who could enable them.
func accountsBack(ctx context.Context, q sqlRunner, table string) (off, on []string, err error) {
	before := accessRules[table].before()
	back := `NOT EXISTS (SELECT 1 FROM ` + before + ` b WHERE b.id = ` + table + `.id) AND EXISTS (SELECT 1 FROM ` + before + `)`
	if table == "org_users" {
		off, err = q.texts(ctx, `UPDATE org_users SET password_hash = '' WHERE password_hash <> '' AND `+back+`
			RETURNING username || COALESCE(' (' || (SELECT o.name FROM organizations o WHERE o.id = org_users.org_id) || ')', '')`)
		slices.Sort(off)
		return off, nil, err
	}
	yes := "1"
	if q.postgres {
		yes = "TRUE"
	}
	if err = q.run(ctx, `UPDATE users SET disabled = `+yes+` WHERE `+back+`
		AND EXISTS (SELECT 1 FROM users u JOIN `+before+` a ON a.id = u.id
			WHERE u.role IN ('super_admin', 'admin') AND NOT (`+q.flagged("u.disabled")+`))`); err != nil {
		return nil, nil, err
	}
	if off, err = q.texts(ctx, `SELECT username FROM users WHERE `+back+` AND `+q.flagged("disabled")+` ORDER BY username`); err != nil {
		return nil, nil, err
	}
	on, err = q.texts(ctx, `SELECT username FROM users WHERE `+back+` AND NOT (`+q.flagged("disabled")+`) ORDER BY username`)
	return off, on, err
}
