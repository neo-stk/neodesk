// Package addressbooks holds the routes of the Address books page: the
// shared address books the apps show next to each account's own book,
// with their members and each member's rule (read only, read and write,
// full control).
//
// The page needs device.view. An account sees the books it owns or is a
// member of; making a book needs device.edit and makes the account its
// owner. The owner and members with full control rename a book and
// change its members; only the owner deletes it. Accounts of the
// server-level roles see, change and delete every book, and give books
// whose owner was deleted a new one.
//
// A book takes devices that add themselves with RustDesk's preset address
// book options only while "Devices may add themselves" (self_join) is on;
// it is off for a new book, and those who manage the book turn it on.
//
// Members are picked from the accounts the editor may see: every account
// for the server-level roles, else the accounts of its organizations, or
// the accounts of no organization when it belongs to none.
//
// The data is the server's database (kit.Deps.AddressBooks); the apps
// read and change the books' entries through the server's client API.
package addressbooks

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	abook "github.com/neodeskapp/neodesk/neodesk-server/addressbooks"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// maxMembers is the most members of one book.
const maxMembers = 500

type handlers struct {
	d   *kit.Deps
	svc *abook.Service
	log *kit.Logger
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	h := &handlers{d: d, svc: d.AddressBooks, log: d.Log.Child("ADDRESS-BOOKS")}
	r := d.Router
	view := []kit.Middleware{d.RequireAuth, d.RequirePermission("device.view")}
	create := []kit.Middleware{d.RequireAuth, d.RequirePermission("device.edit")}

	r.Get("/api/address-books", h.list, view...)
	r.Get("/api/address-books/accounts", h.accounts, view...)
	r.Post("/api/address-books", h.create, create...)
	r.Patch("/api/address-books/{guid}", h.update, view...)
	r.Delete("/api/address-books/{guid}", h.remove, view...)
	r.Put("/api/address-books/{guid}/members", h.members, view...)
}

// caller is the signed-in account; it answers 503 without the server's
// database and 401 without an account, and reports false.
func (h *handlers) caller(w http.ResponseWriter, r *http.Request) (id int64, role string, ok bool) {
	if h.svc == nil {
		kit.FailKey(w, r, http.StatusServiceUnavailable, "address_books.unavailable")
		return 0, "", false
	}
	user := kit.User(r)
	if user == nil || user.ID <= 0 {
		kit.FailKey(w, r, http.StatusUnauthorized, "errors.unauthorized")
		return 0, "", false
	}
	return user.ID, user.Role, true
}

// may is what an account may do with a book.
type may struct {
	rule   int  // its own rule: 3 owner, member's rule, 0 none
	manage bool // rename and change members
	remove bool // delete
}

func (h *handlers) mayFor(book *db.SharedAddressBook, uid int64, role string) (may, error) {
	rule, err := h.svc.RuleOf(book, uid)
	if err != nil {
		return may{}, err
	}
	all := abook.ManagesAll(role)
	return may{rule: rule, manage: all || rule == abook.RuleFullControl, remove: all || (book.OwnerID == uid && uid > 0)}, nil
}

// book reads the book of the path for an account that may see it; it
// answers 404 or 500 otherwise and reports nil.
func (h *handlers) book(w http.ResponseWriter, r *http.Request, uid int64, role string) (*db.SharedAddressBook, may) {
	book, err := h.svc.DB().GetSharedAddressBook(r.PathValue("guid"))
	if err != nil {
		kit.ServerError(w, r, h.log, "Get address book error:", err)
		return nil, may{}
	}
	if book == nil {
		kit.FailKey(w, r, http.StatusNotFound, "address_books.not_found")
		return nil, may{}
	}
	m, err := h.mayFor(book, uid, role)
	if err != nil {
		kit.ServerError(w, r, h.log, "Address book rule error:", err)
		return nil, may{}
	}
	if m.rule == abook.RuleNone && !abook.ManagesAll(role) {
		kit.FailKey(w, r, http.StatusNotFound, "address_books.not_found")
		return nil, may{}
	}
	return book, m
}

type accountJSON struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

type memberJSON struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Rule     int    `json:"rule"`
}

type bookJSON struct {
	GUID      string       `json:"guid"`
	Name      string       `json:"name"`
	Note      string       `json:"note"`
	Owner     *accountJSON `json:"owner"`
	Entries   int          `json:"entries"`
	Members   []memberJSON `json:"members"`
	Rule      int          `json:"rule"`
	SelfJoin  bool         `json:"self_join"`
	Manage    bool         `json:"manage"`
	Remove    bool         `json:"remove"`
	CreatedAt httpx.Time   `json:"created_at"`
	UpdatedAt httpx.Time   `json:"updated_at"`
}

