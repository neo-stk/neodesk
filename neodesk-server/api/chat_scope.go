package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Who may use which conversation over the API port. The console calls with
// an identity that reaches them all and checks its accounts itself; every
// other caller goes by the rules here:
//
//   - a computer's conversation (its id is the computer's id) needs
//     chat.support and the computer in the caller's device scope, a removed
//     computer's too;
//   - a direct conversation, a group and a team need chat.team and are open
//     to their people;
//   - "operator:<name>" is that person's;
//   - messages of version 1 that belong to nobody ("old:<id>") are the
//     admins';
//   - any other id names no computer the server knows, and only a caller
//     without a limit on its devices reaches it.

// chatOperatorPrefix starts the id of a person of the console.
const chatOperatorPrefix = "operator:"

// ChatMembers are the accounts of a direct, group or team conversation of
// the console's chat, none for one the console keeps no members of.
type ChatMembers func(ctx context.Context, conversation string) ([]int64, error)

// SetChatMembers names where the API server reads who is in a conversation
// of the console's chat: the console in this process.
func (s *Server) SetChatMembers(members ChatMembers) {
	s.chatMembers.Store(&members)
}

// chatOpen reports whether the caller may use the conversation. When not,
// it writes the refusal and returns false.
func (s *Server) chatOpen(w http.ResponseWriter, r *http.Request, id string) bool {
	if arrivedInternally(r) {
		return true
	}
	refuse := func(open bool, err error) bool {
		if err != nil {
			writeInternalError(w, err, "chat members")
			return false
		}
		if !open {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Insufficient permissions"})
		}
		return open
	}
	switch {
	case strings.HasPrefix(id, chatGroupPrefix), strings.HasPrefix(id, "dm:"), strings.HasPrefix(id, "team:"):
		if !s.permitted(w, r, auth.PermChatTeam) {
			return false
		}
	case strings.HasPrefix(id, "old:"), strings.HasPrefix(id, chatOperatorPrefix):
	default:
		if !s.permitted(w, r, auth.PermChatSupport) {
			return false
		}
	}
	switch {
	case strings.HasPrefix(id, chatGroupPrefix):
		group, err := s.chatGroup(id)
		if err != nil {
			return refuse(false, err)
		}
		open, err := s.inChatGroup(r, id, group)
		if err == nil && !open && group == nil {
			http.Error(w, `{"error":"group not found"}`, http.StatusNotFound)
			return false
		}
		return refuse(open, err)
	case strings.HasPrefix(id, "dm:"), strings.HasPrefix(id, "team:"):
		_, open, err := s.inConsoleChat(r, id)
		return refuse(open, err)
	case strings.HasPrefix(id, "old:"):
		return refuse(auth.IsServerLevel(getRoleFromCtx(r)), nil)
	case strings.HasPrefix(id, chatOperatorPrefix):
		name, _, err := s.consoleAccount(r)
		return refuse(name != "" && id == chatOperatorPrefix+name, err)
	}
	if visible, err := s.anyDeviceVisible(r, id, false); err != nil {
		writeInternalError(w, err, "device scope")
		return false
	} else if !visible {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Device not in your scope"})
		return false
	}
	return true
}

// anyDeviceVisible reports whether the device id is in the caller's scope,
// a removed one too. unknown is the answer for an id that is no device's
// and a caller whose devices are limited.
func (s *Server) anyDeviceVisible(r *http.Request, id string, unknown bool) (bool, error) {
	p, err := s.db.GetPeer(id)
	if err != nil {
		return false, fmt.Errorf("load device %s: %w", id, err)
	}
	if p == nil {
		removed, err := s.db.IsPeerSoftDeleted(id)
		if err != nil {
			return false, fmt.Errorf("load device %s: %w", id, err)
		}
		if removed {
			all, err := s.db.ListPeers(true)
			if err != nil {
				return false, fmt.Errorf("list devices: %w", err)
			}
			if i := slices.IndexFunc(all, func(p *db.Peer) bool { return p != nil && p.ID == id }); i >= 0 {
				p = all[i]
			}
		}
	}
	visible, err := s.visiblePeerSet(r, []*db.Peer{p})
	if err != nil {
		return false, err
	}
	if p == nil {
		return visible == nil || unknown, nil
	}
	return visible == nil || visible[id], nil
}

// chatGroup is a group the API server keeps, nil for none.
func (s *Server) chatGroup(id string) (*db.ChatGroup, error) {
	group, err := s.db.GetChatGroup(id)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load chat group %s: %w", id, err)
	}
	return group, nil
}

// inChatGroup reports whether the caller is in the group: by the members
// the console's chat keeps when it does, else as a member or the creator of
// the API server's group.
func (s *Server) inChatGroup(r *http.Request, id string, group *db.ChatGroup) (bool, error) {
	if kept, in, err := s.inConsoleChat(r, id); err != nil || kept {
		return in, err
	}
	if group == nil {
		return false, nil
	}
	// A member of an organization has a name of its own there, which can be
	// an account's of the server too
	if getRoleFromCtx(r) == orgTokenRole || getOrgIDFromCtx(r) != "" {
		return false, nil
	}
	name := getUsernameFromCtx(r)
	if name == "" {
		return false, nil
	}
	members := chatMemberList(group.Members)
	return group.CreatedBy == name || slices.Contains(members, name) || slices.Contains(members, chatOperatorPrefix+name), nil
}

// inConsoleChat reports whether the console's chat keeps members of the
// conversation, and whether the caller is one.
func (s *Server) inConsoleChat(r *http.Request, id string) (kept, in bool, err error) {
	members := s.chatMembers.Load()
	if members == nil || *members == nil {
		return false, false, nil
	}
	accounts, err := (*members)(r.Context(), id)
	if err != nil || len(accounts) == 0 {
		return false, false, err
	}
	_, account, err := s.consoleAccount(r)
	return true, account > 0 && slices.Contains(accounts, account), err
}

// consoleAccount is the caller's account of the server: its name and its
// number in the console. "" for an API key and a member of an organization.
func (s *Server) consoleAccount(r *http.Request) (name string, account int64, err error) {
	if getOrgIDFromCtx(r) != "" {
		return "", 0, nil
	}
	user, err := s.serverAccount(r)
	if err != nil {
		return "", 0, fmt.Errorf("read the account: %w", err)
	}
	if user == nil {
		return "", 0, nil
	}
	if s.panelStore != nil {
		if account, err = s.panelStore.GetUserIDByUsername(user.Username); err != nil {
			return "", 0, fmt.Errorf("read the account: %w", err)
		}
	}
	return user.Username, account, nil
}

// chatMembersInScope reports whether the caller may put the members into a
// group: no computer outside its device scope, besides the ones that are in
// it already. When not, it writes the refusal and returns false.
func (s *Server) chatMembersInScope(w http.ResponseWriter, r *http.Request, members []string, already string) bool {
	if arrivedInternally(r) {
		return true
	}
	held := chatMemberList(already)
	// A member's text can hold several, as the list is stored with commas
	for _, id := range chatMemberList(strings.Join(members, ",")) {
		if id == "" || slices.Contains(held, id) {
			continue
		}
		visible, err := s.anyDeviceVisible(r, id, true)
		if err != nil {
			writeInternalError(w, err, "device scope")
			return false
		}
		if !visible {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Device not in your scope"})
			return false
		}
	}
	return true
}

// chatMemberList are the members of a group's stored list.
func chatMemberList(list string) []string {
	members := strings.Split(list, ",")
	for i := range members {
		members[i] = strings.TrimSpace(members[i])
	}
	return members
}
