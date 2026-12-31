package scim

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/lifecycle"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Store reads and writes what SCIM sees.
type Store struct {
	db  *store.DB
	now func() time.Time
}

// NewStore returns the store; now nil is time.Now.
func NewStore(db *store.DB, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, now: now}
}

const userColumns = `u.id, u.username, COALESCE(u.email, ''), COALESCE(u.first_name, ''), COALESCE(u.last_name, ''), u.disabled,
	COALESCE(s.external_id, ''), COALESCE(s.created_ms, 0), COALESCE(s.updated_ms, 0)`

const userFrom = ` FROM users u LEFT JOIN scim_users s ON s.user_id = u.id
	WHERE LOWER(COALESCE(u.auth_provider, 'local')) IN ('saml', 'oidc', 'scim')`

func msOrZero(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var (
		u              User
		first, last    string
		disabled       store.Bool
		created, moved int64
	)
	if err := row.Scan(&u.ID, &u.UserName, &u.Email, &first, &last, &disabled, &u.ExternalID, &created, &moved); err != nil {
		return nil, err
	}
	u.DisplayName = strings.TrimSpace(first + " " + last)
	u.Active = !disabled.True()
	u.Created, u.Modified = msOrZero(created), msOrZero(moved)
	return &u, nil
}

// User returns a SCIM-visible account, ErrNotFound when there is none.
func (s *Store) User(ctx context.Context, id int64) (*User, error) {
	u, err := scanUser(s.db.QueryRow(ctx, `SELECT `+userColumns+userFrom+` AND u.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if u.Groups, err = s.groupsOf(ctx, id); err != nil {
		return nil, err
	}
	return u, nil
}

// Users lists SCIM-visible accounts by the filter, from startIndex (1
// based), at most count; it answers the total too.
func (s *Store) Users(ctx context.Context, f *Filter, startIndex, count int) ([]*User, int, error) {
	where, args := "", []any{}
	if f != nil {
		switch f.Attr {
		case "username":
			where, args = ` AND `+store.FoldCaseSQL(s.db.Dialect(), `u.username`)+` = `+store.FoldCaseSQL(s.db.Dialect(), `?`), []any{f.Value}
		case "externalid":
			where, args = ` AND s.external_id = ?`, []any{f.Value}
		case "id":
			id, err := strconv.ParseInt(f.Value, 10, 64)
			if err != nil {
				return []*User{}, 0, nil
			}
			where, args = ` AND u.id = ?`, []any{id}
		case "emails.value":
			where, args = ` AND LOWER(u.email) = ?`, []any{strings.ToLower(f.Value)}
		case "displayname":
			where, args = ` AND LOWER(TRIM(COALESCE(u.first_name, '') || ' ' || COALESCE(u.last_name, ''))) = ?`, []any{strings.ToLower(f.Value)}
		}
	}
	var total int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*)`+userFrom+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(ctx, `SELECT `+userColumns+userFrom+where+` ORDER BY u.id LIMIT ? OFFSET ?`, append(args, count, startIndex-1)...)
	if err != nil {
		return nil, 0, err
	}
	out := []*User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		out = append(out, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	for _, u := range out {
		if u.Groups, err = s.groupsOf(ctx, u.ID); err != nil {
			return nil, 0, err
		}
	}
	return out, total, nil
}

// groupsOf are the SCIM groups an account is in.
func (s *Store) groupsOf(ctx context.Context, userID int64) ([]Ref, error) {
	rows, err := s.db.Query(ctx, `SELECT g.id, g.name FROM user_group_members m JOIN user_groups g ON g.id = m.user_group_id
		JOIN scim_groups sg ON sg.group_id = g.id WHERE m.user_id = ? ORDER BY g.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ref{}
	for rows.Next() {
		var r Ref
		if err := rows.Scan(&r.ID, &r.Display); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// NameTaken reports whether an account of any kind has the user name.
func (s *Store) NameTaken(ctx context.Context, username string, except int64) (bool, error) {
	var n int
	d := s.db.Dialect()
	err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE `+
		store.FoldCaseSQL(d, `username`)+` = `+store.FoldCaseSQL(d, `?`)+` AND id <> ?`, username, except).Scan(&n)
	return n > 0, err
}

// Track notes that SCIM manages the account, with its external id.
func (s *Store) Track(ctx context.Context, userID int64, externalID *string) error {
	now := s.now().UnixMilli()
	ext := ""
	if externalID != nil {
		ext = *externalID
	}
	if _, err := s.db.Exec(ctx, `INSERT INTO scim_users (user_id, external_id, created_ms, updated_ms) VALUES (?, ?, ?, ?)
		ON CONFLICT (user_id) DO NOTHING`, userID, ext, now, now); err != nil {
		return err
	}
	if externalID != nil {
		_, err := s.db.Exec(ctx, `UPDATE scim_users SET external_id = ?, updated_ms = ? WHERE user_id = ?`, *externalID, now, userID)
		return err
	}
	_, err := s.db.Exec(ctx, `UPDATE scim_users SET updated_ms = ? WHERE user_id = ?`, now, userID)
	return err
}

// SetProfile stores the address and the name SCIM sent; nil leaves one.
func (s *Store) SetProfile(ctx context.Context, userID int64, email, name *string) error {
	cut := func(v string) string {
		if r := []rune(v); len(r) > 200 {
			return string(r[:200])
		}
		return v
	}
	if email != nil {
		if _, err := s.db.Exec(ctx, `UPDATE users SET email = ? WHERE id = ?`, cut(*email), userID); err != nil {
			return err
		}
		if _, err := lifecycle.ForgetSignOnAddress(ctx, s.db, userID); err != nil {
			return err
		}
	}
	if name != nil {
		if _, err := s.db.Exec(ctx, `UPDATE users SET first_name = ?, last_name = '' WHERE id = ?`, cut(*name), userID); err != nil {
			return err
		}
	}
	return nil
}

// Forget drops what SCIM kept of an account that is gone.
func (s *Store) Forget(ctx context.Context, userID int64) error {
	_, err := s.db.Exec(ctx, `DELETE FROM scim_users WHERE user_id = ?`, userID)
	return err
}

// --- groups ----------------------------------------------------------------

const groupColumns = `g.id, g.name, sg.external_id, sg.created_ms, sg.updated_ms`
const groupFrom = ` FROM user_groups g JOIN scim_groups sg ON sg.group_id = g.id`

func scanGroup(row interface{ Scan(...any) error }) (*Group, error) {
	var (
		g              Group
		created, moved int64
	)
	if err := row.Scan(&g.ID, &g.DisplayName, &g.ExternalID, &created, &moved); err != nil {
		return nil, err
	}
	g.Created, g.Modified = msOrZero(created), msOrZero(moved)
	return &g, nil
}

// Group returns a group SCIM made, with its members when members is set.
func (s *Store) Group(ctx context.Context, id int64, members bool) (*Group, error) {
	g, err := scanGroup(s.db.QueryRow(ctx, `SELECT `+groupColumns+groupFrom+` WHERE g.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if members {
		if g.Members, err = s.membersOf(ctx, id); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// Groups lists the groups SCIM made, by the filter.
func (s *Store) Groups(ctx context.Context, f *Filter, startIndex, count int, members bool) ([]*Group, int, error) {
	where, args := "", []any{}
	if f != nil {
		switch f.Attr {
		case "displayname":
			where, args = ` WHERE LOWER(g.name) = ?`, []any{strings.ToLower(f.Value)}
		case "externalid":
			where, args = ` WHERE sg.external_id = ?`, []any{f.Value}
		case "id":
			id, err := strconv.ParseInt(f.Value, 10, 64)
			if err != nil {
				return []*Group{}, 0, nil
			}
			where, args = ` WHERE g.id = ?`, []any{id}
		default:
			return nil, 0, bad("invalidFilter", "Groups are filtered by displayName, externalId or id")
		}
	}
	var total int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*)`+groupFrom+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(ctx, `SELECT `+groupColumns+groupFrom+where+` ORDER BY g.id LIMIT ? OFFSET ?`, append(args, count, startIndex-1)...)
	if err != nil {
		return nil, 0, err
	}
	out := []*Group{}
	for rows.Next() {
		g, err := scanGroup(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		out = append(out, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if members {
		for _, g := range out {
			if g.Members, err = s.membersOf(ctx, g.ID); err != nil {
				return nil, 0, err
			}
		}
	}
	return out, total, nil
}

// membersOf are a group's members that SCIM sees.
func (s *Store) membersOf(ctx context.Context, groupID int64) ([]Ref, error) {
	rows, err := s.db.Query(ctx, `SELECT u.id, u.username FROM user_group_members m JOIN users u ON u.id = m.user_id
		WHERE m.user_group_id = ? AND LOWER(COALESCE(u.auth_provider, 'local')) IN ('saml', 'oidc', 'scim') ORDER BY u.id`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ref{}
	for rows.Next() {
		var r Ref
		if err := rows.Scan(&r.ID, &r.Display); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GroupNameTaken reports whether a user group of any origin has the name.
func (s *Store) GroupNameTaken(ctx context.Context, name string, except int64) (bool, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM user_groups WHERE LOWER(name) = ? AND id <> ?`, strings.ToLower(name), except).Scan(&n)
	return n > 0, err
}

func newGUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// CreateGroup makes a user group for SCIM with the change's name, id and
// members.
func (s *Store) CreateGroup(ctx context.Context, c GroupChange) (int64, error) {
	guid, err := newGUID()
	if err != nil {
		return 0, err
	}
	ext := ""
	if c.ExternalID != nil {
		ext = *c.ExternalID
	}
	now := s.now().UnixMilli()
	var id int64
	err = s.db.InTx(ctx, func(tx *store.Tx) error {
		var err error
		if id, err = tx.Insert(ctx, `INSERT INTO user_groups (guid, name, note, team_id) VALUES (?, ?, ?, '')`, guid, *c.DisplayName, "Provisioned by SCIM"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO scim_groups (group_id, external_id, created_ms, updated_ms) VALUES (?, ?, ?, ?)`, id, ext, now, now); err != nil {
			return err
		}
		return setMembers(ctx, tx, id, c.Members)
	})
	return id, err
}

// visible keeps the ids of SCIM-visible accounts.
func visible(ctx context.Context, q store.Querier, ids []int64) ([]int64, error) {
	var out []int64
	for _, id := range ids {
		var n int
		if err := q.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE id = ? AND LOWER(COALESCE(auth_provider, 'local')) IN ('saml', 'oidc', 'scim')`, id).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, bad("invalidValue", "member %d is not an account SCIM manages", id)
		}
		out = append(out, id)
	}
	return out, nil
}

func addMembers(ctx context.Context, q store.Querier, groupID int64, ids []int64) error {
	ids, err := visible(ctx, q, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := q.Exec(ctx, `INSERT INTO user_group_members (user_group_id, user_id) VALUES (?, ?) ON CONFLICT DO NOTHING`, groupID, id); err != nil {
			return err
		}
	}
	return nil
}

// removeMembers takes the ids out of the group. Other members (password or
// directory accounts an administrator added) stay, as an id that is no
// member does: SCIM sees neither in the group.
func removeMembers(ctx context.Context, q store.Querier, groupID int64, ids []int64) error {
	for _, id := range ids {
		if _, err := q.Exec(ctx, `DELETE FROM user_group_members WHERE user_group_id = ? AND user_id IN
			(SELECT id FROM users WHERE id = ? AND LOWER(COALESCE(auth_provider, 'local')) IN ('saml', 'oidc', 'scim'))`, groupID, id); err != nil {
			return err
		}
	}
	return nil
}

// setMembers makes the SCIM-visible members of the group exactly ids;
// other members (password or directory accounts an administrator added)
// stay.
func setMembers(ctx context.Context, q store.Querier, groupID int64, ids []int64) error {
	if _, err := visible(ctx, q, ids); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `DELETE FROM user_group_members WHERE user_group_id = ? AND user_id IN
		(SELECT id FROM users WHERE LOWER(COALESCE(auth_provider, 'local')) IN ('saml', 'oidc', 'scim'))`, groupID); err != nil {
		return err
	}
	return addMembers(ctx, q, groupID, ids)
}

// ChangeGroup applies a change to a group SCIM made.
func (s *Store) ChangeGroup(ctx context.Context, id int64, c GroupChange) error {
	now := s.now().UnixMilli()
	return s.db.InTx(ctx, func(tx *store.Tx) error {
		if c.DisplayName != nil {
			if _, err := tx.Exec(ctx, `UPDATE user_groups SET name = ? WHERE id = ?`, *c.DisplayName, id); err != nil {
				return err
			}
		}
		if c.ExternalID != nil {
			if _, err := tx.Exec(ctx, `UPDATE scim_groups SET external_id = ? WHERE group_id = ?`, *c.ExternalID, id); err != nil {
				return err
			}
		}
		if c.SetMembers {
			if err := setMembers(ctx, tx, id, c.Members); err != nil {
				return err
			}
		}
		if err := addMembers(ctx, tx, id, c.Add); err != nil {
			return err
		}
		if err := removeMembers(ctx, tx, id, c.Remove); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE scim_groups SET updated_ms = ? WHERE group_id = ?`, now, id)
		return err
	})
}

// MembershipChange is whom a change adds to a group SCIM made and whom it
// takes out: the accounts that aren't members yet, and of the members SCIM
// sees the ones that go. Providers send whole lists, so most accounts of a
// change stay as they are. Group 0 has no members.
func (s *Store) MembershipChange(ctx context.Context, id int64, c GroupChange) (joined, left []int64, err error) {
	rows, err := store.Select(ctx, s.db, `SELECT u.id FROM user_group_members m JOIN users u ON u.id = m.user_id
		WHERE m.user_group_id = ? AND LOWER(COALESCE(u.auth_provider, 'local')) IN ('saml', 'oidc', 'scim') ORDER BY u.id`, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var before []int64
	after := map[int64]bool{}
	for rows.Next() {
		var member int64
		if err := rows.Scan(&member); err != nil {
			return nil, nil, err
		}
		before = append(before, member)
		after[member] = !c.SetMembers
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	// In the order ChangeGroup applies them
	if c.SetMembers {
		for _, member := range c.Members {
			after[member] = true
		}
	}
	for _, member := range c.Add {
		after[member] = true
	}
	for _, member := range c.Remove {
		if _, known := after[member]; known {
			after[member] = false
		}
	}
	for _, member := range before {
		if !after[member] {
			left = append(left, member)
		}
		delete(after, member)
	}
	for member, in := range after {
		if in {
			joined = append(joined, member)
		}
	}
	slices.Sort(joined)
	return joined, left, nil
}

// GroupGUID is the guid of a group SCIM made, ErrNotFound for none.
func (s *Store) GroupGUID(ctx context.Context, id int64) (string, error) {
	var guid string
	err := s.db.QueryRow(ctx, `SELECT g.guid`+groupFrom+` WHERE g.id = ?`, id).Scan(&guid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return guid, err
}

// ForgetGroup drops what SCIM kept of a group that is gone.
func (s *Store) ForgetGroup(ctx context.Context, id int64) error {
	_, err := s.db.Exec(ctx, `DELETE FROM scim_groups WHERE group_id = ?`, id)
	return err
}