// names reads account names by id, once each.
type names struct {
	db   db.Database
	seen map[int64]string
}

func (n *names) of(id int64) string {
	if name, ok := n.seen[id]; ok {
		return name
	}
	name := ""
	if id > 0 {
		if u, err := n.db.GetUserByID(id); err == nil && u != nil {
			name = u.Username
		}
	}
	n.seen[id] = name
	return name
}

func (h *handlers) answer(book *db.SharedAddressBook, m may, nm *names) (bookJSON, error) {
	out := bookJSON{GUID: book.GUID, Name: book.Name, Note: book.Note, Members: []memberJSON{},
		Entries: len(abook.Parse(book.Data).Peers()), Rule: m.rule, SelfJoin: book.SelfJoin, Manage: m.manage, Remove: m.remove,
		CreatedAt: book.CreatedAt, UpdatedAt: book.UpdatedAt}
	if name := nm.of(book.OwnerID); name != "" {
		out.Owner = &accountJSON{ID: book.OwnerID, Username: name}
	}
	members, err := h.svc.DB().ListSharedAddressBookMembers(book.GUID)
	if err != nil {
		return out, err
	}
	for _, mem := range members {
		if name := nm.of(mem.UserID); name != "" && abook.ValidRule(mem.Rule) {
			out.Members = append(out.Members, memberJSON{ID: mem.UserID, Username: name, Rule: mem.Rule})
		}
	}
	sort.Slice(out.Members, func(i, j int) bool {
		return strings.ToLower(out.Members[i].Username) < strings.ToLower(out.Members[j].Username)
	})
	return out, nil
}

// list answers GET /api/address-books: the books the account sees, and
// whether it may make one.
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	uid, role, ok := h.caller(w, r)
	if !ok {
		return
	}
	books, err := h.svc.DB().ListSharedAddressBooks()
	if err != nil {
		kit.ServerError(w, r, h.log, "List address books error:", err)
		return
	}
	nm := &names{db: h.svc.DB(), seen: map[int64]string{}}
	out := []bookJSON{}
	for i := range books {
		m, err := h.mayFor(&books[i], uid, role)
		if err != nil {
			kit.ServerError(w, r, h.log, "Address book rule error:", err)
			return
		}
		if m.rule == abook.RuleNone && !abook.ManagesAll(role) {
			continue
		}
		b, err := h.answer(&books[i], m, nm)
		if err != nil {
			kit.ServerError(w, r, h.log, "Address book members error:", err)
			return
		}
		out = append(out, b)
	}
	kit.OK(w, r, map[string]any{
		"books":      out,
		"can_create": kit.Access(r).HasPermission("device.edit"),
		"manage_all": abook.ManagesAll(role),
	})
}

// scope is the accounts an editor may add as members, by id; nil for
// every account.
func (h *handlers) scope(uid int64, role string) (map[int64]bool, error) {
	if abook.ManagesAll(role) {
		return nil, nil
	}
	data := h.svc.DB()
	orgs, err := data.ListUserOrganizations(uid)
	if err != nil {
		return nil, err
	}
	out := map[int64]bool{}
	if len(orgs) == 0 {
		users, err := data.ListUsers()
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			theirs, err := data.ListUserOrganizations(u.ID)
			if err != nil {
				return nil, err
			}
			if len(theirs) == 0 {
				out[u.ID] = true
			}
		}
		return out, nil
	}
	for _, o := range orgs {
		members, err := data.ListOrgUsers(o.ID)
		if err != nil {
			return nil, err
		}
		for _, m := range members {
			if m.ServerUserID > 0 {
				out[m.ServerUserID] = true
			}
		}
	}
	out[uid] = true
	return out, nil
}

// accounts answers GET /api/address-books/accounts: the accounts the
// signed-in account may add as members, by name.
func (h *handlers) accounts(w http.ResponseWriter, r *http.Request) {
	uid, role, ok := h.caller(w, r)
	if !ok {
		return
	}
	sc, err := h.scope(uid, role)
	if err != nil {
		kit.ServerError(w, r, h.log, "Address book accounts error:", err)
		return
	}
	users, err := h.svc.DB().ListUsers()
	if err != nil {
		kit.ServerError(w, r, h.log, "Address book accounts error:", err)
		return
	}
	out := []accountJSON{}
	for _, u := range users {
		if u != nil && (sc == nil || sc[u.ID]) {
			out = append(out, accountJSON{ID: u.ID, Username: u.Username})
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Username) < strings.ToLower(out[j].Username) })
	kit.OK(w, r, out)
}

type bookBody struct {
	Name *string `json:"name"`
	Note *string `json:"note"`
	// SelfJoin lets devices add themselves with RustDesk's preset address
	// book options
	SelfJoin *bool `json:"self_join"`
}

