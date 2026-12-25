package api

// The address book API the apps use when the server has shared address
// books (RustDesk's "new" address book API): the apps ask for their own
// book's GUID with an empty POST /api/ab/personal, list the shared books
// they may use with POST /api/ab/shared/profiles, and then read and change
// each book entry by entry with the GUID in the path or query.
//
//	POST   /api/ab/settings              {"max_peer_one_ab":0}
//	POST   /api/ab/shared/profiles       {"total":n,"data":[{guid,name,owner,note,rule}]}
//	POST   /api/ab/peers?ab=&current=&pageSize=   {"total":n,"data":[entry]}
//	POST   /api/ab/tags/{guid}           [{name,color}]
//	POST   /api/ab/peer/add/{guid}       entry
//	PUT    /api/ab/peer/update/{guid}    {id, fields that change}
//	DELETE /api/ab/peer/{guid}           [id]
//	POST   /api/ab/tag/add/{guid}        {name,color}
//	PUT    /api/ab/tag/rename/{guid}     {old,new}
//	PUT    /api/ab/tag/update/{guid}     {name,color}
//	DELETE /api/ab/tag/{guid}            [name]
//
// A change answers 200 with an empty body, or {"error":...}. The own
// book is the account's whole-book address book ("legacy", the one
// GET and POST /api/ab read and write), so apps of both kinds see the same
// entries. A shared book is read by its owner and members; read/write and
// full control may change its entries and tags. Its passwords are sealed
// with the device secrets' key and handed out, as for organizations'
// books, only to callers that hold device.connect and see the device.

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"

	"github.com/neodeskapp/neodesk/neodesk-server/addressbooks"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// sharedABBodyLimit is the largest request body of an entry or tag change:
// 65,536 bytes, a cap the refusal ("Invalid request body") doesn't name.
const sharedABBodyLimit = 64 << 10

// personalABLocks serialises the entry changes of one account's own book,
// which is stored whole and has no revision.
var personalABLocks sync.Map // username -> *sync.Mutex

func personalABLock(username string) *sync.Mutex {
	m, _ := personalABLocks.LoadOrStore(username, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// sharedABCaller is the signed-in account of a request to the entry API;
// it answers 401 and reports false when there is none.
func (s *Server) sharedABCaller(w http.ResponseWriter, r *http.Request) (username, role string, userID int64, ok bool) {
	username, role = getUsernameFromCtx(r), getRoleFromCtx(r)
	if username == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Not authenticated"})
		return "", "", 0, false
	}
	if user, isUser := r.Context().Value(ctxKeyUser).(*db.User); isUser && user != nil {
		userID = user.ID
	}
	return username, role, userID, true
}

// sharedABService is the shared books on the server's database, with the
// device secrets' key file for their passwords.
func (s *Server) sharedABService() *addressbooks.Service {
	svc := addressbooks.New(s.db)
	if s.deviceVault != nil {
		svc = svc.WithVault(s.deviceVault)
	}
	return svc
}

// abError answers a change the apps show as {"error":...}.
func abError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// abDone answers a change that went through: 200 with an empty body, the
// only success the apps accept.
func abDone(w http.ResponseWriter) {
	w.WriteHeader(http.StatusOK)
}

// abChangeError answers the error of an entry or tag change.
func abChangeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, addressbooks.ErrNotFound):
		abError(w, http.StatusNotFound, "Address book not found")
	case errors.Is(err, addressbooks.ErrEntryExists):
		abError(w, http.StatusConflict, "This ID is in the address book already")
	case errors.Is(err, addressbooks.ErrNoEntry):
		abError(w, http.StatusNotFound, "This ID is not in the address book")
	case errors.Is(err, addressbooks.ErrInvalidEntry):
		abError(w, http.StatusBadRequest, "Invalid address book entry")
	case errors.Is(err, addressbooks.ErrInvalidTag):
		abError(w, http.StatusBadRequest, "Invalid tag")
	case errors.Is(err, addressbooks.ErrTagExists):
		abError(w, http.StatusConflict, "This tag is in the address book already")
	case errors.Is(err, addressbooks.ErrNoTag):
		abError(w, http.StatusNotFound, "This tag is not in the address book")
	case errors.Is(err, addressbooks.ErrTooLarge):
		abError(w, http.StatusRequestEntityTooLarge, "Address book too large")
	case errors.Is(err, addressbooks.ErrBusy):
		abError(w, http.StatusConflict, "The address book is busy, try again")
	case errors.Is(err, errNoOrgVault), errors.Is(err, addressbooks.ErrNoVault):
		abError(w, http.StatusServiceUnavailable, "The server cannot store passwords")
	default:
		log.Printf("[api] address book change: %v", err)
		abError(w, http.StatusInternalServerError, "Internal error")
	}
}

