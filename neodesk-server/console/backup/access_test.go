package backup

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/schema"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	gosrvdb "github.com/neodeskapp/neodesk/neodesk-server/db"
)

// longHash is a password hash of the length a real one has.
func longHash(name string) string { return name + strings.Repeat("x", 60) }

// withAccess gives an install accounts, tokens, links and sign-ins of every
// kind, all of them good. server names the install: two of them share no
// value but the numbers of the accounts.
func (in *install) withAccess(t *testing.T, server string) {
	t.Helper()
	db := in.db
	if err := schema.Ensure(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	yes, no := db.Pick("1", "TRUE"), db.Pick("0", "FALSE")
	later, laterText := int64(4102444800000), "2100-01-01 00:00:00"
	for i, name := range []string{"root", "helper", "leaver"} {
		mustExec(t, db, `INSERT INTO users (id, username, password_hash, role, credentials_changed_at) VALUES (?, ?, ?, 'super_admin', 1000)`,
			10+i, name, longHash(server+name))
	}
	for _, name := range []string{"kept", "ends"} {
		id := server + "-" + name
		mustExec(t, db, `INSERT INTO admin_tokens (public_id, token_hash, name, user_id, created_at, expires_at) VALUES (?, ?, 'n', 10, 1, ?)`, id, id, later)
		mustExec(t, db, `INSERT INTO api_keys (key_hash, name) VALUES (?, 'n')`, id)
		mustExec(t, db, `INSERT INTO device_tokens (token_hash, peer_id, status, max_uses) VALUES (?, '700100200', 'active', 0)`, id)
		mustExec(t, db, `INSERT INTO device_tokens (token_hash, peer_id, status, max_uses) VALUES (?, '', 'pending', 2)`, "enroll-"+id)
		mustExec(t, db, `INSERT INTO passkey_credentials (user_id, credential_id, rp_id, record, created_ms) VALUES (11, ?, 'r', '{}', 1)`, id)
		mustExec(t, db, `INSERT INTO relay_nodes (id, site_id, public_key) VALUES (?, 's', ?)`, id, id)
		mustExec(t, db, `INSERT INTO site_enrollment_tokens (token_hash, site_id, expires_at) VALUES (?, 's', ?)`, id, laterText)
		mustExec(t, db, `INSERT INTO organizations (id, name, slug) VALUES (?, 'o', ?)`, id, id)
		mustExec(t, db, `INSERT INTO org_users (id, org_id, username, password_hash) VALUES (?, ?, ?, 'hash')`, id, id, name)
		mustExec(t, db, `INSERT INTO org_invitations (id, org_id, token, expires_at) VALUES (?, ?, ?, ?)`, id, id, id, laterText)
		mustExec(t, db, `INSERT INTO server_config (key, value) VALUES (?, '{"uses_left":3}')`, "pairing_code_"+id)
		mustExec(t, db, `INSERT INTO server_config (key, value) VALUES (?, '{"use_count":0}')`, "gal_"+id)
	}
	mustExec(t, db, `INSERT INTO relay_nodes (id, site_id, public_key) VALUES (?, 'gone', ?)`, server+"-site", server+"-site")
	mustExec(t, db, `INSERT INTO site_enrollment_tokens (token_hash, site_id, expires_at) VALUES (?, 'gone', ?)`, server+"-site", laterText)
	mustExec(t, db, `INSERT INTO server_config (key, value) VALUES ('jwt_secret', ?)`, server+"-secret")
	for _, id := range []string{"700100200", "700100300", "700100500", "700100600"} {
		mustExec(t, db, `INSERT INTO peers (id, uuid) VALUES (?, 'u')`, id)
	}
	mustExec(t, db, `INSERT INTO password_links (token_hash, user_id, purpose, created_ms, expires_ms) VALUES (?, 11, 'reset', 1, ?)`, server, later)
	mustExec(t, db, `INSERT INTO email_changes (token_hash, user_id, new_email, created_ms, expires_ms) VALUES (?, 11, 'a@example.org', 1, ?)`, server, later)
	mustExec(t, db, `INSERT INTO panel_sessions (sid, session_json, expires_at, user_id, username, created_at, is_active) VALUES (?, '{"userId":10}', `+
		db.Pick("4102444800000", "'2100-01-01'")+`, 10, 'root', 1, `+yes+`)`, server)
	mustExec(t, db, `INSERT INTO client_sessions (token_hash, user_id, expires_at) VALUES (?, 11, ?)`, server, laterText)
	mustExec(t, db, `INSERT INTO access_tokens (token, token_hash, user_id, expires_at, revoked) VALUES (?, ?, 11, ?, `+no+`)`, server, server, laterText)
}

// endAccess ends half of what withAccess made, as the server does it, a site
// deleted with its node and its token among it, and changes the accounts:
// root has a new password, helper is disabled, leaver is gone and newer is
// there.
func (in *install) endAccess(t *testing.T, server string) {
	t.Helper()
	db, id := in.db, server+"-ends"
	yes := db.Pick("1", "TRUE")
	now := db.Pick("datetime('now')", "NOW()")
	mustExec(t, db, `UPDATE users SET password_hash = ? WHERE id = 10`, longHash("changed"))
	mustExec(t, db, `UPDATE users SET disabled = `+yes+`, username = 'helper2' WHERE id = 11`)
	mustExec(t, db, `DELETE FROM users WHERE id = 12`)
	mustExec(t, db, `INSERT INTO users (id, username, password_hash, role) VALUES (13, 'newer', ?, 'super_admin')`, longHash("newer"))
	mustExec(t, db, `INSERT INTO passkey_credentials (user_id, credential_id, rp_id, record, created_ms) VALUES (13, 'newer', 'r', '{}', 1)`)
	mustExec(t, db, `UPDATE admin_tokens SET revoked_at = 5, revoked_by = 'root', ended_at = 5 WHERE public_id = ?`, id)
	mustExec(t, db, `DELETE FROM api_keys WHERE key_hash = ?`, id)
	mustExec(t, db, `UPDATE device_tokens SET status = 'revoked', revoked_at = `+now+` WHERE token_hash = ?`, id)
	mustExec(t, db, `UPDATE device_tokens SET status = 'active', use_count = 2, peer_id = '700100300' WHERE token_hash = ?`, "enroll-"+id)
	mustExec(t, db, `DELETE FROM passkey_credentials WHERE credential_id = ?`, id)
	mustExec(t, db, `UPDATE relay_nodes SET revoked_at = `+now+` WHERE id = ?`, id)
	mustExec(t, db, `UPDATE site_enrollment_tokens SET used_at = ?, used_by_node = 'n' WHERE token_hash = ?`, "2026-12-01 00:00:00", id)
	mustExec(t, db, `DELETE FROM relay_nodes WHERE site_id = 'gone'`)
	mustExec(t, db, `DELETE FROM site_enrollment_tokens WHERE site_id = 'gone'`)
	mustExec(t, db, `DELETE FROM org_users WHERE id = ?`, id)
	mustExec(t, db, `UPDATE org_invitations SET used_at = ? WHERE id = ?`, "2026-12-01 00:00:00", id)
	mustExec(t, db, `DELETE FROM server_config WHERE key = ?`, "pairing_code_"+id)
	mustExec(t, db, `UPDATE server_config SET value = '{"use_count":1}' WHERE key = ?`, "gal_"+id)
	mustExec(t, db, `UPDATE peers SET banned = `+yes+`, ban_reason = 'lost' WHERE id = '700100300'`)
	mustExec(t, db, `UPDATE peers SET soft_deleted = `+yes+`, deleted_at = `+now+` WHERE id = '700100500'`)
	mustExec(t, db, `UPDATE peers SET disabled = `+yes+` WHERE id = '700100600'`)
	mustExec(t, db, `INSERT INTO blocklist_entries (kind, value, reason) VALUES ('id', '700100400', 'revoked')`)
}

// access says what lets somebody in: the good tokens, invites and passkeys
// without their server's name, the accounts that aren't disabled, and what
// is left of sign-ins and links.
func access(t *testing.T, db *store.DB, server string) map[string]string {
	t.Helper()
	off := db.Pick("COALESCE(%, 0) = 0", "NOT COALESCE(%, FALSE)")
	isOff := func(column string) string { return strings.Replace(off, "%", column, 1) }
	out := map[string]string{}
	for name, query := range map[string]string{
		"accounts":        `SELECT username || '=' || substr(password_hash, 1, 9) FROM users WHERE ` + isOff("disabled"),
		"org accounts":    `SELECT username FROM org_users WHERE password_hash <> ''`,
		"API tokens":      `SELECT public_id FROM admin_tokens WHERE revoked_at IS NULL`,
		"API keys":        `SELECT key_hash FROM api_keys`,
		"device tokens":   `SELECT token_hash FROM device_tokens WHERE status IN ('active', 'pending') AND (max_uses = 0 OR use_count < max_uses)`,
		"passkeys":        `SELECT credential_id FROM passkey_credentials`,
		"relay nodes":     `SELECT id FROM relay_nodes WHERE revoked_at IS NULL`,
		"node tokens":     `SELECT token_hash FROM site_enrollment_tokens WHERE used_at IS NULL`,
		"invitations":     `SELECT id FROM org_invitations WHERE used_at IS NULL`,
		"codes and links": `SELECT key || value FROM server_config WHERE key LIKE 'pairing%' OR key LIKE 'gal%'`,
		"devices":         `SELECT id FROM peers WHERE ` + isOff("banned") + ` AND ` + isOff("soft_deleted") + ` AND ` + isOff("disabled"),
		"blocked":         `SELECT value FROM blocklist_entries`,
		"sign-ins": `SELECT sid FROM panel_sessions WHERE is_active = ` + db.Pick("1", "TRUE") + ` OR session_json <> '{}'
			UNION SELECT token_hash FROM client_sessions UNION SELECT token_hash FROM password_links UNION SELECT token_hash FROM email_changes`,
	} {
		rows, err := store.ReadStrings(context.Background(), db, query)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		slices.Sort(rows)
		out[name] = strings.ReplaceAll(strings.Join(rows, " "), server+"-", "")
	}
	live, err := store.ReadStrings(context.Background(), db, `SELECT token_hash FROM access_tokens WHERE `+isOff("revoked"))
	if err != nil {
		t.Fatal(err)
	}
	out["sign-ins"] += strings.Join(live, " ")
	return out
}

func compareAccess(t *testing.T, got, want map[string]string) {
	t.Helper()
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s: %q, want %q", name, got[name], w)
		}
	}
}

