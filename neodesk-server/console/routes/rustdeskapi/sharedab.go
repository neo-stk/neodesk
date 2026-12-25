package rustdeskapi

// The address book API the apps use when the server has shared address
// books, as the server's API answers it (api/client_shared_ab.go): an
// empty POST /api/ab/personal answers the own book's GUID, and the apps
// then read and change each book entry by entry. The own book is the
// account's legacy book that GET and POST /api/ab read and write; the
// shared books are the server's (kit.Deps.AddressBooks). A change answers
// 200 with an empty body, an error {"error":...}.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/neodeskapp/neodesk/neodesk-server/addressbooks"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// ownBookLocks serialises the entry changes of one account's own book,
// which is stored whole and has no revision.
var ownBookLocks sync.Map // user id -> *sync.Mutex

func ownBookLock(id int64) *sync.Mutex {
	m, _ := ownBookLocks.LoadOrStore(id, &sync.Mutex{})
	return m.(*sync.Mutex)
}

type abError struct {
	Error string `json:"error"`
}

func abFail(w http.ResponseWriter, r *http.Request, status int, msg string) {
	kit.JSON(w, r, status, abError{Error: msg})
}

// bookUnread answers a book, or the device scope over it, that could not be
// read.
func (h *handlers) bookUnread(w http.ResponseWriter, r *http.Request, err error) {
	h.ab.Error("Error reading address book:", err.Error())
	abFail(w, r, http.StatusInternalServerError, "Internal error")
}

// abChangeFailed answers the error of an entry or tag change.
func (h *handlers) abChangeFailed(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, addressbooks.ErrNotFound):
		abFail(w, r, http.StatusNotFound, "Address book not found")
	case errors.Is(err, addressbooks.ErrEntryExists):
		abFail(w, r, http.StatusConflict, "This ID is in the address book already")
	case errors.Is(err, addressbooks.ErrNoEntry):
		abFail(w, r, http.StatusNotFound, "This ID is not in the address book")
	case errors.Is(err, addressbooks.ErrInvalidEntry):
		abFail(w, r, http.StatusBadRequest, "Invalid address book entry")
	case errors.Is(err, addressbooks.ErrInvalidTag):
		abFail(w, r, http.StatusBadRequest, "Invalid tag")
	case errors.Is(err, addressbooks.ErrTagExists):
		abFail(w, r, http.StatusConflict, "This tag is in the address book already")
	case errors.Is(err, addressbooks.ErrNoTag):
		abFail(w, r, http.StatusNotFound, "This tag is not in the address book")
	case errors.Is(err, addressbooks.ErrTooLarge):
		abFail(w, r, http.StatusRequestEntityTooLarge, "Address book too large")
	case errors.Is(err, addressbooks.ErrBusy):
		abFail(w, r, http.StatusConflict, "The address book is busy, try again")
	case errors.Is(err, addressbooks.ErrNoVault):
		abFail(w, r, http.StatusServiceUnavailable, "The server cannot store passwords")
	default:
		h.ab.Error("Address book change failed:", err.Error())
		abFail(w, r, http.StatusInternalServerError, "Internal error")
	}
}

// abBook is the book a request names: the account's own or a shared one
// with the account's rule on it.
type abBook struct {
	own    bool
	shared *addressbooks.Shared
}

// bookOf resolves the GUID of a request; it answers 404 or 500 and
// reports false for a book the account may not use.
func (h *handlers) bookOf(w http.ResponseWriter, r *http.Request, user *tokenUser, guid string) (abBook, bool) {
	guid = strings.TrimSpace(guid)
	if guid != "" && guid == addressbooks.PersonalGUID(user.Username) {
		return abBook{own: true}, true
	}
	if guid == "" || h.d.AddressBooks == nil || user.id() <= 0 {
		abFail(w, r, http.StatusNotFound, "Address book not found")
		return abBook{}, false
	}
	book, err := h.d.AddressBooks.Book(guid, user.id())
	if errors.Is(err, addressbooks.ErrNotFound) {
		abFail(w, r, http.StatusNotFound, "Address book not found")
		return abBook{}, false
	}
	if err != nil {
		h.ab.Error("Shared address book error:", err.Error())
		abFail(w, r, http.StatusInternalServerError, "Internal error")
		return abBook{}, false
	}
	return abBook{shared: book}, true
}

