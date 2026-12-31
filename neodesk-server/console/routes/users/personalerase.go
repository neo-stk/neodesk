package users

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	serveraudit "github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/chatstore"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The erasure of an account's personal data: the account goes as a
// delete takes it (deletion.go), and in the records that stay the person
// is removed or made anonymous.
//
//   - Audit log: entries keep the event, the time, the target and the
//     details, but lose the person as the one who acted and as the one
//     they are about (user_id, target_user_id), the address of the
//     entries the person made, and the person's name, display name and
//     email address in the details.
//   - Tickets and chat: the text stays, the author becomes erasedName.
//     The person's own direct conversations of Team chat go with their
//     messages and files; support conversations stay. Reactions, read
//     marks, memberships and the person's own canned replies go.
//   - Console and connection sessions: they stay without the name, the
//     user ID and the address.
//   - Sign-in methods (API tokens, client sign-ins, linked identities and
//     what the delete takes), preferences, dashboards and per-account
//     settings go.
//   - Other records that name the person as the one who made, changed or
//     handled them (nameRefs), or as connected when a computer's server was
//     allowed or withdrawn, name erasedName instead. Device field values
//     the person set stay, set by no one (updated_by_id).
//
// Recordings of the sessions the person ran are deleted or kept without
// the name, as the admin chose (recordingChoice); one under legal hold
// stops the erasure before anything changes.

// erased are the counts of what an erasure changed, for the answer.
type erased struct {
	AuditEntries   int64 `json:"audit_entries"`
	Tickets        int64 `json:"tickets"`
	TicketComments int64 `json:"ticket_comments"`
	ChatMessages   int64 `json:"chat_messages"`
	DirectChats    int64 `json:"direct_conversations"`
	Sessions       int64 `json:"sessions"`
	SignInMethods  int64 `json:"sign_in_methods"`
	OtherRecords   int64 `json:"other_records"`
	// Recordings deleted or kept without the name
	RecordingsDeleted int64 `json:"recordings_deleted"`
	RecordingsKept    int64 `json:"recordings_kept"`
}

// nameMatcher finds the person's names in free text: whole names only,
// so "ann" in "annual" and in "ann.lee" stays, in any case.
type nameMatcher struct{ res []*regexp.Regexp }

// nameChar is a character of a username or an address, and nameJoint one
// that stands between two of them. At the edge of a name a joint belongs to
// the sentence ("Asked ann.", "@ann"), unless another name character
// follows it.
const (
	nameChar  = `A-Za-z0-9_`
	nameJoint = `.@+-`
)

func newNameMatcher(names ...string) nameMatcher {
	var m nameMatcher
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		key := strings.ToLower(n)
		if len(n) < 2 || seen[key] {
			continue
		}
		seen[key] = true
		m.res = append(m.res, regexp.MustCompile(`(?i)(^|[^`+nameChar+nameJoint+`])([`+nameJoint+`]*)`+regexp.QuoteMeta(n)+`([`+nameJoint+`]*)($|[^`+nameChar+nameJoint+`])`))
	}
	return m
}

// replace puts erasedName in place of every name in s.
func (m nameMatcher) replace(s string) string {
	for _, re := range m.res {
		// A match takes the character after the name, so a name right
		// after another one is found by the next round
		for i := 0; i < 8; i++ {
			next := re.ReplaceAllString(s, "${1}${2}"+erasedName+"${3}${4}")
			if next == s {
				break
			}
			s = next
		}
	}
	return s
}

// inList is "?, ?, ?" for n values.
func inList(n int) string { return strings.TrimSuffix(strings.Repeat("?, ", n), ", ") }

