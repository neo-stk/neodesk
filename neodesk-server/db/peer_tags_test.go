package db

import (
	"strings"
	"testing"
)

// TestListPeersByTagTakesWholeTags: a tag finds the devices that have it, not
// those with a longer one, in any case and with any character in it.
func TestListPeersByTagTakesWholeTags(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		for id, tags := range map[string]string{
			"TAG1": "prod", "TAG2": "lab, Prod ", "TAG3": "non-prod", "TAG4": "production,lab", "TAG5": "", "TAG6": `dom\srv,50%,a_b`, "TAG7": "500,axb",
		} {
			if err := database.UpsertPeer(&Peer{ID: id, Status: "OFFLINE"}); err != nil {
				t.Fatal(err)
			}
			if err := database.UpdatePeerTags(id, tags); err != nil {
				t.Fatal(err)
			}
		}
		for tag, want := range map[string]string{
			"prod": "TAG1,TAG2", " PROD ": "TAG1,TAG2", "lab": "TAG2,TAG4", `dom\srv`: "TAG6", "50%": "TAG6", "a_b": "TAG6", "pro": "", "": "", "lab,prod": "",
		} {
			peers, err := database.ListPeersByTag(tag)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, p := range peers {
				ids = append(ids, p.ID)
			}
			if got := strings.Join(ids, ","); got != want {
				t.Errorf("tag %q: devices %q, want %q", tag, got, want)
			}
		}
	})
}