// writable answers 403 and reports false for a shared book the account
// may only read.
func writable(w http.ResponseWriter, r *http.Request, b abBook) bool {
	if b.own || (b.shared != nil && b.shared.Rule >= addressbooks.RuleReadWrite) {
		return true
	}
	abFail(w, r, http.StatusForbidden, "You may only read this address book")
	return false
}

// abSettings answers POST /api/ab/settings.
func (h *handlers) abSettings(w http.ResponseWriter, r *http.Request) {
	if user := h.tokenOrFail(w, r); user == nil {
		return
	}
	kit.JSON(w, r, http.StatusOK, map[string]int{"max_peer_one_ab": 0})
}

type abProfile struct {
	GUID  string `json:"guid"`
	Name  string `json:"name"`
	Owner string `json:"owner"`
	Note  string `json:"note"`
	Rule  int    `json:"rule"`
}

type abList[T any] struct {
	Total int `json:"total"`
	Data  []T `json:"data"`
}

// abSharedProfiles answers POST /api/ab/shared/profiles: the shared books
// the account owns or is a member of.
func (h *handlers) abSharedProfiles(w http.ResponseWriter, r *http.Request) {
	user := h.tokenOrFail(w, r)
	if user == nil {
		return
	}
	data := []abProfile{}
	if h.d.AddressBooks != nil {
		books, err := h.d.AddressBooks.BooksOf(user.id())
		if err != nil {
			h.ab.Error("Shared address books error:", err.Error())
			abFail(w, r, http.StatusInternalServerError, "Internal error")
			return
		}
		owners := map[int64]string{}
		for _, b := range books {
			name, known := owners[b.OwnerID]
			if !known {
				if u, err := h.d.AddressBooks.DB().GetUserByID(b.OwnerID); err == nil && u != nil {
					name = u.Username
				}
				owners[b.OwnerID] = name
			}
			data = append(data, abProfile{GUID: b.GUID, Name: b.Name, Owner: name, Note: b.Note, Rule: b.Rule})
		}
	}
	from, to := addressbooks.Page(r.URL.Query(), len(data))
	kit.JSON(w, r, http.StatusOK, abList[abProfile]{Total: len(data), Data: data[from:to]})
}

// ownBookView is the account's own book as GET /api/ab shows it.
func (h *handlers) ownBookView(ctx context.Context, user *tokenUser) (*addressbooks.Doc, error) {
	data, err := h.syncedAddressBook(ctx, user, "legacy")
	if err != nil {
		return nil, err
	}
	return addressbooks.Parse(data), nil
}

// sharedEntries are a shared book's entries as the account gets them:
// passwords only with device.connect for devices it sees, and without the
// server's devices outside its scope.
func (h *handlers) sharedEntries(ctx context.Context, user *tokenUser, book *addressbooks.Shared) ([]map[string]any, error) {
	// Removed ones too: an id that is missing here counts as typed
	all, scope, err := h.listDevices(ctx, user, goapi.DeviceFilters{IncludeDeleted: true})
	if err != nil {
		return nil, err
	}
	limit := h.limitOf(ctx, user, all, scope)
	mayConnect := false
	if h.d.Access != nil && !user.isPro() {
		ok, err := h.d.Access.RoleHasEffectivePermission(ctx, user.role(), "device.connect")
		mayConnect = err == nil && ok
	}
	peers := h.d.AddressBooks.EntriesFor(book, mayConnect, func(id string) bool { return allowedDevice(limit, id) })
	if scope == nil {
		return peers, nil
	}
	known := make([]any, len(all))
	for i, d := range all {
		if d != nil {
			known[i] = d.Get("id")
		}
	}
	raw, err := json.Marshal(map[string]any{"peers": peers})
	if err != nil {
		return nil, err
	}
	return addressbooks.Parse(devicegroups.FilterAddressBookPeersByScope(string(raw), scope.Has, known)).Peers(), nil
}