// anonymise removes the person from the records that stay and deletes
// what is the person's own, in one transaction on q. It answers what it
// changed and the chat files of the direct conversations it deleted.
func anonymise(ctx context.Context, q store.Querier, p person) (erased, []string, error) {
	c := newColumns(q)
	var out erased
	err := p.err
	if err != nil {
		return out, nil, err
	}
	if out.AuditEntries, err = anonymiseAudit(ctx, c, p); err != nil {
		return out, nil, err
	}
	if err := anonymiseTickets(ctx, c, p, &out); err != nil {
		return out, nil, err
	}
	files, err := anonymiseChat(ctx, c, p, &out)
	if err != nil {
		return out, nil, err
	}
	if out.Sessions, err = anonymiseSessions(ctx, c, p); err != nil {
		return out, nil, err
	}
	if out.SignInMethods, err = forgetOwn(ctx, c, p); err != nil {
		return out, nil, err
	}
	for _, ref := range allNameRefs() {
		n, err := c.exec(ctx, ref.table, []string{ref.column},
			`UPDATE `+ref.table+` SET `+ref.column+` = ? WHERE `+ref.column+` = ?`, ref.value(erasedName), ref.value(p.Username))
		if err != nil {
			return out, nil, err
		}
		out.OtherRecords += n
	}
	n, err := anonymiseConnected(ctx, c, p)
	if err != nil {
		return out, nil, err
	}
	out.OtherRecords += n
	if p.Email != "" {
		n, err := c.exec(ctx, "email_notification_log", []string{"recipient"},
			`UPDATE email_notification_log SET recipient = ? WHERE `+store.FoldCaseSQL(q.Dialect(), `recipient`)+` = `+store.FoldCaseSQL(q.Dialect(), `?`), erasedName, p.Email)
		if err != nil {
			return out, nil, err
		}
		out.OtherRecords += n
	}
	n, err = c.exec(ctx, "device_connection_mode_commands", []string{"operator_id"},
		`UPDATE device_connection_mode_commands SET operator_id = ? WHERE operator_id = ?`, erasedName, p.Username)
	if err != nil {
		return out, nil, err
	}
	out.OtherRecords += n
	// Device field values it set stay, set by no one
	n, err = c.exec(ctx, "device_field_values", []string{"updated_by_id"},
		`UPDATE device_field_values SET updated_by_id = NULL WHERE updated_by_id = ?`, p.ID)
	if err != nil {
		return out, nil, err
	}
	out.OtherRecords += n
	// The devices it owned are no one's now
	for _, table := range []string{"peers", "peer"} {
		n, err := c.exec(ctx, table, []string{"user"}, `UPDATE `+table+` SET "user" = '' WHERE "user" = ?`, p.Username)
		if err != nil {
			return out, nil, err
		}
		out.OtherRecords += n
	}
	return out, files, c.err
}

