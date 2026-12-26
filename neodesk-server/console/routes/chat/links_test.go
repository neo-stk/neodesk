package chat

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// A file opens for who reads a conversation it is in; a computer's chat is
// read with Support chat and the computer in the account's scope. A file in no
// conversation opens for who sent it and the accounts that see every computer.
func TestFilesOpenWithTheirConversation(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		files := t.TempDir()
		hub, _ := scopedHub(t, db, func(_ context.Context, role, permission string) (bool, error) {
			return role == "operator" || permission == permTeam, nil
		})
		// Each of the conversations a file is in, "" for none, and who opens it
		for conv, want := range map[string]string{"dev1": "anna", "dev2": "ben", "": "admin", "operator:ben": "admin", "old:operator:ghost": "admin"} {
			if err := os.RemoveAll(filepath.Join(files, linksFolder)); err != nil {
				t.Fatal(err)
			}
			if conv != "" {
				if err := addLink(files, firstID, link{Conversation: conv}); err != nil {
					t.Fatal(err)
				}
			}
			var got []string
			for _, who := range []string{"anna", "ben", "cleo", "admin"} {
				user := scopeAccounts[who]
				if ok, err := mayDownload(ctx, files, hub.opts.Scope, &user, firstID, hub.MayRead); err != nil {
					t.Fatal(err)
				} else if ok {
					got = append(got, who)
				}
			}
			if strings.Join(got, " ") != want {
				t.Errorf("a file in %q opens for %q, want %q", conv, got, want)
			}
		}
	})
}