// checked reads and checks a name and note; it answers 400 and reports
// false for a bad one.
func checked(w http.ResponseWriter, r *http.Request, name, note string) (string, string, bool) {
	name, err := abook.CheckName(name)
	if err != nil {
		kit.FailKey(w, r, http.StatusBadRequest, "address_books.name_invalid", "max", abook.MaxNameLen)
		return "", "", false
	}
	note, err = abook.CheckNote(note)
	if err != nil {
		kit.FailKey(w, r, http.StatusBadRequest, "address_books.note_invalid", "max", abook.MaxNoteLen)
		return "", "", false
	}
	return name, note, true
}

func (h *handlers) writeError(w http.ResponseWriter, r *http.Request, what string, err error) {
	switch {
	case errors.Is(err, abook.ErrNameTaken):
		kit.FailKey(w, r, http.StatusConflict, "address_books.name_taken")
	case errors.Is(err, abook.ErrNotFound):
		kit.FailKey(w, r, http.StatusNotFound, "address_books.not_found")
	default:
		kit.ServerError(w, r, h.log, what, err)
	}
}

// create answers POST /api/address-books with {name, note?}: a new book
// the signed-in account owns.
func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	uid, role, ok := h.caller(w, r)
	if !ok {
		return
	}
	var body bookBody
	if err := kit.Bind(r, &body); err != nil || body.Name == nil {
		kit.FailKey(w, r, http.StatusBadRequest, "address_books.name_invalid", "max", abook.MaxNameLen)
		return
	}
	note := ""
	if body.Note != nil {
		note = *body.Note
	}
	name, note, ok := checked(w, r, *body.Name, note)
	if !ok {
		return
	}
	book := &db.SharedAddressBook{Name: name, Note: note, OwnerID: uid}
	if err := h.svc.DB().CreateSharedAddressBook(book); err != nil {
		h.writeError(w, r, "Create address book error:", err)
		return
	}
	if body.SelfJoin != nil && *body.SelfJoin {
		if err := h.svc.DB().SetSharedAddressBookSelfJoin(book.GUID, true); err != nil {
			kit.ServerError(w, r, h.log, "Create address book error:", err)
			return
		}
		book.SelfJoin = true
	}
	h.d.Note(r, h.log, "address_book_created", fmt.Sprintf("Created shared address book %s (%s)", book.Name, book.GUID))
	m, _ := h.mayFor(book, uid, role)
	out, err := h.answer(book, m, &names{db: h.svc.DB(), seen: map[int64]string{}})
	if err != nil {
		kit.ServerError(w, r, h.log, "Address book members error:", err)
		return
	}
	kit.OK(w, r, out)
}

// update answers PATCH /api/address-books/{guid} with {name?, note?}.
func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	uid, role, ok := h.caller(w, r)
	if !ok {
		return
	}
	book, m := h.book(w, r, uid, role)
	if book == nil {
		return
	}
	if !m.manage {
		kit.FailKey(w, r, http.StatusForbidden, "address_books.no_full_control")
		return
	}
	var body bookBody
	if err := kit.Bind(r, &body); err != nil {
		kit.FailKey(w, r, http.StatusBadRequest, "address_books.name_invalid", "max", abook.MaxNameLen)
		return
	}
	name, note := book.Name, book.Note
	if body.Name != nil {
		name = *body.Name
	}
	if body.Note != nil {
		note = *body.Note
	}
	name, note, ok = checked(w, r, name, note)
	if !ok {
		return
	}
	if err := h.svc.DB().UpdateSharedAddressBook(book.GUID, name, note); err != nil {
		h.writeError(w, r, "Update address book error:", err)
		return
	}
	selfJoin := book.SelfJoin
	if body.SelfJoin != nil && *body.SelfJoin != book.SelfJoin {
		if err := h.svc.DB().SetSharedAddressBookSelfJoin(book.GUID, *body.SelfJoin); err != nil {
			h.writeError(w, r, "Update address book error:", err)
			return
		}
		selfJoin = *body.SelfJoin
	}
	h.d.Note(r, h.log, "address_book_updated", fmt.Sprintf("Changed shared address book %s (%s): name %s, devices may add themselves %v", book.Name, book.GUID, name, selfJoin))
	h.send(w, r, book.GUID, m)
}

// send answers with the book as it is stored now.
func (h *handlers) send(w http.ResponseWriter, r *http.Request, guid string, m may) {
	book, err := h.svc.DB().GetSharedAddressBook(guid)
	if err != nil || book == nil {
		kit.ServerError(w, r, h.log, "Get address book error:", err)
		return
	}
	out, err := h.answer(book, m, &names{db: h.svc.DB(), seen: map[int64]string{}})
	if err != nil {
		kit.ServerError(w, r, h.log, "Address book members error:", err)
		return
	}
	kit.OK(w, r, out)
}