// readABBody decodes a change's JSON body into v; it answers 400 and
// reports false when it does not parse.
func readABBody(w http.ResponseWriter, r *http.Request, v any) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, sharedABBodyLimit+1))
	if err != nil || len(body) > sharedABBodyLimit {
		abError(w, http.StatusBadRequest, "Invalid request body")
		return false
	}
	if err := json.Unmarshal(body, v); err != nil {
		abError(w, http.StatusBadRequest, "Invalid request body")
		return false
	}
	return true
}

// handleClientABSettings answers POST /api/ab/settings: no limit on the
// entries of one book besides its size.
func (s *Server) handleClientABSettings(w http.ResponseWriter, r *http.Request) {
	if _, _, _, ok := s.sharedABCaller(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"max_peer_one_ab": 0})
}

// handleClientABSharedProfiles answers POST /api/ab/shared/profiles: the
// shared books the account owns or is a member of, a page at a time.
func (s *Server) handleClientABSharedProfiles(w http.ResponseWriter, r *http.Request) {
	_, _, userID, ok := s.sharedABCaller(w, r)
	if !ok {
		return
	}
	books, err := s.sharedABService().BooksOf(userID)
	if err != nil {
		log.Printf("[api] shared address books of user %d: %v", userID, err)
		abError(w, http.StatusInternalServerError, "Internal error")
		return
	}
	owners := map[int64]string{}
	data := make([]map[string]any, 0, len(books))
	for _, b := range books {
		name, known := owners[b.OwnerID]
		if !known {
			if u, err := s.db.GetUserByID(b.OwnerID); err == nil && u != nil {
				name = u.Username
			}
			owners[b.OwnerID] = name
		}
		data = append(data, map[string]any{"guid": b.GUID, "name": b.Name, "owner": name, "note": b.Note, "rule": b.Rule})
	}
	from, to := addressbooks.Page(r.URL.Query(), len(data))
	writeJSON(w, http.StatusOK, map[string]any{"total": len(data), "data": data[from:to]})
}

// personalABView is the account's own book as GET /api/ab shows it: the
// stored book with its organizations' books merged in, the server's tags
// and the device scope applied.
func (s *Server) personalABView(r *http.Request, username, role string) (string, error) {
	data, err := s.db.GetAddressBook(username, "legacy")
	if err != nil {
		return "", err
	}
	data = s.mergeOrgAddressBooksIntoAB(r, data)
	data = s.injectOrgPeerCredentialsIntoAB(r, data)
	if !auth.IsProRole(role) {
		// Merge admin-set tags from peers table into AB (tag sync)
		data = s.mergeAdminTagsIntoAB(data)
		// RustDesk legacy AB reads tags from GET /api/ab (not /api/ab/tags).
		data = s.syncServerTagsIntoAddressBook(data, r, username, role)
	}
	// Enforce device-group / folder ACL on Address Book peers (org merge + stale entries).
	if data, err = s.applyDeviceScopeToAddressBook(r, username, role, data); err != nil {
		return "", err
	}
	return normalizeAddressBookResponse(data), nil
}

// abBook is the book a request names: the account's own or a shared one
// with the account's rule on it.
type abBook struct {
	personal bool
	shared   *addressbooks.Shared
}

// sharedABBook resolves the GUID of a request; it answers 404 or 500 and
// reports false for a book the account may not use.
func (s *Server) sharedABBook(w http.ResponseWriter, guid, username string, userID int64) (abBook, bool) {
	guid = strings.TrimSpace(guid)
	if guid != "" && guid == addressbooks.PersonalGUID(username) {
		return abBook{personal: true}, true
	}
	if guid == "" || userID <= 0 {
		abError(w, http.StatusNotFound, "Address book not found")
		return abBook{}, false
	}
	book, err := s.sharedABService().Book(guid, userID)
	if errors.Is(err, addressbooks.ErrNotFound) {
		abError(w, http.StatusNotFound, "Address book not found")
		return abBook{}, false
	}
	if err != nil {
		log.Printf("[api] shared address book %s: %v", guid, err)
		abError(w, http.StatusInternalServerError, "Internal error")
		return abBook{}, false
	}
	return abBook{shared: book}, true
}

// canWrite answers 403 and reports false for a shared book the account
// may only read.
func (b abBook) canWrite(w http.ResponseWriter) bool {
	if b.personal || (b.shared != nil && b.shared.Rule >= addressbooks.RuleReadWrite) {
		return true
	}
	abError(w, http.StatusForbidden, "You may only read this address book")
	return false
}

