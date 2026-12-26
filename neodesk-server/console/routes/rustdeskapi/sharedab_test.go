package rustdeskapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/addressbooks"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/devicevault"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// sharedBookWorld is a console with the server's database, whose accounts
// are the test accounts with the same ids, the key file of the device
// secrets, and a shared book "Team" of e2e_operator with e2e_viewer as a
// read-only member.
func sharedBookWorld(t *testing.T) (*routetest.World, *db.SQLiteDB, string) {
	t.Helper()
	data, err := db.OpenSQLite(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { data.Close() })
	if err := data.Migrate(); err != nil {
		t.Fatal(err)
	}
	byID := map[int64]string{}
	for role, id := range routetest.RoleIDs {
		byID[id] = role
	}
	for id := int64(1); id <= int64(len(byID)); id++ {
		u := &db.User{Username: "e2e_" + byID[id], PasswordHash: "x", Role: byID[id]}
		if err := data.CreateUser(u); err != nil || u.ID != id {
			t.Fatalf("create %s: id %d %v", u.Username, u.ID, err)
		}
	}
	vault, err := devicevault.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	book := &db.SharedAddressBook{Name: "Team", OwnerID: routetest.RoleIDs["operator"]}
	if err := data.CreateSharedAddressBook(book); err != nil {
		t.Fatal(err)
	}
	if err := data.SetSharedAddressBookMembers(book.GUID, []db.SharedAddressBookMember{{UserID: routetest.RoleIDs["viewer"], Rule: db.SharedAddressBookRuleRead}}); err != nil {
		t.Fatal(err)
	}
	w := routetest.New(t, routetest.Options{Data: data, DeviceVault: vault})
	return w, data, book.GUID
}

type entryList struct {
	Total int              `json:"total"`
	Data  []map[string]any `json:"data"`
}

// With the client API answering in this process (RUSTDESK_API_PROXY off),
// the apps get the own book's GUID from the empty probe and use shared
// books entry by entry, with the members' rules, as from the server's API
// (#486).
func TestClientAPIServesSharedAddressBooks(t *testing.T) {
	w, data, guid := sharedBookWorld(t)
	op, viewer, guest := clientToken(t, w, "operator"), clientToken(t, w, "viewer"), clientToken(t, w, "guest_issuer")
	do := func(method, path, body string, token []string) (int, string) {
		got := w.SignedOut().Do(method, path, body, append([]string{"Content-Type", "application/json"}, token...)...)
		return got.Status, got.Body
	}
	list := func(token []string) entryList {
		t.Helper()
		status, body := do("POST", "/api/ab/peers?current=1&pageSize=100&ab="+guid, "", token)
		var out entryList
		if status != 200 || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatalf("entries: %d %s", status, body)
		}
		return out
	}

	if status, body := do("POST", "/api/ab/personal", "", viewer); status != 200 || body != `{"guid":"`+addressbooks.PersonalGUID("e2e_viewer")+`"}` {
		t.Fatalf("own book probe: %d %s, want the own book's GUID", status, body)
	}
	if status, body := do("POST", "/api/ab/shared/profiles?current=1&pageSize=100", "", viewer); status != 200 ||
		body != `{"total":1,"data":[{"guid":"`+guid+`","name":"Team","owner":"e2e_operator","note":"","rule":1}]}` {
		t.Errorf("profiles of the read-only member: %d %s", status, body)
	}
	if status, body := do("POST", "/api/ab/shared/profiles", "", guest); status != 200 || body != `{"total":0,"data":[]}` {
		t.Errorf("profiles of an account that is no member: %d %s", status, body)
	}

	if status, body := do("POST", "/api/ab/peer/add/"+guid, `{"id":"123456789","alias":"Desk","password":"shared-pw"}`, op); status != 200 || body != "" {
		t.Fatalf("owner adds an entry: %d %q, want 200 and no body", status, body)
	}
	if stored, _ := data.GetSharedAddressBook(guid); stored == nil || strings.Contains(stored.Data, "shared-pw") || !strings.Contains(stored.Data, addressbooks.SealedKey) {
		t.Errorf("stored book: %+v, want the password sealed", stored)
	}
	if got := list(op); got.Total != 1 || got.Data[0]["alias"] != "Desk" || got.Data[0]["password"] != "shared-pw" {
		t.Errorf("entries for the owner, an operator: %+v, want the password opened", got)
	}
	if got := list(viewer); got.Total != 1 || got.Data[0]["password"] != nil {
		t.Errorf("entries for a viewer: %+v, want no password", got)
	}
	if status, _ := do("POST", "/api/ab/peer/add/"+guid, `{"id":"987654321"}`, viewer); status != 403 {
		t.Errorf("read-only member adds: %d, want 403", status)
	}
	if status, _ := do("POST", "/api/ab/peers?ab="+guid, "", guest); status != 404 {
		t.Errorf("an account that is no member reads: %d, want 404", status)
	}
	for _, call := range [][3]string{
		{"POST", "/api/ab/tag/add/", `{"name":"Front","color":5}`},
		{"PUT", "/api/ab/peer/update/", `{"id":"123456789","tags":["Front"]}`},
		{"PUT", "/api/ab/tag/rename/", `{"old":"Front","new":"Desk"}`},
	} {
		if status, body := do(call[0], call[1]+guid, call[2], op); status != 200 || body != "" {
			t.Fatalf("%s %s: %d %s", call[0], call[1], status, body)
		}
	}
	if status, body := do("POST", "/api/ab/tags/"+guid, "", viewer); status != 200 || body != `[{"name":"Desk","color":5}]` {
		t.Errorf("tags: %d %s", status, body)
	}
	if status, _ := do("DELETE", "/api/ab/peer/"+guid, `["123456789"]`, op); status != 200 {
		t.Errorf("delete: %d", status)
	}
	if got := list(viewer); got.Total != 0 {
		t.Errorf("entries after the delete: %+v", got)
	}

	// The own book through the entry API is the book GET /api/ab shows
	own := addressbooks.PersonalGUID("e2e_operator")
	if status, body := do("POST", "/api/ab/peer/add/"+own, `{"id":"555000111","alias":"Home PC"}`, op); status != 200 {
		t.Fatalf("add to the own book: %d %s", status, body)
	}
	if status, body := do("GET", "/api/ab", "", op); status != 200 || !strings.Contains(body, "Home PC") {
		t.Errorf("GET /api/ab after an add through the entry API: %d %s", status, body)
	}
	if status, _ := do("POST", "/api/ab/peers?ab="+own, "", viewer); status != 404 {
		t.Errorf("another account reads the own book: %d, want 404", status)
	}
}

