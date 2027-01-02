package users

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/authn"
	"github.com/neo-stk/neodesk/neodesk-server/console/avatars"
	"github.com/neo-stk/neodesk/neodesk-server/console/chatstore"
	"github.com/neo-stk/neodesk/neodesk-server/console/devicefields"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/passkeys"
)

// The export of an account's personal data: one ZIP with a JSON file per
// part and README.txt that says what each holds. It holds no password or
// token hash, no authenticator secret, no recovery code, no passkey
// credential and no session id (secretColumn), and of recordings only
// what is known about them, not the media.

// person is the account an export or an erasure is about, with what
// names it in the records that stay.
type person struct {
	ID       int64
	Username string
	// GUID is what a strategy is assigned to the account by, "" for none.
	GUID        string
	Email       string
	DisplayName string
	Role        string
	Provider    string
	// err is why the display name or the guid could not be read: the export
	// and the erasure stop on it, since they would miss it.
	err error
}

// personOf reads the names of the account.
func (h *handlers) personOf(ctx context.Context, a *account) person {
	p := person{ID: a.ID.V, Username: a.username(), Email: addressOf(a), Role: a.role(), Provider: strings.ToLower(strings.TrimSpace(a.AuthProvider.Value().ToString()))}
	if p.Provider == "undefined" || p.Provider == "null" {
		p.Provider = ""
	}
	c := newColumns(h.d.Store)
	if c.has(ctx, "users", "first_name", "last_name") {
		var first, last sql.NullString
		p.err = h.d.Store.QueryRow(ctx, `SELECT first_name, last_name FROM users WHERE id = ?`, p.ID).Scan(&first, &last)
		p.DisplayName = strings.TrimSpace(strings.TrimSpace(first.String) + " " + strings.TrimSpace(last.String))
	}
	if c.has(ctx, "users", "guid") && p.err == nil {
		var guid sql.NullString
		p.err = h.d.Store.QueryRow(ctx, `SELECT guid FROM users WHERE id = ?`, p.ID).Scan(&guid)
		p.GUID = guid.String
	}
	if c.err != nil {
		p.err = c.err
	}
	return p
}

// exportFile is one file of the export.
type exportFile struct {
	name  string
	about string
	data  any
	raw   []byte
}

// exportReadme heads README.txt.
const exportReadme = `Personal data of a NeoDesk console account

This archive holds what the NeoDesk server stores about one console
account: account %d (%s), exported on %s by account %d.

Times are as the database keeps them: text in UTC, or milliseconds since
1970 (UTC) in columns ending in _ms. The archive never holds passwords,
password or token hashes, the authenticator app's secret, recovery codes,
passkey credentials or session ids, nor the media of recordings.

Files:
`

// buildExport writes the ZIP of the account's personal data. viewer is
// the account that asked for it: device fields it doesn't see are left
// out.
func (h *handlers) buildExport(ctx context.Context, p person, viewer *devicefields.Viewer, by int64, now time.Time) ([]byte, error) {
	if p.err != nil {
		return nil, p.err
	}
	c := newColumns(h.d.Store)
	files, err := h.exportFiles(ctx, c, p, viewer)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	var readme strings.Builder
	fmt.Fprintf(&readme, exportReadme, p.ID, p.Username, now.UTC().Format(time.RFC3339), by)
	for _, f := range files {
		fmt.Fprintf(&readme, "\n%s\n    %s\n", f.name, f.about)
	}
	all := append([]exportFile{{name: "README.txt", raw: []byte(strings.ReplaceAll(readme.String(), "\n", "\r\n"))}}, files...)
	for _, f := range all {
		w, err := z.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Deflate, Modified: now})
		if err != nil {
			return nil, err
		}
		body := f.raw
		if body == nil {
			body, err = json.MarshalIndent(f.data, "", "  ")
			if err != nil {
				return nil, fmt.Errorf("export %s: %w", f.name, err)
			}
			body = append(body, '\n')
		}
		if _, err := w.Write(body); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// part reads the rows of several tables into one object, by key.
type part map[string]any

func (pt part) rows(ctx context.Context, c *columns, key, table, where string, need []string, args ...any) error {
	rows, err := tableRows(ctx, c, table, where, need, args...)
	if err != nil {
		return err
	}
	pt[key] = rows
	return nil
}