// sharedABEntries are a shared book's entries as a caller gets them:
// without the sealed passwords, with the password opened for a caller
// that holds device.connect and sees the device, and without the devices
// of this server outside the caller's scope. A scope that can't be read is
// an error.
func (s *Server) sharedABEntries(r *http.Request, username, role string, book *addressbooks.Shared) ([]map[string]any, error) {
	peers := s.sharedABService().EntriesFor(book, s.roleHolds(role, auth.PermDeviceConnect), func(id string) bool {
		visible, err := s.deviceVisible(r, id)
		return err == nil && visible
	})
	raw, err := json.Marshal(map[string]any{"peers": peers})
	if err != nil {
		return nil, err
	}
	data, err := s.applyDeviceScopeToAddressBook(r, username, role, string(raw))
	if err != nil {
		return nil, err
	}
	return addressbooks.Parse(data).Peers(), nil
}

// changePersonalAB edits the account's own stored book and copies the
// tags of its entries to the devices, as POST /api/ab does.
func (s *Server) changePersonalAB(r *http.Request, username string, change func(*addressbooks.Doc) error) error {
	lock := personalABLock(username)
	lock.Lock()
	defer lock.Unlock()
	data, err := s.db.GetAddressBook(username, "legacy")
	if err != nil {
		return err
	}
	doc := addressbooks.Parse(data)
	if err := change(doc); err != nil {
		return err
	}
	out, err := doc.String()
	if err != nil {
		return err
	}
	if err := s.db.SaveAddressBook(username, "legacy", out); err != nil {
		return err
	}
	s.syncAddressBookTagsToPeers(r, "legacy", out)
	return nil
}

// changeAB edits the book of the request.
func (s *Server) changeAB(r *http.Request, username string, book abBook, change func(*addressbooks.Doc) error) error {
	if book.personal {
		return s.changePersonalAB(r, username, change)
	}
	return s.sharedABService().Change(book.shared.GUID, change)
}

// handleClientABPeers answers POST /api/ab/peers?ab=<guid>: a page of
// the book's entries.
func (s *Server) handleClientABPeers(w http.ResponseWriter, r *http.Request) {
	username, role, userID, ok := s.sharedABCaller(w, r)
	if !ok {
		return
	}
	book, ok := s.sharedABBook(w, r.URL.Query().Get("ab"), username, userID)
	if !ok {
		return
	}
	var peers []map[string]any
	if book.personal {
		view, err := s.personalABView(r, username, role)
		if err != nil {
			log.Printf("[api] own address book of %s: %v", username, err)
			abError(w, http.StatusInternalServerError, "Internal error")
			return
		}
		peers = addressbooks.Parse(view).Peers()
		for _, p := range peers {
			// The apps take a password only from a shared book's entry
			delete(p, "password")
		}
	} else {
		var err error
		if peers, err = s.sharedABEntries(r, username, role, book.shared); err != nil {
			log.Printf("[api] shared address book %s for %s: %v", book.shared.GUID, username, err)
			abError(w, http.StatusInternalServerError, "Internal error")
			return
		}
	}
	from, to := addressbooks.Page(r.URL.Query(), len(peers))
	writeJSON(w, http.StatusOK, map[string]any{"total": len(peers), "data": peers[from:to]})
}

// handleClientABTags answers POST /api/ab/tags/{guid}: the book's tags
// with their colours.
func (s *Server) handleClientABTags(w http.ResponseWriter, r *http.Request) {
	username, role, userID, ok := s.sharedABCaller(w, r)
	if !ok {
		return
	}
	book, ok := s.sharedABBook(w, r.PathValue("guid"), username, userID)
	if !ok {
		return
	}
	var tags []addressbooks.Tag
	if book.personal {
		view, err := s.personalABView(r, username, role)
		if err != nil {
			log.Printf("[api] own address book of %s: %v", username, err)
			abError(w, http.StatusInternalServerError, "Internal error")
			return
		}
		tags = addressbooks.Parse(view).Tags()
	} else {
		tags = addressbooks.Parse(book.shared.Data).Tags()
	}
	writeJSON(w, http.StatusOK, tags)
}

// handleClientABPeerAdd answers POST /api/ab/peer/add/{guid}.
func (s *Server) handleClientABPeerAdd(w http.ResponseWriter, r *http.Request) {
	username, _, userID, ok := s.sharedABCaller(w, r)
	if !ok {
		return
	}
	book, ok := s.sharedABBook(w, r.PathValue("guid"), username, userID)
	if !ok || !book.canWrite(w) {
		return
	}
	var entry map[string]any
	if !readABBody(w, r, &entry) {
		return
	}
	if !book.personal {
		if err := s.sharedABService().SealEntryPassword(book.shared.GUID, entry); err != nil {
			abChangeError(w, err)
			return
		}
	}
	if err := s.changeAB(r, username, book, func(d *addressbooks.Doc) error { return d.AddPeer(entry) }); err != nil {
		abChangeError(w, err)
		return
	}
	abDone(w)
}