// A change through the console's client port and one that holds the own
// book as the server's API does are both kept when they come at the same
// moment.
func TestOwnBookKeepsChangesOfBothPorts(t *testing.T) {
	w, _, _ := sharedBookWorld(t)
	op := clientToken(t, w, "operator")
	ctx, userID := context.Background(), routetest.RoleIDs["operator"]
	books := devicegroups.New(devicegroups.Options{DB: w.DB})
	const rounds = 20
	done := make(chan error, 1)
	go func() {
		done <- func() error {
			for i := range rounds {
				unlock := addressbooks.LockPersonal("e2e_operator")
				stored, _, err := books.AddressBook(ctx, userID, "legacy")
				text, _ := stored.(string)
				doc := addressbooks.Parse(text)
				if err == nil {
					err = doc.AddPeer(map[string]any{"id": fmt.Sprintf("SERVER%02d", i)})
				}
				if err == nil {
					text, err = doc.String()
				}
				if err == nil {
					err = books.SaveAddressBook(ctx, userID, "legacy", text)
				}
				unlock()
				if err != nil {
					return err
				}
			}
			return nil
		}()
	}()
	own := addressbooks.PersonalGUID("e2e_operator")
	for i := range rounds {
		if got := w.SignedOut().Do("POST", "/api/ab/peer/add/"+own, fmt.Sprintf(`{"id":"CONSOLE%02d"}`, i), op...); got.Status != 200 {
			t.Errorf("add: %d %s", got.Status, got.Body)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	stored, _, err := books.AddressBook(ctx, userID, "legacy")
	text, _ := stored.(string)
	if n := len(addressbooks.Parse(text).Peers()); err != nil || n != 2*rounds {
		t.Errorf("%d entries (%v), want all %d", n, err, 2*rounds)
	}
}

// An app that stores its whole book while an entry changes waits for that
// change and is not overwritten by it.
func TestWholeOwnBookIsKeptBesideAnEntryChange(t *testing.T) {
	w, _, _ := sharedBookWorld(t)
	op := clientToken(t, w, "operator")
	ctx, userID := context.Background(), routetest.RoleIDs["operator"]
	books := devicegroups.New(devicegroups.Options{DB: w.DB})
	unlock := addressbooks.LockPersonal("e2e_operator")
	saved := make(chan routetest.Answer, 1)
	go func() {
		saved <- w.SignedOut().Do("POST", "/api/ab", `{"data":"{\"peers\":[{\"id\":\"WHOLE01\"}]}"}`, op...)
	}()
	select {
	case got := <-saved:
		t.Errorf("stored during the change of an entry: %d %s", got.Status, got.Body)
		saved <- got
	case <-time.After(200 * time.Millisecond):
	}
	if err := books.SaveAddressBook(ctx, userID, "legacy", `{"peers":[{"id":"ENTRY01"}]}`); err != nil {
		t.Error(err)
	}
	unlock()
	if got := <-saved; got.Status != 200 {
		t.Errorf("save: %d %s", got.Status, got.Body)
	}
	if stored, _, err := books.AddressBook(ctx, userID, "legacy"); err != nil || !strings.Contains(fmt.Sprint(stored), "WHOLE01") {
		t.Errorf("stored book: %v (%v), want the one the app saved", stored, err)
	}
}