// anonymiseAudit takes the person out of the audit log.
func anonymiseAudit(ctx context.Context, c *columns, p person) (int64, error) {
	if !c.has(ctx, "audit_log", "id", "user_id", "details") {
		return 0, c.err
	}
	target := c.has(ctx, "audit_log", "target_user_id")
	where := []string{`user_id = ?`}
	args := []any{p.ID}
	if target {
		where = append(where, `target_user_id = ?`)
		args = append(args, p.ID)
	}
	// Entries of others that name the person only in their details
	for _, n := range []string{p.Username, p.Email} {
		if len(n) >= 2 {
			where = append(where, store.FoldCaseSQL(c.q.Dialect(), `details`)+` LIKE ? ESCAPE '\'`)
			args = append(args, "%"+escapeLikeText(strings.ToLower(n))+"%")
		}
	}
	rows, err := c.q.Query(ctx, `SELECT id, details, user_id, `+pick(target, "target_user_id", "NULL")+` FROM audit_log WHERE `+strings.Join(where, " OR "), args...)
	if err != nil {
		return 0, fmt.Errorf("audit log of %d: %w", p.ID, err)
	}
	type entry struct {
		id      int64
		details string
		about   bool
	}
	var entries []entry
	for rows.Next() {
		var id int64
		var details *string
		var actor, about *int64
		if err := rows.Scan(&id, &details, &actor, &about); err != nil {
			rows.Close()
			return 0, err
		}
		e := entry{id: id, about: (actor != nil && *actor == p.ID) || (about != nil && *about == p.ID)}
		if details != nil {
			e.details = *details
		}
		entries = append(entries, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	// An entry the chain sealed already is marked as changed by the
	// erasure, so the chain's check doesn't take it for tampering
	mark := ""
	if c.has(ctx, "audit_log", "chain_redacted") {
		mark = `, chain_redacted = 1`
	}
	full := newNameMatcher(p.Username, p.Email, p.DisplayName)
	names := newNameMatcher(p.Username, p.Email)
	var changed int64
	for _, e := range entries {
		m := names
		if e.about {
			// The display name is only taken out where the entry is the
			// person's: elsewhere a common name could be someone else's
			m = full
		}
		next := m.replace(e.details)
		if next == e.details && !e.about {
			continue
		}
		changed++
		if next != e.details {
			if _, err := c.q.Exec(ctx, `UPDATE audit_log SET details = ?`+mark+` WHERE id = ?`, next, e.id); err != nil {
				return 0, fmt.Errorf("audit entry %d: %w", e.id, err)
			}
		}
	}
	ip := ""
	if c.has(ctx, "audit_log", "ip_address") {
		ip = `, ip_address = NULL`
	}
	if _, err := c.q.Exec(ctx, `UPDATE audit_log SET user_id = NULL`+ip+mark+` WHERE user_id = ?`, p.ID); err != nil {
		return 0, fmt.Errorf("audit log of %d: %w", p.ID, err)
	}
	if target {
		if _, err := c.q.Exec(ctx, `UPDATE audit_log SET target_user_id = NULL`+mark+` WHERE target_user_id = ?`, p.ID); err != nil {
			return 0, fmt.Errorf("audit log about %d: %w", p.ID, err)
		}
	}
	return changed, nil
}

// anonymiseConnected takes the person out of the server events that name who
// was connected when a computer's server was allowed or withdrawn.
func anonymiseConnected(ctx context.Context, c *columns, p person) (int64, error) {
	if !c.has(ctx, "server_events", "id", "action", "details") {
		return 0, c.err
	}
	rows, err := c.q.Query(ctx, `SELECT id, details FROM server_events WHERE action IN (?, ?)`,
		string(serveraudit.ActionServerAllowed), string(serveraudit.ActionServerWithdrawn))
	if err != nil {
		return 0, fmt.Errorf("server events of %d: %w", p.ID, err)
	}
	changed := map[int64]string{}
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			rows.Close()
			return 0, err
		}
		var details map[string]string
		if json.Unmarshal([]byte(text), &details) != nil {
			continue
		}
		scrub := func(key string) bool {
			if details[key] == "" {
				return false
			}
			names := strings.Split(details[key], serveraudit.NameSeparator)
			at := slices.Index(names, p.Username)
			if at < 0 {
				return false
			}
			names[at] = erasedName
			details[key] = strings.Join(names, serveraudit.NameSeparator)
			return true
		}
		// connected_claimed is a name the computer claimed for a session the
		// server didn't know; it can still be the erased person, so scrub it too.
		scrubbedAccounts := scrub("connected_accounts")
		scrubbedClaimed := scrub("connected_claimed")
		if !scrubbedAccounts && !scrubbedClaimed {
			continue
		}
		next, err := json.Marshal(details)
		if err != nil {
			rows.Close()
			return 0, err
		}
		changed[id] = string(next)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for id, details := range changed {
		if _, err := c.q.Exec(ctx, `UPDATE server_events SET details = ? WHERE id = ?`, details, id); err != nil {
			return 0, fmt.Errorf("server event %d: %w", id, err)
		}
	}
	return int64(len(changed)), nil
}

func pick(ok bool, yes, no string) string {
	if ok {
		return yes
	}
	return no
}

func escapeLikeText(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// anonymiseTickets keeps the tickets and comments without the person.
func anonymiseTickets(ctx context.Context, c *columns, p person, out *erased) error {
	n1, err := c.exec(ctx, "tickets", []string{"created_by"}, `UPDATE tickets SET created_by = ? WHERE created_by = ?`, erasedName, p.Username)
	if err != nil {
		return err
	}
	n2, err := c.exec(ctx, "tickets", []string{"assigned_to"}, `UPDATE tickets SET assigned_to = ? WHERE assigned_to = ?`, erasedName, p.Username)
	if err != nil {
		return err
	}
	out.Tickets = n1 + n2
	if out.TicketComments, err = c.exec(ctx, "ticket_comments", []string{"author"}, `UPDATE ticket_comments SET author = ? WHERE author = ?`, erasedName, p.Username); err != nil {
		return err
	}
	n, err := c.exec(ctx, "ticket_attachments", []string{"uploaded_by"}, `UPDATE ticket_attachments SET uploaded_by = ? WHERE uploaded_by = ?`, erasedName, p.Username)
	out.OtherRecords += n
	return err
}

// directConversations are the ids of the person's direct conversations.
func directConversations(ctx context.Context, c *columns, p person) ([]string, error) {
	id := strconv.FormatInt(p.ID, 10)
	seen := map[string]bool{}
	var out []string
	for _, src := range []struct{ table, column string }{{"chat_conversations", "id"}, {"chat_messages", "conversation_id"}} {
		if !c.has(ctx, src.table, src.column) {
			continue
		}
		rows, err := c.q.Query(ctx, `SELECT DISTINCT `+src.column+` FROM `+src.table+` WHERE `+src.column+` LIKE ? OR `+src.column+` LIKE ?`,
			"dm:"+id+":%", "dm:%:"+id)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var conv string
			if err := rows.Scan(&conv); err != nil {
				rows.Close()
				return nil, err
			}
			if directConversation(conv, p.ID) && !seen[conv] {
				seen[conv] = true
				out = append(out, conv)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// chatFileIDs are the ids of the files the messages of a conversation
// carry.
func chatFileIDs(ctx context.Context, c *columns, conv string) ([]string, error) {
	if !c.has(ctx, "chat_messages", "attachments") {
		return nil, nil
	}
	rows, err := c.q.Query(ctx, `SELECT attachments FROM chat_messages WHERE conversation_id = ? AND attachments <> ''`, conv)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		for _, m := range chatFileID.FindAllStringSubmatch(raw, -1) {
			out = append(out, strings.ToLower(m[1]))
		}
	}
	return out, rows.Err()
}

var chatFileID = regexp.MustCompile(`"id"\s*:\s*"([0-9A-Fa-f]{32})"`)

// anonymiseChat deletes the person's direct conversations and takes the
// person out of the others.
func anonymiseChat(ctx context.Context, c *columns, p person, out *erased) ([]string, error) {
	key := chatstore.User(p.ID, "").Key()
	directs, err := directConversations(ctx, c, p)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, conv := range directs {
		ids, err := chatFileIDs(ctx, c, conv)
		if err != nil {
			return nil, err
		}
		files = append(files, ids...)
		for _, table := range []string{"chat_message_edits", "chat_reactions"} {
			if _, err := c.exec(ctx, table, []string{"message_id"},
				`DELETE FROM `+table+` WHERE message_id IN (SELECT id FROM chat_messages WHERE conversation_id = ?)`, conv); err != nil {
				return nil, err
			}
		}
		for _, table := range []string{"chat_messages", "chat_reads", "chat_members", "chat_team_groups"} {
			if _, err := c.exec(ctx, table, []string{"conversation_id"}, `DELETE FROM `+table+` WHERE conversation_id = ?`, conv); err != nil {
				return nil, err
			}
		}
		if _, err := c.exec(ctx, "chat_conversations", []string{"id"}, `DELETE FROM chat_conversations WHERE id = ?`, conv); err != nil {
			return nil, err
		}
	}
	out.DirectChats = int64(len(directs))

	// The messages the person wrote elsewhere keep their text
	if c.has(ctx, "chat_messages", "from_id", "from_name") {
		where, args := wroteMessage(ctx, c, p)
		set := `from_name = ?, from_id = CASE WHEN from_id LIKE 'operator:%' THEN 'operator' ELSE from_id END`
		if c.has(ctx, "chat_messages", "from_user_id") {
			set += `, from_user_id = NULL`
		}
		res, err := c.q.Exec(ctx, `UPDATE chat_messages SET `+set+` WHERE `+where, append([]any{erasedName}, args...)...)
		if err != nil {
			return nil, fmt.Errorf("chat messages of %d: %w", p.ID, err)
		}
		out.ChatMessages, _ = res.RowsAffected()
	}
	names := []any{p.Username, key}
	if p.DisplayName != "" {
		names = append(names, p.DisplayName)
	}
	steps := []struct {
		table string
		need  []string
		query string
		args  []any
	}{
		{"chat_messages", []string{"deleted_by"}, `UPDATE chat_messages SET deleted_by = ? WHERE deleted_by IN (` + inList(len(names)) + `)`, append([]any{erasedName}, names...)},
		{"chat_message_edits", []string{"actor", "actor_name"}, `UPDATE chat_message_edits SET actor = 'u:', actor_name = ? WHERE actor = ?`, []any{erasedName, key}},
		{"chat_reactions", []string{"who"}, `DELETE FROM chat_reactions WHERE who = ?`, []any{key}},
		{"chat_reads", []string{"reader"}, `DELETE FROM chat_reads WHERE reader = ?`, []any{key}},
		{"chat_members", []string{"account_id"}, `DELETE FROM chat_members WHERE account_id = ?`, []any{p.ID}},
		{"chat_conversations", []string{"created_by"}, `UPDATE chat_conversations SET created_by = NULL WHERE created_by = ?`, []any{p.ID}},
		{"chat_conversations", []string{"assignee_id"}, `UPDATE chat_conversations SET assignee_id = NULL WHERE assignee_id = ?`, []any{p.ID}},
		{"chat_conversations", []string{"closed_by"}, `UPDATE chat_conversations SET closed_by = ? WHERE closed_by IN (` + inList(len(names)) + `)`, append([]any{erasedName}, names...)},
		{"chat_canned", []string{"owner_id"}, `DELETE FROM chat_canned WHERE owner_id = ?`, []any{p.ID}},
		{"chat_canned", []string{"created_by"}, `UPDATE chat_canned SET created_by = 0 WHERE created_by = ?`, []any{p.ID}},
	}
	for _, s := range steps {
		if _, err := c.exec(ctx, s.table, s.need, s.query, s.args...); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// anonymiseSessions keeps the person's console and connection sessions
// without the name, the user ID and the address.
func anonymiseSessions(ctx context.Context, c *columns, p person) (int64, error) {
	var total int64
	if c.has(ctx, "panel_sessions", "user_id", "username") {
		set := []string{`user_id = NULL`, `username = ?`}
		for _, col := range []string{"ip_address", "user_agent", "client_fingerprint"} {
			if c.has(ctx, "panel_sessions", col) {
				set = append(set, col+` = NULL`)
			}
		}
		set = append(set, `session_json = '{}'`)
		n, err := c.exec(ctx, "panel_sessions", nil, `UPDATE panel_sessions SET `+strings.Join(set, ", ")+` WHERE user_id = ?`, erasedName, p.ID)
		if err != nil {
			return 0, err
		}
		total += n
	}
	if _, err := c.exec(ctx, "panel_sessions", []string{"impersonated_by"}, `UPDATE panel_sessions SET impersonated_by = NULL WHERE impersonated_by = ?`, p.ID); err != nil {
		return 0, err
	}
	n, err := c.exec(ctx, "peer_connection_sessions", []string{"username"},
		`UPDATE peer_connection_sessions SET username = ? WHERE username = ?`, erasedName, p.Username)
	if err != nil {
		return 0, err
	}
	total += n
	n, err = c.exec(ctx, "billing_sessions", []string{"operator_name"},
		`UPDATE billing_sessions SET operator_name = ? WHERE operator_name = ?`, erasedName, p.Username)
	if err != nil {
		return 0, err
	}
	return total + n, nil
}

// forgetOwn deletes the rows that are the person's own and that the
// delete of an account leaves: API tokens (revoked before), client
// sign-ins, linked identities, preferences, dashboards and per-account
// settings. It answers how many sign-in rows went.
func forgetOwn(ctx context.Context, c *columns, p person) (int64, error) {
	id := strconv.FormatInt(p.ID, 10)
	var signIns int64
	for _, s := range []struct {
		table, where string
		need         []string
		args         []any
		signIn       bool
	}{
		{"admin_tokens", `user_id = ?`, []string{"user_id"}, []any{p.ID}, true},
		{"access_tokens", `user_id = ?`, []string{"user_id"}, []any{p.ID}, true},
		{"client_sessions", `user_id = ?`, []string{"user_id"}, []any{p.ID}, true},
		{"scim_users", `user_id = ?`, []string{"user_id"}, []any{p.ID}, true},
		{"known_browsers", `user_id = ?`, []string{"user_id"}, []any{p.ID}, true},
		{"login_attempts", `username = ?`, []string{"username"}, []any{p.Username}, false},
		{"account_lockouts", `username = ?`, []string{"username"}, []any{p.Username}, false},
		{"user_preferences", `user_id = ?`, []string{"user_id"}, []any{p.ID}, false},
		{"user_dashboards", `user_id = ?`, []string{"user_id"}, []any{p.ID}, false},
		{"notification_reads", `user_id = ?`, []string{"user_id"}, []any{p.ID}, false},
		{"tenant_users", `user_id = ?`, []string{"user_id"}, []any{p.ID}, false},
		{"user_peer_grants", `user_id = ?`, []string{"user_id"}, []any{p.ID}, false},
		{"address_books", `user_id = ?`, []string{"user_id"}, []any{p.ID}, false},
		{"client_feature_policies", `subject_type = 'user' AND subject_id = ?`, []string{"subject_type", "subject_id"}, []any{id}, false},
		{"strategy_assignments", `target_type = 'user' AND target_key = ?`, []string{"target_type", "target_key"}, []any{p.Username}, false},
		{"settings", `key IN (?, ?)`, []string{"key"}, []any{"desktop_layout_" + id, "desktop_wallpaper_" + id}, false},
		{"security_alert_items", `item_key LIKE ? ESCAPE '\'`, []string{"item_key"}, []any{"account:" + escapeLikeText(strings.ToLower(p.Username)) + "@%"}, false},
		{"security_alert_items", `kind = 'detection' AND item_key LIKE ?`, []string{"kind", "item_key"}, []any{"security.%:" + id + ":%"}, false},
		{"security_detection_marks", `subject = ? AND kind IN ('role', 'session', 'sweep', 'fleet')`, []string{"subject", "kind"}, []any{id}, false},
	} {
		n, err := c.exec(ctx, s.table, s.need, `DELETE FROM `+s.table+` WHERE `+s.where, s.args...)
		if err != nil {
			return 0, err
		}
		if s.signIn {
			signIns += n
		}
	}
	// Maintenance windows and paused rules the person made keep running
	// without the name
	for _, table := range []string{"maintenance_windows", "maintenance_snoozes"} {
		if _, err := c.exec(ctx, table, []string{"created_by", "created_by_id"},
			`UPDATE `+table+` SET created_by = ?, created_by_id = 0 WHERE created_by_id = ?`, erasedName, p.ID); err != nil {
			return 0, err
		}
	}
	// Legal holds the person set keep the hold without the name
	if _, err := c.exec(ctx, "recording_recordings", []string{"hold_by_id"},
		`UPDATE recording_recordings SET hold_by_id = NULL WHERE hold_by_id = ?`, p.ID); err != nil {
		return 0, err
	}
	for _, table := range []string{"agent_bundles", "agent_templates"} {
		if _, err := c.exec(ctx, table, []string{"created_by"}, `UPDATE `+table+` SET created_by = NULL WHERE created_by = ?`, p.ID); err != nil {
			return 0, err
		}
	}
	return signIns, nil
}

// removeChatFiles deletes the files of the deleted direct conversations
// from the chat's folder: the file and the notes kept next to it.
func removeChatFiles(dir string, ids []string) {
	if dir == "" {
		return
	}
	for _, id := range ids {
		matches, _ := filepath.Glob(filepath.Join(dir, id+"*"))
		for _, m := range matches {
			_ = os.Remove(m)
		}
	}
}