// handleClientABPeerUpdate answers PUT /api/ab/peer/update/{guid}. An
// entry of the own book that only the merged organization books have is
// stored in the own book first, as the whole-book API does.
func (s *Server) handleClientABPeerUpdate(w http.ResponseWriter, r *http.Request) {
	username, role, userID, ok := s.sharedABCaller(w, r)
	if !ok {
		return
	}
	book, ok := s.sharedABBook(w, r.PathValue("guid"), username, userID)
	if !ok || !book.canWrite(w) {
		return
	}
	var change map[string]any
	if !readABBody(w, r, &change) {
		return
	}
	if !book.personal {
		if err := s.sharedABService().SealEntryPassword(book.shared.GUID, change); err != nil {
			abChangeError(w, err)
			return
		}
	}
	var merged map[string]any
	if book.personal {
		if view, err := s.personalABView(r, username, role); err == nil {
			for _, p := range addressbooks.Parse(view).Peers() {
				if addressbooks.PeerID(p) == addressbooks.PeerID(change) {
					delete(p, "password")
					merged = p
				}
			}
		}
	}
	err := s.changeAB(r, username, book, func(d *addressbooks.Doc) error {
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
		abChangeError(w, err)
		return
	}
	abDone(w)
}

// handleClientABPeerDelete answers DELETE /api/ab/peer/{guid} with the
// IDs to remove as a JSON list.
func (s *Server) handleClientABPeerDelete(w http.ResponseWriter, r *http.Request) {
	username, _, userID, ok := s.sharedABCaller(w, r)
	if !ok {
		return
	}
	book, ok := s.sharedABBook(w, r.PathValue("guid"), username, userID)
	if !ok || !book.canWrite(w) {
		return
	}
	var ids []string
	if !readABBody(w, r, &ids) {
		return
	}
	if err := s.changeAB(r, username, book, func(d *addressbooks.Doc) error { d.DeletePeers(ids); return nil }); err != nil {
		abChangeError(w, err)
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

// handleClientABTagAdd answers POST /api/ab/tag/add/{guid}.
func (s *Server) handleClientABTagAdd(w http.ResponseWriter, r *http.Request) {
	s.changeABTag(w, r, func(d *addressbooks.Doc, b abTagBody) error { return d.AddTag(b.Name, b.Color) })
}

// handleClientABTagRename answers PUT /api/ab/tag/rename/{guid}.
func (s *Server) handleClientABTagRename(w http.ResponseWriter, r *http.Request) {
	s.changeABTag(w, r, func(d *addressbooks.Doc, b abTagBody) error { return d.RenameTag(b.Old, b.New) })
}

// handleClientABTagUpdate answers PUT /api/ab/tag/update/{guid}.
func (s *Server) handleClientABTagUpdate(w http.ResponseWriter, r *http.Request) {
	s.changeABTag(w, r, func(d *addressbooks.Doc, b abTagBody) error { return d.SetTagColor(b.Name, b.Color) })
}

func (s *Server) changeABTag(w http.ResponseWriter, r *http.Request, change func(*addressbooks.Doc, abTagBody) error) {
	username, _, userID, ok := s.sharedABCaller(w, r)
	if !ok {
		return
	}
	book, ok := s.sharedABBook(w, r.PathValue("guid"), username, userID)
	if !ok || !book.canWrite(w) {
		return
	}
	var body abTagBody
	if !readABBody(w, r, &body) {
		return
	}
	if err := s.changeAB(r, username, book, func(d *addressbooks.Doc) error { return change(d, body) }); err != nil {
		abChangeError(w, err)
		return
	}
	abDone(w)
}

// handleClientABTagDelete answers DELETE /api/ab/tag/{guid} with the tags
// to remove as a JSON list.
func (s *Server) handleClientABTagDelete(w http.ResponseWriter, r *http.Request) {
	username, _, userID, ok := s.sharedABCaller(w, r)
	if !ok {
		return
	}
	book, ok := s.sharedABBook(w, r.PathValue("guid"), username, userID)
	if !ok || !book.canWrite(w) {
		return
	}
	var names []string
	if !readABBody(w, r, &names) {
		return
	}
	if err := s.changeAB(r, username, book, func(d *addressbooks.Doc) error { d.DeleteTags(names); return nil }); err != nil {
		abChangeError(w, err)
		return
	}
	abDone(w)
}