func fullBackup(t *testing.T, in *install) []byte {
	t.Helper()
	if in.dialect == "sqlite" {
		mustExec(t, in.db, `PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	archive, _, err := in.service(t, "x").CreateFullBackup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return archive
}

// ended is the access after a restore on the server that ended half of it.
var ended = map[string]string{
	"org accounts":    "kept",
	"API tokens":      "kept",
	"API keys":        "kept",
	"device tokens":   "enroll-kept kept",
	"passkeys":        "kept newer",
	"relay nodes":     "kept",
	"node tokens":     "kept",
	"invitations":     "kept",
	"codes and links": `gal_ends{"use_count":1} gal_kept{"use_count":0} pairing_code_kept{"uses_left":3}`,
	"devices":         "700100200",
	"blocked":         "700100400",
	"sign-ins":        "",
}

// A restore on the server the backup was made on leaves revoked, disabled,
// removed and used what is, signs everyone out and leaves the account of the
// person who restores as it is, also one the backup doesn't know. Accounts
// deleted since are back switched off, and the result names them. The same
// backup restored again changes nothing of that.
func TestRestoreLeavesEndedAccessEnded(t *testing.T) {
	dialects(t, func(t *testing.T, dialect string) {
		for _, tc := range []struct {
			name     string
			account  int64
			accounts string
		}{
			{"by an account of the backup", 10, "root=changedxx"},
			{"by a newer account", 13, "newer=newerxxxx root=hererootx"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				in := newInstall(t, dialect)
				in.withAccess(t, "here")
				archive := fullBackup(t, in)
				in.endAccess(t, "here")
				var closed []string
				svc := in.service(t, "x")
				svc.o.SessionsEnded = func(sids []string) { closed = append(closed, sids...) }
				svc.o.Now = func() time.Time { return fixtureRestoreTime }
				res, err := svc.RestoreFullBackup(context.Background(), archive, RestoreOptions{Database: true, GoDB: true, Account: tc.account})
				if err != nil || len(res.Warnings) != 0 {
					t.Fatalf("restore: %+v %v", res, err)
				}
				want := map[string]string{}
				for k, v := range ended {
					want[k] = v
				}
				if tc.account == 10 {
					want["passkeys"] = "kept"
				}
				want["accounts"] = tc.accounts
				compareAccess(t, access(t, in.db, "here"), want)
				if !res.Access.SignedOut || !res.Access.Compared || strings.Join(res.Access.Back, ",") != "leaver" || strings.Join(res.Access.OrgBack, ",") != "ends (o)" || strings.Join(closed, ",") != "here" {
					t.Errorf("result %+v, closed %q", res.Access, closed)
				}
				res, err = svc.RestoreFullBackup(context.Background(), archive, RestoreOptions{Database: true, GoDB: true, Account: tc.account})
				if err != nil || len(res.Warnings) != 0 || len(res.Access.Back)+len(res.Access.OrgBack) != 0 {
					t.Fatalf("restore again: %+v %v", res, err)
				}
				compareAccess(t, access(t, in.db, "here"), want)
				at := "=" + strconv.FormatInt(fixtureRestoreTime.Unix(), 10)
				for _, a := range strings.Fields(tokenTimes(t, in.db)) {
					if !strings.HasSuffix(a, at) {
						t.Errorf("the tokens of %s count from before the restore", a)
					}
				}
			})
		}
	})
}

// On another server everything in the backup is good but the sign-ins: the
// accounts there have the same numbers and are somebody else. That holds
// for a backup restored in two steps too.
func TestRestoreOnAnotherServerKeepsTheAccess(t *testing.T) {
	dialects(t, func(t *testing.T, dialect string) {
		src := newInstall(t, dialect)
		src.withAccess(t, "old")
		archive := fullBackup(t, src)
		for name, steps := range map[string][]RestoreOptions{
			"at once":      {{Database: true, GoDB: true, Account: 10}},
			"in two steps": {{Database: true, Account: 10}, {GoDB: true, Account: 10}},
		} {
			t.Run(name, func(t *testing.T) {
				in := newInstall(t, dialect)
				in.withAccess(t, "new")
				mustExec(t, in.db, `UPDATE users SET disabled = `+in.db.Pick("1", "TRUE")+` WHERE id = 11`)
				for _, o := range steps {
					res, err := in.service(t, "x").RestoreFullBackup(context.Background(), archive, o)
					if err != nil || len(res.Warnings) != 0 {
						t.Fatalf("restore: %+v %v", res, err)
					}
					if !res.Access.SignedOut || res.Access.Compared || len(res.Access.Back)+len(res.Access.OrgBack) != 0 {
						t.Errorf("result %+v", res.Access)
					}
				}
				compareAccess(t, access(t, in.db, "old"), map[string]string{
					"accounts":        "helper=oldhelper leaver=oldleaver root=oldrootxx",
					"org accounts":    "ends kept",
					"API tokens":      "ends kept",
					"API keys":        "ends kept",
					"device tokens":   "enroll-ends enroll-kept ends kept",
					"passkeys":        "ends kept",
					"relay nodes":     "ends kept site",
					"node tokens":     "ends kept site",
					"invitations":     "ends kept",
					"codes and links": `gal_ends{"use_count":0} gal_kept{"use_count":0} pairing_code_ends{"uses_left":3} pairing_code_kept{"uses_left":3}`,
					"devices":         "700100200 700100300 700100500 700100600",
					"blocked":         "",
					"sign-ins":        "",
				})
			})
		}
	})
}

// What can't be read is unknown: the restore puts the table back and says
// so.
func TestRestoreGoesOnWhenATableCannotBeRead(t *testing.T) {
	rule := *accessRules["admin_tokens"]
	defer func() { accessRules["admin_tokens"] = &rule }()
	broken := rule
	broken.ended = "no_such_column IS NULL"
	accessRules["admin_tokens"] = &broken
	dialects(t, func(t *testing.T, dialect string) {
		in := newInstall(t, dialect)
		in.withAccess(t, "here")
		archive := fullBackup(t, in)
		in.endAccess(t, "here")
		res, err := in.service(t, "x").RestoreFullBackup(context.Background(), archive, RestoreOptions{Database: true, GoDB: true, Account: 10})
		if err != nil || len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "Table admin_tokens: what was revoked, disabled or used here") {
			t.Fatalf("restore: %+v %v", res, err)
		}
		compareAccess(t, access(t, in.db, "here"), map[string]string{"API tokens": "ends kept", "API keys": "kept", "sign-ins": ""})
	})
}

// Accounts of the backup stay as they are there when nothing says that they
// were deleted here: no account is here, or the accounts can't be read.
func TestRestoreLeavesAccountsOnThatNobodyDeleted(t *testing.T) {
	dialects(t, func(t *testing.T, dialect string) {
		for _, readable := range []bool{true, false} {
			in := newInstall(t, dialect)
			in.withAccess(t, "here")
			archive := fullBackup(t, in)
			if readable {
				mustExec(t, in.db, `DELETE FROM users`)
				mustExec(t, in.db, `DELETE FROM org_users`)
			} else {
				in.endAccess(t, "here")
				rule := *accessRules["users"]
				defer func() { accessRules["users"] = &rule }()
				broken := rule
				broken.flags = []string{"no_such_column"}
				accessRules["users"] = &broken
			}
			res, err := in.service(t, "x").RestoreFullBackup(context.Background(), archive, RestoreOptions{Database: true, GoDB: true, Account: 10})
			if err != nil || len(res.Access.Back)+len(res.Access.BackOn) != 0 || !res.Access.Compared {
				t.Fatalf("readable %v: %+v %v", readable, res, err)
			}
			want := map[string]string{"accounts": "helper=herehelpe leaver=hereleave root=hererootx", "org accounts": "ends kept"}
			if !readable {
				want = map[string]string{"accounts": "helper=herehelpe leaver=hereleave root=changedxx", "org accounts": "kept"}
			}
			compareAccess(t, access(t, in.db, "here"), want)
		}
	})
}

// Without an administrator who could enable them, the accounts deleted here
// come back as the backup has them, and the result names them by whether
// they can sign in.
func TestRestoreNamesTheAccountsItLeavesOn(t *testing.T) {
	dialects(t, func(t *testing.T, dialect string) {
		in := newInstall(t, dialect)
		in.withAccess(t, "here")
		mustExec(t, in.db, `UPDATE users SET disabled = `+in.db.Pick("1", "TRUE")+` WHERE id = 11`)
		archive := fullBackup(t, in)
		mustExec(t, in.db, `DELETE FROM users`)
		mustExec(t, in.db, `INSERT INTO users (id, username, password_hash, role) VALUES (13, 'newer', ?, 'server_admin')`, longHash("newer"))
		res, err := in.service(t, "x").RestoreFullBackup(context.Background(), archive, RestoreOptions{Database: true, Account: 13})
		if err != nil || strings.Join(res.Access.Back, ",") != "helper" || strings.Join(res.Access.BackOn, ",") != "leaver,root" {
			t.Fatalf("restore: %+v %v", res, err)
		}
		compareAccess(t, access(t, in.db, "here"), map[string]string{"accounts": "leaver=hereleave newer=newerxxxx root=hererootx"})
	})
}

// The notes on the email addresses of single sign-on accounts go with the
// accounts. The server's own tables leave them as they are. The accounts
// bring theirs, but for the person who restores, and on another server no
// note stays of the accounts before.
func TestSignOnNotesGoWithTheirAccounts(t *testing.T) {
	set := func(t *testing.T, in *install, value string, ids ...int64) {
		t.Helper()
		for _, id := range ids {
			mustExec(t, in.db, `DELETE FROM server_config WHERE key = ?`, gosrvdb.SignOnAddressKey(id))
			mustExec(t, in.db, `INSERT INTO server_config (key, value) VALUES (?, ?)`, gosrvdb.SignOnAddressKey(id), value)
		}
	}
	dialects(t, func(t *testing.T, dialect string) {
		ctx := context.Background()
		src := newInstall(t, dialect)
		src.withAccess(t, "here")
		set(t, src, "backup", 10, 11)
		mustExec(t, src.db, `INSERT INTO server_config (key, value) VALUES (?, 'true')`, gosrvdb.SignOnByAddressKey)
		archive := fullBackup(t, src)
		made, err := src.snapshotService(t).CreateBackup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		file, err := SnapshotJSON(made)
		if err != nil {
			t.Fatal(err)
		}
		const stay, mine, theirs = "10=now 11=now 12=now", "10=now 11=backup 12=now", "10=backup 11=backup"
		for _, c := range []struct {
			name, server string
			// parts of the archive; none is the settings file
			database, goDB bool
			want           string
		}{
			{"the server's tables", "here", false, true, stay + " by"},
			{"the accounts", "here", true, false, mine},
			{"both", "here", true, true, mine + " by"},
			{"a settings file", "here", false, false, mine},
			{"the server's tables elsewhere", "there", false, true, stay + " by"},
			{"the accounts elsewhere", "there", true, false, theirs},
			{"both elsewhere", "there", true, true, theirs + " by"},
			{"a settings file elsewhere", "there", false, false, theirs},
		} {
			t.Run(c.name, func(t *testing.T) {
				in := newInstall(t, dialect)
				in.withAccess(t, c.server)
				set(t, in, "now", 10, 11, 12)
				if c.database || c.goDB {
					if res, err := in.service(t, "x").RestoreFullBackup(ctx, archive, RestoreOptions{Database: c.database, GoDB: c.goDB, Account: 10}); err != nil || len(res.Warnings) != 0 {
						t.Fatalf("restore: %+v %v", res, err)
					}
				} else if res := in.snapshotService(t).RestoreBackup(ctx, parsedJSON(t, string(file)), SnapshotOptions{Users: true, Account: 10}); len(res.Warnings) != 0 {
					t.Fatalf("restore: %+v", res)
				}
				rows, err := store.ReadStrings(ctx, in.db, `SELECT key || '=' || value FROM server_config WHERE key LIKE 'signon%' ORDER BY key`)
				if err != nil {
					t.Fatal(err)
				}
				got := strings.NewReplacer("signon_address_", "", "signon_by_address=true", "by").Replace(strings.Join(rows, " "))
				if got != c.want {
					t.Errorf("notes %q, want %q", got, c.want)
				}
			})
		}
	})
}

// The person who restores was made anew since the backup, under another name
// and with the same link to the single sign-on's provider: their account
// stays the only one with it. Without a link of theirs the account of the
// backup comes back with its own.
func TestRestoreKeepsOneAccountPerPerson(t *testing.T) {
	dialects(t, func(t *testing.T, dialect string) {
		ctx := context.Background()
		link := func(in *install, id int64, subject string) {
			mustExec(t, in.db, `UPDATE users SET sso_issuer = 'idp', sso_subject = ? WHERE id = ?`, subject, id)
		}
		src := newInstall(t, dialect)
		src.withAccess(t, "here")
		link(src, 10, "r")
		link(src, 11, "h")
		archive := fullBackup(t, src)
		made, err := src.snapshotService(t).CreateBackup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		file, err := SnapshotJSON(made)
		if err != nil {
			t.Fatal(err)
		}
		for name, c := range map[string]struct {
			full bool
			// subject is the link of the person who restores, "" for none
			subject, want string
		}{
			"a full backup":                 {true, "h", "leaver= newer=h root=r"},
			"a settings file":               {false, "h", "leaver= newer=h root=r"},
			"a full backup, not linked":     {true, "", "helper=h leaver= newer= root=r"},
			"a settings file, not linked":   {false, "", "helper=h leaver= newer= root=r"},
			"a full backup, another person": {true, "n", "helper=h leaver= newer=n root=r"},
		} {
			t.Run(name, func(t *testing.T) {
				in := newInstall(t, dialect)
				in.withAccess(t, "here")
				mustExec(t, in.db, `DELETE FROM users WHERE id = 11`)
				mustExec(t, in.db, `INSERT INTO users (id, username, password_hash, role) VALUES (20, 'newer', ?, 'super_admin')`, longHash("newer"))
				if c.subject != "" {
					link(in, 20, c.subject)
				}
				if c.full {
					if res, err := in.service(t, "x").RestoreFullBackup(ctx, archive, RestoreOptions{Database: true, GoDB: true, Account: 20}); err != nil || len(res.Warnings) != 0 {
						t.Fatalf("restore: %+v %v", res, err)
					}
				} else if res := in.snapshotService(t).RestoreBackup(ctx, parsedJSON(t, string(file)), SnapshotOptions{Users: true, Account: 20}); len(res.Warnings) != 0 {
					t.Fatalf("restore: %+v", res)
				}
				rows, err := store.ReadStrings(ctx, in.db, `SELECT username || '=' || COALESCE(sso_subject, '') FROM users WHERE id >= 10 ORDER BY username`)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Join(rows, " "); got != c.want {
					t.Errorf("accounts %q, want %q", got, c.want)
				}
			})
		}
	})
}

// The accounts of a settings file end the sign-ins and stay disabled the
// same way.
func TestSnapshotRestoreLeavesDisabledAccountsDisabled(t *testing.T) {
	dialects(t, func(t *testing.T, dialect string) {
		ctx := context.Background()
		in := newInstall(t, dialect)
		in.withAccess(t, "here")
		svc := in.snapshotService(t)
		made, err := svc.CreateBackup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		text, err := SnapshotJSON(made)
		if err != nil {
			t.Fatal(err)
		}
		in.endAccess(t, "here")
		res := svc.RestoreBackup(ctx, parsedJSON(t, string(text)), SnapshotOptions{Users: true, Account: 10})
		if len(res.Warnings) != 0 || !res.Access.SignedOut || !res.Access.Compared || strings.Join(res.Access.Back, ",") != "leaver" {
			t.Fatalf("restore: %+v", res)
		}
		compareAccess(t, access(t, in.db, "here"), map[string]string{"accounts": "root=changedxx", "API tokens": "kept", "sign-ins": ""})
	})
}

// A server file that goes in place at the next start gets the same from
// the file it replaces, up to that start. With no file before it, or one
// that can't be read, only the sign-ins end. Accounts deleted here stay on
// when no administrator would be left to enable them.
func TestSwappedDatabaseLeavesEndedAccessEnded(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"readable", "broken", "without its administrator"} {
		t.Run(name, func(t *testing.T) {
			readable := name != "broken"
			in := newInstall(t, "sqlite")
			in.withAccess(t, "here")
			res, err := in.service(t, "x").RestoreFullBackup(ctx, olderArchive(t, fullBackup(t, in)), RestoreOptions{GoDB: true})
			if err != nil || len(res.Warnings) != 0 || !res.RequiresRestart {
				t.Fatalf("restore: %+v %v", res, err)
			}
			in.endAccess(t, "here")
			accounts := "root=hererootx"
			if name == "without its administrator" {
				mustExec(t, in.db, `DELETE FROM users WHERE id = 10`)
				accounts = "leaver=hereleave root=hererootx"
			}
			if err := in.db.Close(); err != nil {
				t.Fatal(err)
			}
			if !readable {
				if err := os.WriteFile(in.dbPath, []byte(strings.Repeat("broken", 1000)), 0o600); err != nil {
					t.Fatal(err)
				}
				_ = os.Remove(in.dbPath + "-wal")
			}
			if swapped, err := SwapInRestoredDatabase(in.dbPath); err != nil || !swapped {
				t.Fatalf("swap: %v %v", swapped, err)
			}
			for _, side := range []string{"-wal", "-shm"} {
				if _, err := os.Stat(in.dbPath + RestoredSuffix + side); err == nil {
					t.Errorf("the swap left %s", RestoredSuffix+side)
				}
			}
			db, err := store.OpenSQLite(in.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			want := map[string]string{"API tokens": "ends kept", "API keys": "ends kept", "sign-ins": "", "accounts": "helper=herehelpe leaver=hereleave root=hererootx"}
			if readable {
				want = map[string]string{"accounts": accounts}
				for k, v := range ended {
					want[k] = v
				}
				want["passkeys"] = "kept"
			}
			compareAccess(t, access(t, db, "here"), want)
		})
	}
}
