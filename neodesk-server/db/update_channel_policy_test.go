package db

import (
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// TestDevelopmentUpdateChannelIsDropped: an update policy that chose
// Development builds has no channel after the next start, and keeps its
// other settings; a policy on Stable or Beta stays as it is (#379).
func TestDevelopmentUpdateChannelIsDropped(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		suffix := strings.ReplaceAll(t.Name(), "/", "-")
		dev, beta := "i379-dev-"+suffix, "i379-beta-"+suffix
		for _, id := range []string{dev, beta} {
			if err := database.CreateOrganization(&Organization{ID: id, Name: id, Slug: id, Settings: "{}", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() {
			for _, id := range []string{dev, beta} {
				_ = database.DeleteOrganization(id)
			}
		})
		if err := database.SetOrgSetting(dev, "policy_update", `{"auto_update":true,"channel":"dev"}`); err != nil {
			t.Fatal(err)
		}
		if err := database.SetOrgSetting(beta, "policy_update", `{"channel":"beta","auto_update":false}`); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := database.Migrate(); err != nil {
				t.Fatal(err)
			}
		}
		read := func(id string) string {
			v, err := database.GetOrgSetting(id, "policy_update")
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		if got, want := read(dev), `{"auto_update":true}`; got != want {
			t.Errorf("policy with Development builds: %s, want %s", got, want)
		}
		if got, want := read(beta), `{"channel":"beta","auto_update":false}`; got != want {
			t.Errorf("policy with Beta: %s, want %s", got, want)
		}
	})
}