func (h *handlers) exportFiles(ctx context.Context, c *columns, p person, viewer *devicefields.Viewer) ([]exportFile, error) {
	var files []exportFile
	add := func(name, about string, build func() (any, error)) error {
		data, err := build()
		if err != nil {
			return fmt.Errorf("export %s: %w", name, err)
		}
		files = append(files, exportFile{name: name, about: about, data: data})
		return nil
	}
	steps := []struct {
		name, about string
		build       func() (any, error)
	}{
		{"account.json", "The account: its profile, role, language, time zone, end date, sign-in rules, preferences and dashboards.", func() (any, error) { return h.exportAccount(ctx, c, p) }},
		{"memberships.json", "Organizations, user groups, device groups, devices given to the account one by one, console access and the devices it owns.", func() (any, error) { return h.exportMemberships(ctx, c, p) }},
		{"sign-in.json", "How the account signs in: whether it has a password, its two-factor sign-in, passkeys (names and dates), linked directory or single sign-on identity, API tokens (names and dates), client sign-ins, known browsers, sign-in attempts, password links and address changes. No secrets.", func() (any, error) { return h.exportSignIn(ctx, c, p) }},
		{"audit-log.json", "Audit log entries the account made and entries about the account.", func() (any, error) {
			return tableRows(ctx, c, "audit_log", `user_id = ? OR target_user_id = ? ORDER BY id`, []string{"user_id", "target_user_id"}, p.ID, p.ID)
		}},
		{"sessions.json", "Console sessions of the account and the remote connection sessions it ran.", func() (any, error) { return h.exportSessions(ctx, c, p) }},
		{"recordings.json", "The recordings of the sessions the account ran: device, times, length and size. Not the media.", func() (any, error) { return h.exportRecordings(ctx, p) }},
		{"tickets.json", "Tickets the account opened, was assigned or commented on, its comments and the files it attached.", func() (any, error) { return h.exportTickets(ctx, c, p) }},
		{"chat.json", "Chat conversations the account is part of with their messages, the messages it wrote in other conversations, its reactions and its own canned replies.", func() (any, error) { return h.exportChat(ctx, c, p) }},
		{"device-fields.json", "Values the account entered in device fields marked as personal data: the field, the device, the value and when it was set.", func() (any, error) { return h.exportDeviceFields(ctx, p, viewer) }},
		{"other-records.json", "Other records that name the account as the one who made, changed or handled them (saved reports, alert rules, device passwords and more), counted by table.", func() (any, error) { return h.exportOther(ctx, c, p) }},
	}
	for _, s := range steps {
		if err := add(s.name, s.about, s.build); err != nil {
			return nil, err
		}
	}
	pic, mime, err := h.picture(ctx, c, p.ID)
	if err != nil {
		return nil, fmt.Errorf("export the picture: %w", err)
	}
	if pic != nil {
		name := "picture" + pictureExt(mime)
		files = append(files, exportFile{name: name, about: "The account's profile picture.", raw: pic})
	}
	return files, nil
}

func pictureExt(mime string) string {
	mime = strings.ToLower(mime)
	if mime == "image/jpg" {
		mime = avatars.TypeJPEG
	}
	return cmp.Or(avatars.Extensions[mime], ".bin")
}

// picture is the account's profile picture and its type, nil for none.
func (h *handlers) picture(ctx context.Context, c *columns, id int64) ([]byte, string, error) {
	if !c.has(ctx, "user_avatars", "user_id", "mime_type", "data") {
		return nil, "", c.err
	}
	var data []byte
	var mime string
	err := h.d.Store.QueryRow(ctx, `SELECT data, mime_type FROM user_avatars WHERE user_id = ?`, id).Scan(&data, &mime)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	if err != nil || len(data) == 0 {
		return nil, "", err
	}
	return data, mime, nil
}

