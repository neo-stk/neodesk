package db

import (
	"errors"
	"testing"
)

func TestSharedAddressBooksStoreMembersAndData(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		team := &SharedAddressBook{Name: "Team", Note: "front desk", OwnerID: 7}
		if err := store.CreateSharedAddressBook(team); err != nil {
			t.Fatal(err)
		}
		if team.GUID == "" {
			t.Fatal("CreateSharedAddressBook gave no guid")
		}
		if err := store.CreateSharedAddressBook(&SharedAddressBook{Name: "team"}); !errors.Is(err, ErrSharedAddressBookNameTaken) {
			t.Fatalf("second book named team: %v, want ErrSharedAddressBookNameTaken", err)
		}
		other := &SharedAddressBook{Name: "Alpha", OwnerID: 8}
		if err := store.CreateSharedAddressBook(other); err != nil {
			t.Fatal(err)
		}

		books, err := store.ListSharedAddressBooks()
		if err != nil || len(books) != 2 || books[0].Name != "Alpha" || books[1].Name != "Team" {
			t.Fatalf("books %+v %v; want Alpha then Team", books, err)
		}
		if books[1].Note != "front desk" || books[1].OwnerID != 7 || books[1].Data != "{}" || books[1].Rev != 0 {
			t.Errorf("Team read back as %+v", books[1])
		}

		if err := store.UpdateSharedAddressBook(other.GUID, "TEAM", ""); !errors.Is(err, ErrSharedAddressBookNameTaken) {
			t.Errorf("renaming Alpha to TEAM: %v, want ErrSharedAddressBookNameTaken", err)
		}
		if err := store.UpdateSharedAddressBook(team.GUID, "Team Desk", "new note"); err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateSharedAddressBook("missing", "x", ""); !errors.Is(err, ErrSharedAddressBookNotFound) {
			t.Errorf("update of a missing book: %v", err)
		}

		// Letter case counts in no script
		office := &SharedAddressBook{Name: "Büro Ä"}
		if err := store.CreateSharedAddressBook(office); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateSharedAddressBook(&SharedAddressBook{Name: "BÜRO ä"}); !errors.Is(err, ErrSharedAddressBookNameTaken) {
			t.Errorf("second book named BÜRO ä: %v, want ErrSharedAddressBookNameTaken", err)
		}
		if got, err := store.GetSharedAddressBookByName("BÜRO Ä"); err != nil || got == nil || got.GUID != office.GUID {
			t.Errorf("the book named BÜRO Ä: %+v %v, want Büro Ä", got, err)
		}
		if err := store.DeleteSharedAddressBook(office.GUID); err != nil {
			t.Fatal(err)
		}

		// Data is written over the revision that was read only
		if err := store.SaveSharedAddressBookData(team.GUID, `{"peers":[{"id":"1"}]}`, 0); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveSharedAddressBookData(team.GUID, `{"peers":[]}`, 0); !errors.Is(err, ErrSharedAddressBookChanged) {
			t.Errorf("write over an old revision: %v, want ErrSharedAddressBookChanged", err)
		}
		if err := store.SaveSharedAddressBookData("missing", `{}`, 0); !errors.Is(err, ErrSharedAddressBookNotFound) {
			t.Errorf("write to a missing book: %v", err)
		}
		got, err := store.GetSharedAddressBook(team.GUID)
		if err != nil || got == nil || got.Name != "Team Desk" || got.Note != "new note" || got.Rev != 1 || got.Data != `{"peers":[{"id":"1"}]}` {
			t.Fatalf("Team after the writes %+v %v", got, err)
		}

		if err := store.SetSharedAddressBookMembers(team.GUID, []SharedAddressBookMember{{UserID: 2, Rule: SharedAddressBookRuleRead}, {UserID: 3, Rule: SharedAddressBookRuleFullControl}}); err != nil {
			t.Fatal(err)
		}
		if err := store.SetSharedAddressBookMembers(other.GUID, []SharedAddressBookMember{{UserID: 2, Rule: SharedAddressBookRuleReadWrite}}); err != nil {
			t.Fatal(err)
		}
		if err := store.SetSharedAddressBookMembers(team.GUID, []SharedAddressBookMember{{UserID: 2, Rule: SharedAddressBookRuleReadWrite}}); err != nil {
			t.Fatal(err)
		}
		members, err := store.ListSharedAddressBookMembers(team.GUID)
		if err != nil || len(members) != 1 || members[0].UserID != 2 || members[0].Rule != SharedAddressBookRuleReadWrite {
			t.Errorf("Team members %+v %v; want only account 2 with read/write", members, err)
		}
		mine, err := store.ListSharedAddressBookMemberships(2)
		if err != nil || len(mine) != 2 {
			t.Errorf("memberships of account 2 %+v %v; want two", mine, err)
		}

		if err := store.DeleteSharedAddressBookMemberships(2); err != nil {
			t.Fatal(err)
		}
		if mine, _ := store.ListSharedAddressBookMemberships(2); len(mine) != 0 {
			t.Errorf("memberships of a deleted account: %+v", mine)
		}

		if err := store.SetSharedAddressBookMembers(team.GUID, []SharedAddressBookMember{{UserID: 4, Rule: SharedAddressBookRuleRead}}); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteSharedAddressBook(team.GUID); err != nil {
			t.Fatal(err)
		}
		if got, err := store.GetSharedAddressBook(team.GUID); err != nil || got != nil {
			t.Errorf("deleted book read back as %+v %v", got, err)
		}
		if mine, _ := store.ListSharedAddressBookMemberships(4); len(mine) != 0 {
			t.Errorf("members of a deleted book stay: %+v", mine)
		}
	})
}

// A deleted account keeps no rule on a shared address book and owns none:
// SQLite may hand its id to the next account.
func TestDeleteUserLeavesNoSharedAddressBookRights(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		gone := &User{Username: "leaver", PasswordHash: "x", Role: "operator"}
		if err := store.CreateUser(gone); err != nil {
			t.Fatal(err)
		}
		owned := &SharedAddressBook{Name: "Owned", OwnerID: gone.ID}
		joined := &SharedAddressBook{Name: "Joined", OwnerID: gone.ID + 1000}
		for _, b := range []*SharedAddressBook{owned, joined} {
			if err := store.CreateSharedAddressBook(b); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.SetSharedAddressBookMembers(joined.GUID, []SharedAddressBookMember{{UserID: gone.ID, Rule: SharedAddressBookRuleRead}}); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteUser(gone.ID); err != nil {
			t.Fatal(err)
		}
		if mine, _ := store.ListSharedAddressBookMemberships(gone.ID); len(mine) != 0 {
			t.Errorf("memberships after the account was deleted: %+v", mine)
		}
		if b, err := store.GetSharedAddressBook(owned.GUID); err != nil || b == nil || b.OwnerID != 0 {
			t.Errorf("book of a deleted account: %+v %v, want it kept without owner", b, err)
		}
	})
}