// abPeers answers POST /api/ab/peers?ab=<guid>: a page of the book's
// entries.
func (h *handlers) abPeers(w http.ResponseWriter, r *http.Request) {
	user := h.tokenOrFail(w, r)
	if user == nil {
		return
	}
	book, ok := h.bookOf(w, r, user, r.URL.Query().Get("ab"))
	if !ok {
		return
	}
	var peers []map[string]any
	if book.own {
		view, err := h.ownBookView(r.Context(), user)
		if err != nil {
			h.bookUnread(w, r, err)
			return
		}
		peers = view.Peers()
		for _, p := range peers {
			// The apps take a password only from a shared book's entry
			delete(p, "password")
		}
	} else {
		var err error
		if peers, err = h.sharedEntries(r.Context(), user, book.shared); err != nil {
			h.bookUnread(w, r, err)
			return
		}
	}
	from, to := addressbooks.Page(r.URL.Query(), len(peers))
	kit.JSON(w, r, http.StatusOK, abList[map[string]any]{Total: len(peers), Data: peers[from:to]})
}

// abTags answers POST /api/ab/tags/{guid}.
func (h *handlers) abTags(w http.ResponseWriter, r *http.Request) {
	user := h.tokenOrFail(w, r)
	if user == nil {
		return
	}
	book, ok := h.bookOf(w, r, user, r.PathValue("guid"))
	if !ok {
		return
	}
	if book.own {
		view, err := h.ownBookView(r.Context(), user)
		if err != nil {
			h.bookUnread(w, r, err)
			return
		}
		kit.JSON(w, r, http.StatusOK, view.Tags())
		return
	}
	kit.JSON(w, r, http.StatusOK, addressbooks.Parse(book.shared.Data).Tags())
}

// changeBook edits the book of a request: the own book stored whole (its
// entries' tags then go to the devices, as after POST /api/ab), a shared
// one over its revision.
func (h *handlers) changeBook(ctx context.Context, user *tokenUser, book abBook, change func(*addressbooks.Doc) error) error {
	if !book.own {
		return h.d.AddressBooks.Change(book.shared.GUID, change)
	}
	lock := ownBookLock(user.id())
	lock.Lock()
	defer lock.Unlock()
	stored, _, err := h.d.DeviceGroups.AddressBook(ctx, user.id(), "legacy")
	if err != nil {
		return err
	}
	text := ""
	if truthy(stored) {
		text = strOr(stored)
	}
	doc := addressbooks.Parse(text)
	if err := change(doc); err != nil {
		return err
	}
	out, err := doc.String()
	if err != nil {
		return err
	}
	if err := h.d.DeviceGroups.SaveAddressBook(ctx, user.id(), "legacy", out); err != nil {
		return err
	}
	h.syncTags(ctx, user, out, "legacy")
	return nil
}

// entryChange is the common part of the routes that change a book: the
// account, the book, the right to write, the body.
func (h *handlers) entryChange(w http.ResponseWriter, r *http.Request, body any) (*tokenUser, abBook, bool) {
	user := h.tokenOrFail(w, r)
	if user == nil {
		return nil, abBook{}, false
	}
	book, ok := h.bookOf(w, r, user, r.PathValue("guid"))
	if !ok || !writable(w, r, book) {
		return nil, abBook{}, false
	}
	if err := kit.Bind(r, body); err != nil {
		abFail(w, r, http.StatusBadRequest, "Invalid request body")
		return nil, abBook{}, false
	}
	return user, book, true
}

func abDone(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) }