func (h *handlers) exportAccount(ctx context.Context, c *columns, p person) (any, error) {
	out := part{}
	accounts, err := tableRows(ctx, c, "users", `id = ?`, []string{"id"}, p.ID)
	if err != nil {
		return nil, err
	}
	if len(accounts) > 0 {
		out["account"] = accounts[0]
	}
	for _, t := range []struct{ key, table string }{
		{"profile", "account_profile"},
		{"end_date_and_inactivity", "account_lifecycle"},
		{"sign_in_rules", "account_security"},
		{"preferences", "user_preferences"},
		{"dashboards", "user_dashboards"},
		{"notification_reads", "notification_reads"},
	} {
		if err := out.rows(ctx, c, t.key, t.table, `user_id = ?`, []string{"user_id"}, p.ID); err != nil {
			return nil, err
		}
	}
	for _, t := range []struct{ key, table string }{
		{"maintenance_windows", "maintenance_windows"},
		{"paused_alert_rules", "maintenance_snoozes"},
	} {
		if err := out.rows(ctx, c, t.key, t.table, `created_by_id = ?`, []string{"created_by_id"}, p.ID); err != nil {
			return nil, err
		}
	}
	id := strconv.FormatInt(p.ID, 10)
	if err := out.rows(ctx, c, "desktop", "settings", `key IN (?, ?)`, []string{"key"}, "desktop_layout_"+id, "desktop_wallpaper_"+id); err != nil {
		return nil, err
	}
	return out, nil
}