// remove answers DELETE /api/address-books/{guid}.
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	uid, role, ok := h.caller(w, r)
	if !ok {
		return
	}
	book, m := h.book(w, r, uid, role)
	if book == nil {
		return
	}
	if !m.remove {
		kit.FailKey(w, r, http.StatusForbidden, "address_books.owner_only")
		return
	}
	if err := h.svc.DB().DeleteSharedAddressBook(book.GUID); err != nil {
		kit.ServerError(w, r, h.log, "Delete address book error:", err)
		return
	}
	h.d.Note(r, h.log, "address_book_deleted", fmt.Sprintf("Deleted shared address book %s (%s)", book.Name, book.GUID))
	kit.OK(w, r, nil)
}

type membersBody struct {
	Members []struct {
		ID   int64 `json:"id"`
		Rule int   `json:"rule"`
	} `json:"members"`
	// Owner gives a book whose owner was deleted a new one; only the
	// server-level roles send it.
	Owner *int64 `json:"owner"`
}

// members answers PUT /api/address-books/{guid}/members with
// {members:[{id, rule}]}: the book's members from now on. An account
// that is a member already may stay; a new one must be in the editor's
// scope.
func (h *handlers) members(w http.ResponseWriter, r *http.Request) {
	uid, role, ok := h.caller(w, r)
	if !ok {
		return
	}
	book, m := h.book(w, r, uid, role)
	if book == nil {
		return
	}
	if !m.manage {
		kit.FailKey(w, r, http.StatusForbidden, "address_books.no_full_control")
		return
	}
	var body membersBody
	if err := kit.Bind(r, &body); err != nil || len(body.Members) > maxMembers {
		kit.FailKey(w, r, http.StatusBadRequest, "address_books.members_invalid", "max", maxMembers)
		return
	}
	data := h.svc.DB()
	owner := book.OwnerID
	if body.Owner != nil && *body.Owner != owner {
		if !abook.ManagesAll(role) {
			kit.FailKey(w, r, http.StatusForbidden, "address_books.owner_only")
			return
		}
		if u, err := data.GetUserByID(*body.Owner); err != nil || u == nil {
			kit.FailKey(w, r, http.StatusBadRequest, "address_books.member_unknown")
			return
		}
		owner = *body.Owner
	}
	current, err := data.ListSharedAddressBookMembers(book.GUID)
	if err != nil {
		kit.ServerError(w, r, h.log, "Address book members error:", err)
		return
	}
	already := map[int64]bool{}
	for _, c := range current {
		already[c.UserID] = true
	}
	sc, err := h.scope(uid, role)
	if err != nil {
		kit.ServerError(w, r, h.log, "Address book accounts error:", err)
		return
	}
	seen := map[int64]bool{}
	next := []db.SharedAddressBookMember{}
	for _, mem := range body.Members {
		if !abook.ValidRule(mem.Rule) {
			kit.FailKey(w, r, http.StatusBadRequest, "address_books.rule_invalid")
			return
		}
		if mem.ID == owner || seen[mem.ID] {
			continue
		}
		if !already[mem.ID] && sc != nil && !sc[mem.ID] {
			kit.FailKey(w, r, http.StatusBadRequest, "address_books.member_unknown")
			return
		}
		if u, err := data.GetUserByID(mem.ID); err != nil || u == nil {
			kit.FailKey(w, r, http.StatusBadRequest, "address_books.member_unknown")
			return
		}
		seen[mem.ID] = true
		next = append(next, db.SharedAddressBookMember{GUID: book.GUID, UserID: mem.ID, Rule: mem.Rule})
	}
	if owner != book.OwnerID {
		if err := data.SetSharedAddressBookOwner(book.GUID, owner); err != nil {
			h.writeError(w, r, "Address book owner error:", err)
			return
		}
		h.d.Note(r, h.log, "address_book_owner_changed", fmt.Sprintf("Gave shared address book %s (%s) to account %d", book.Name, book.GUID, owner))
	}
	if err := data.SetSharedAddressBookMembers(book.GUID, next); err != nil {
		kit.ServerError(w, r, h.log, "Address book members error:", err)
		return
	}
	h.d.Note(r, h.log, "address_book_members_changed", fmt.Sprintf("Set the members of shared address book %s (%s): %d", book.Name, book.GUID, len(next)))
	// The editor's own rights after the change, for the answer
	book.OwnerID = owner
	m, err = h.mayFor(book, uid, role)
	if err != nil {
		kit.ServerError(w, r, h.log, "Address book rule error:", err)
		return
	}
	h.send(w, r, book.GUID, m)
}
