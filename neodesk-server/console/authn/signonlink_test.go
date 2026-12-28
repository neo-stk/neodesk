package authn

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	serverdb "github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Of several people whose first SAML sign-ins name the same account at the
// same time, one gets it.
func TestSAMLUsersOfOneNameAtOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s, _, _ := testService(t, db, nil)
		addUser(t, s, "ada", "Strong-Pass-1!", "viewer", providerSAML)
		errs := make([]error, 8)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() {
				_, errs[i] = s.SAMLUser(context.Background(), "ada", "", false, false, serverdb.SignOnLink{Provider: "saml idp ", Subject: fmt.Sprint(i)})
			})
		}
		wg.Wait()
		in := 0
		for _, err := range errs {
			if err == nil {
				in++
			} else if !errors.Is(err, ErrLinkedToAnother) {
				t.Error(err)
			}
		}
		if in != 1 {
			t.Errorf("%d of them signed in: %v", in, errs)
		}
	})
}