func (h *handlers) exportMemberships(ctx context.Context, c *columns, p person) (any, error) {
	out := part{}
	id := strconv.FormatInt(p.ID, 10)
	steps := []struct {
		key, table, where string
		need              []string
		args              []any
	}{
		{"organizations", "org_users", `server_user_id = ?`, []string{"server_user_id"}, []any{p.ID}},
		{"user_groups", "user_groups", `id IN (SELECT user_group_id FROM user_group_members WHERE user_id = ?)`, []string{"id"}, []any{p.ID}},
		{"device_groups", "device_group_user_access", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
		{"devices_given", "user_peer_grants", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
		{"tenants", "tenant_users", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
		{"panel_access", "panel_access_policies", `subject_type = 'user' AND subject_id = ?`, []string{"subject_type", "subject_id"}, []any{id}},
		{"client_features", "client_feature_policies", `subject_type = 'user' AND subject_id = ?`, []string{"subject_type", "subject_id"}, []any{id}},
		{"strategy", "strategy_assignments", `target_type = 'user' AND target_key = ?`, []string{"target_type", "target_key"}, []any{p.GUID}},
	}
	for _, s := range steps {
		if err := out.rows(ctx, c, s.key, s.table, s.where, s.need, s.args...); err != nil {
			return nil, err
		}
	}
	// The devices that name the account as their owner
	owned := []row{}
	for _, table := range []string{"peers", "peer"} {
		rows, err := rowsOfColumns(ctx, c, table, []string{"id", "user"}, `"user" = ?`, p.Username)
		if err != nil {
			return nil, err
		}
		owned = append(owned, rows...)
	}
	out["devices_owned"] = owned
	return out, nil
}

// rowsOfColumns reads only the named columns of table.
func rowsOfColumns(ctx context.Context, c *columns, table string, cols []string, where string, args ...any) ([]row, error) {
	if !c.has(ctx, table, cols...) {
		return []row{}, c.err
	}
	quoted := make([]string, len(cols))
	for i, col := range cols {
		quoted[i] = `"` + col + `"`
	}
	out, err := readRows(ctx, c.q, `SELECT `+strings.Join(quoted, ", ")+` FROM `+table+` WHERE `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	return out, nil
}

// apiToken is an API token as the export lists it: never the token.
type apiToken struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
	ReadOnly    bool     `json:"read_only"`
	Scope       string   `json:"scope,omitempty"`
	CreatedAt   string   `json:"created_at"`
	ExpiresAt   string   `json:"expires_at,omitempty"`
	LastUsedAt  string   `json:"last_used_at,omitempty"`
	LastUsedIP  string   `json:"last_used_ip,omitempty"`
	RevokedAt   string   `json:"revoked_at,omitempty"`
}

func timeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// linkedIdentity is a directory or single sign-on identity of the account.
type linkedIdentity struct {
	Provider   string `json:"provider"`
	ExternalID string `json:"external_id,omitempty"`
}

func (h *handlers) exportSignIn(ctx context.Context, c *columns, p person) (any, error) {
	out := part{"auth_provider": p.Provider}
	acct, err := h.d.Authn.UserByID(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	passwordSet := false
	if acct != nil {
		passwordSet = !authn.IsExternalAccount(acct) && acct.PasswordHash.String != "" && acct.PasswordHash.String != "x"
	}
	out["password_set"] = passwordSet
	factors, err := h.d.Authn.SecondFactorsOf(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	keys, err := passkeys.New(h.d.Store, nil).List(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	if keys == nil {
		keys = []passkeys.Passkey{}
	}
	out["two_factor"] = map[string]any{
		"authenticator_app": factors.TOTP,
		"recovery_codes":    factors.Recovery,
		"passkeys":          keys,
	}
	linked := []linkedIdentity{}
	switch p.Provider {
	case "", "local":
	default:
		linked = append(linked, linkedIdentity{Provider: p.Provider})
	}
	scim, err := rowsOfColumns(ctx, c, "scim_users", []string{"external_id"}, `user_id = ?`, p.ID)
	if err != nil {
		return nil, err
	}
	for _, r := range scim {
		linked = append(linked, linkedIdentity{Provider: "scim", ExternalID: fmt.Sprint(r["external_id"])})
	}
	out["linked_identities"] = linked
	tokens := []apiToken{}
	if h.d.AdminTokens != nil {
		list, err := h.d.AdminTokens.List(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, t := range list {
			perms := t.Permissions
			if perms == nil {
				perms = []string{}
			}
			tokens = append(tokens, apiToken{ID: t.ID, Name: t.Name, Permissions: perms, ReadOnly: t.ReadOnly, Scope: t.Scope,
				CreatedAt: timeText(t.CreatedAt), ExpiresAt: timeText(t.ExpiresAt), LastUsedAt: timeText(t.LastUsedAt),
				LastUsedIP: t.LastUsedIP, RevokedAt: timeText(t.RevokedAt)})
		}
	}
	out["api_tokens"] = tokens
	steps := []struct {
		key, table, where string
		need              []string
		args              []any
	}{
		{"client_sign_ins", "access_tokens", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
		{"client_sessions", "client_sessions", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
		{"known_browsers", "known_browsers", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
		{"sign_in_attempts", "login_attempts", `username = ?`, []string{"username"}, []any{p.Username}},
		{"lockouts", "account_lockouts", `username = ?`, []string{"username"}, []any{p.Username}},
		{"password_links", "password_links", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
		{"email_changes", "email_changes", `user_id = ?`, []string{"user_id"}, []any{p.ID}},
	}
	for _, s := range steps {
		if err := out.rows(ctx, c, s.key, s.table, s.where, s.need, s.args...); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (h *handlers) exportSessions(ctx context.Context, c *columns, p person) (any, error) {
	out := part{}
	steps := []struct {
		key, table, where string
		need              []string
		args              []any
	}{
		{"console_sessions", "panel_sessions", `user_id = ? ORDER BY created_at`, []string{"user_id", "created_at"}, []any{p.ID}},
		{"sign_in_as", "panel_sessions", `impersonated_by = ? ORDER BY created_at`, []string{"impersonated_by", "created_at"}, []any{p.ID}},
		{"connection_sessions", "peer_connection_sessions", `username = ? ORDER BY id`, []string{"username"}, []any{p.Username}},
		{"billing_sessions", "billing_sessions", `operator_name = ?`, []string{"operator_name"}, []any{p.Username}},
	}
	for _, s := range steps {
		if err := out.rows(ctx, c, s.key, s.table, s.where, s.need, s.args...); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// exportedRecording is a recording as the export lists it.
type exportedRecording struct {
	ID         string           `json:"id"`
	DeviceID   string           `json:"device_id"`
	DeviceName string           `json:"device_name"`
	SessionID  *int64           `json:"session_id"`
	Kind       string           `json:"kind"`
	Source     string           `json:"source"`
	Mode       string           `json:"mode"`
	State      string           `json:"state"`
	StartedAt  httpx.MilliTime  `json:"started_at"`
	EndedAt    *httpx.MilliTime `json:"ended_at"`
	DurationMS int64            `json:"duration_ms"`
	Size       int64            `json:"size_bytes"`
	EndReason  string           `json:"end_reason"`
	// Held says the recording is under legal hold, HoldReason why
	Held       bool   `json:"held"`
	HoldReason string `json:"hold_reason,omitempty"`
}

func (h *handlers) exportRecordings(ctx context.Context, p person) (any, error) {
	out := []exportedRecording{}
	if h.d.Recordings == nil {
		return out, nil
	}
	list, err := h.d.Recordings.OfAccount(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	for _, r := range list {
		out = append(out, exportedRecording{ID: r.ID, DeviceID: r.DeviceID, DeviceName: r.DeviceName, SessionID: r.SessionID,
			Kind: r.Kind, Source: r.Source, Mode: r.Mode, State: r.State, StartedAt: r.StartedMS, EndedAt: r.EndedMS,
			DurationMS: r.DurationMS, Size: r.Size, EndReason: r.EndReason, Held: r.Held, HoldReason: r.HoldReason})
	}
	return out, nil
}

func (h *handlers) exportTickets(ctx context.Context, c *columns, p person) (any, error) {
	out := part{}
	where := `created_by = ? OR assigned_to = ?`
	args := []any{p.Username, p.Username}
	if c.has(ctx, "ticket_comments", "ticket_id", "author") {
		where += ` OR id IN (SELECT ticket_id FROM ticket_comments WHERE author = ?)`
		args = append(args, p.Username)
	}
	if err := out.rows(ctx, c, "tickets", "tickets", `(`+where+`) ORDER BY id`, []string{"created_by", "assigned_to"}, args...); err != nil {
		return nil, err
	}
	if err := out.rows(ctx, c, "comments", "ticket_comments", `author = ? ORDER BY id`, []string{"author"}, p.Username); err != nil {
		return nil, err
	}
	if err := out.rows(ctx, c, "attachments", "ticket_attachments", `uploaded_by = ? ORDER BY id`, []string{"uploaded_by"}, p.Username); err != nil {
		return nil, err
	}
	return out, nil
}

// conversationsOf is the condition of the chat conversations the account
// is part of: its direct conversations, the groups and teams it is a
// member of or that include one of its user groups, and the ones it made
// or was assigned.
func conversationsOf(ctx context.Context, c *columns, p person) (string, []any) {
	id := strconv.FormatInt(p.ID, 10)
	where := []string{`id LIKE ?`, `id LIKE ?`}
	args := []any{"dm:" + id + ":%", "dm:%:" + id}
	if c.has(ctx, "chat_conversations", "created_by", "assignee_id") {
		where = append(where, `created_by = ?`, `assignee_id = ?`)
		args = append(args, p.ID, p.ID)
	}
	if c.has(ctx, "chat_members", "conversation_id", "account_id") {
		where = append(where, `id IN (SELECT conversation_id FROM chat_members WHERE account_id = ?)`)
		args = append(args, p.ID)
	}
	if c.has(ctx, "chat_team_groups", "conversation_id", "group_guid") && c.has(ctx, "user_groups", "guid", "id") && c.has(ctx, "user_group_members", "user_group_id", "user_id") {
		where = append(where, `id IN (SELECT t.conversation_id FROM chat_team_groups t JOIN user_groups g ON g.guid = t.group_guid
			JOIN user_group_members m ON m.user_group_id = g.id WHERE m.user_id = ?)`)
		args = append(args, p.ID)
	}
	return strings.Join(where, " OR "), args
}

// directConversation reports whether a conversation id is a direct one of
// the account.
func directConversation(id string, account int64) bool {
	a, b, ok := chatstore.DirectPeople(id)
	return ok && (a == account || b == account)
}

// wroteMessage is the condition of the messages the account wrote.
func wroteMessage(ctx context.Context, c *columns, p person) (string, []any) {
	where := []string{`from_id = ?`}
	args := []any{"operator:" + p.Username}
	if c.has(ctx, "chat_messages", "from_kind", "from_user_id") {
		where = append(where, `(from_kind = 'user' AND from_user_id = ?)`)
		args = append(args, p.ID)
		// Rows of version 1, which name the console account only by name
		where = append(where, `(from_kind = '' AND from_id IN ('operator', 'panel') AND from_name = ?)`)
		args = append(args, p.Username)
	}
	return strings.Join(where, " OR "), args
}

func (h *handlers) exportChat(ctx context.Context, c *columns, p person) (any, error) {
	out := part{}
	convWhere, convArgs := conversationsOf(ctx, c, p)
	conversations, err := tableRows(ctx, c, "chat_conversations", `(`+convWhere+`) ORDER BY id`, []string{"id"}, convArgs...)
	if err != nil {
		return nil, err
	}
	out["conversations"] = conversations
	ids := []any{}
	for _, conv := range conversations {
		if id, ok := conv["id"].(string); ok && chatstore.KindOf(id) != chatstore.ConvSupport {
			ids = append(ids, id)
		}
	}
	msgWhere, msgArgs := wroteMessage(ctx, c, p)
	// Direct conversations by their id: a message the catch-up did not
	// see yet has no conversation row
	own := strconv.FormatInt(p.ID, 10)
	msgWhere += ` OR conversation_id LIKE ? OR conversation_id LIKE ?`
	msgArgs = append(msgArgs, "dm:"+own+":%", "dm:%:"+own)
	if len(ids) > 0 {
		msgWhere += ` OR conversation_id IN (` + strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", ") + `)`
		msgArgs = append(msgArgs, ids...)
	}
	if err := out.rows(ctx, c, "messages", "chat_messages", `(`+msgWhere+`) ORDER BY id`, []string{"from_id", "conversation_id"}, msgArgs...); err != nil {
		return nil, err
	}
	key := chatstore.User(p.ID, "").Key()
	if err := out.rows(ctx, c, "reactions", "chat_reactions", `who = ?`, []string{"who"}, key); err != nil {
		return nil, err
	}
	if err := out.rows(ctx, c, "edits", "chat_message_edits", `actor = ? ORDER BY id`, []string{"actor"}, key); err != nil {
		return nil, err
	}
	if err := out.rows(ctx, c, "canned_replies", "chat_canned", `owner_id = ?`, []string{"owner_id"}, p.ID); err != nil {
		return nil, err
	}
	return out, nil
}

// otherRecord is how many rows of a table name the account in a column.
type otherRecord struct {
	Table  string `json:"table"`
	Column string `json:"column"`
	Rows   int64  `json:"rows"`
}

func (h *handlers) exportOther(ctx context.Context, c *columns, p person) (any, error) {
	out := []otherRecord{}
	for _, ref := range allNameRefs() {
		n, err := c.count(ctx, ref.table, ref.column+` = ?`, []string{ref.column}, ref.value(p.Username))
		if err != nil {
			return nil, err
		}
		if n > 0 {
			out = append(out, otherRecord{Table: ref.table, Column: ref.column, Rows: n})
		}
	}
	// Device field values the account set last, of every field
	n, err := c.count(ctx, "device_field_values", `updated_by_id = ?`, []string{"updated_by_id"}, p.ID)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		out = append(out, otherRecord{Table: "device_field_values", Column: "updated_by_id", Rows: n})
	}
	return out, nil
}

// exportedFieldValue is a value the account entered in a device field
// marked as personal data, as the export lists it.
type exportedFieldValue struct {
	FieldKey  string `json:"field_key"`
	Label     string `json:"label"`
	DeviceID  string `json:"device_id"`
	Value     string `json:"value"`
	UpdatedMS int64  `json:"updated_ms"`
}

// exportDeviceFields lists the values the account set last of the
// personal fields the viewer sees. Values of other fields are no personal
// data: the export only counts them (other-records.json).
func (h *handlers) exportDeviceFields(ctx context.Context, p person, viewer *devicefields.Viewer) (any, error) {
	out := []exportedFieldValue{}
	if h.d.DeviceFields == nil {
		return out, nil
	}
	all, err := h.d.DeviceFields.Fields(ctx)
	if err != nil {
		return nil, err
	}
	personal := map[int64]*devicefields.Field{}
	for _, f := range devicefields.Visible(all, viewer) {
		if f.Personal {
			personal[f.ID] = f
		}
	}
	if len(personal) == 0 {
		return out, nil
	}
	rows, err := h.d.Store.Query(ctx, `SELECT field_id, device_id, value, updated_ms FROM device_field_values
		WHERE updated_by_id = ? ORDER BY device_id, field_id`, p.ID)
	if err != nil {
		return nil, fmt.Errorf("read device_field_values: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, updated int64
		var device, value string
		if err := rows.Scan(&id, &device, &value, &updated); err != nil {
			return nil, err
		}
		f := personal[id]
		if f == nil {
			continue
		}
		out = append(out, exportedFieldValue{FieldKey: f.Key, Label: f.Label, DeviceID: device, Value: f.Text(value), UpdatedMS: updated})
	}
	return out, rows.Err()
}