// abPeerAdd answers POST /api/ab/peer/add/{guid}.
func (h *handlers) abPeerAdd(w http.ResponseWriter, r *http.Request) {
	var entry map[string]any
	user, book, ok := h.entryChange(w, r, &entry)
	if !ok {
		return
	}
	if !book.own {
		if err := h.d.AddressBooks.SealEntryPassword(book.shared.GUID, entry); err != nil {
			h.abChangeFailed(w, r, err)
			return
		}
	}
	if err := h.changeBook(r.Context(), user, book, func(d *addressbooks.Doc) error { return d.AddPeer(entry) }); err != nil {
		h.abChangeFailed(w, r, err)
		return
	}
	abDone(w)
}

// abPeerUpdate answers PUT /api/ab/peer/update/{guid}. An entry of the
// own book that only the merged view has is stored in the own book first.
func (h *handlers) abPeerUpdate(w http.ResponseWriter, r *http.Request) {
	var change map[string]any
	user, book, ok := h.entryChange(w, r, &change)
	if !ok {
		return
	}
	var merged map[string]any
	if book.own {
		view, err := h.ownBookView(r.Context(), user)
		if err != nil {
			h.bookUnread(w, r, err)
			return
		}
		for _, p := range view.Peers() {
			if addressbooks.PeerID(p) == addressbooks.PeerID(change) {
				delete(p, "password")
				merged = p
			}
		}
	} else if err := h.d.AddressBooks.SealEntryPassword(book.shared.GUID, change); err != nil {
		h.abChangeFailed(w, r, err)
		return
	}
	err := h.changeBook(r.Context(), user, book, func(d *addressbooks.Doc) error {
		err := d.UpdatePeer(change)
		if errors.Is(err, addressbooks.ErrNoEntry) && merged != nil {
			if err := d.AddPeer(merged); err != nil {
				return err
			}
			return d.UpdatePeer(change)
		}
		return err
	})
	if err != nil {
		h.abChangeFailed(w, r, err)
		return
	}
	abDone(w)
}

// abPeerDelete answers DELETE /api/ab/peer/{guid} with the IDs to remove.
func (h *handlers) abPeerDelete(w http.ResponseWriter, r *http.Request) {
	var ids []string
	user, book, ok := h.entryChange(w, r, &ids)
	if !ok {
		return
	}
	if err := h.changeBook(r.Context(), user, book, func(d *addressbooks.Doc) error { d.DeletePeers(ids); return nil }); err != nil {
		h.abChangeFailed(w, r, err)
		return
	}
	abDone(w)
}

type abTagBody struct {
	Name  string `json:"name"`
	Color int64  `json:"color"`
	Old   string `json:"old"`
	New   string `json:"new"`
}

func (h *handlers) abTagChange(change func(*addressbooks.Doc, abTagBody) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body abTagBody
		user, book, ok := h.entryChange(w, r, &body)
		if !ok {
			return
		}
		if err := h.changeBook(r.Context(), user, book, func(d *addressbooks.Doc) error { return change(d, body) }); err != nil {
			h.abChangeFailed(w, r, err)
			return
		}
		abDone(w)
	}
}

// abTagDelete answers DELETE /api/ab/tag/{guid} with the tags to remove.
func (h *handlers) abTagDelete(w http.ResponseWriter, r *http.Request) {
	var names []string
	user, book, ok := h.entryChange(w, r, &names)
	if !ok {
		return
	}
	if err := h.changeBook(r.Context(), user, book, func(d *addressbooks.Doc) error { d.DeleteTags(names); return nil }); err != nil {
		h.abChangeFailed(w, r, err)
		return
	}
	abDone(w)
}

// ownBookProbe answers the apps' empty POST /api/ab/personal with the own
// book's GUID.
func (h *handlers) ownBookProbe(w http.ResponseWriter, r *http.Request, user *tokenUser) {
	kit.JSON(w, r, http.StatusOK, map[string]string{"guid": addressbooks.PersonalGUID(user.Username)})
}
