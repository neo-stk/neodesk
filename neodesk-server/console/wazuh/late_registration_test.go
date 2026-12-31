package wazuh

import (
	"errors"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Wazuh gives a registration up and does it all the same (3021): the install
// says so, and the next one goes on with that agent, known by its key.
func TestAnInstallTakesOverItsLateRegistration(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := rolloutFleet(t, db)
		ctx := t.Context()
		name := AgentNameFor("PC 01", "100000001")
		req := InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Groups: []string{"office"}}
		f.mu.Lock()
		f.reg.late = 1
		f.mu.Unlock()
		_, err := fl.s.InstallAgent(ctx, req)
		var unfinished *RegistrationUnfinishedError
		if !errors.As(err, &unfinished) || unfinished.Name != name || refusalCode(err) != CodeRegistrationPending {
			t.Fatalf("the late registration: %v", err)
		}
		fl.next()
		view, err := fl.s.InstallAgent(ctx, req)
		if err != nil {
			t.Fatalf("the next install: %v", err)
		}
		if got := agentsNamed(f, name); len(got) != 1 || view.AgentID != got[0] || len(f.removed()) != 0 {
			t.Errorf("agents of the name %v, the install's %s, removed %v", got, view.AgentID, f.removed())
		}
		if len(fl.s.unanswered) != 0 {
			t.Errorf("still remembered: %d names", len(fl.s.unanswered))
		}
	})
}

// Somebody else registers the name while NeoDesk's own request is lost: the
// next install leaves that agent alone and names it.
func TestALateRegistrationIsNotMistakenForAnother(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := rolloutFleet(t, db)
		ctx := t.Context()
		name := AgentNameFor("PC 01", "100000001")
		req := InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}
		f.mu.Lock()
		f.reg.late, f.reg.lost = 1, true
		f.mu.Unlock()
		if _, err := fl.s.InstallAgent(ctx, req); !errors.Is(err, ErrRegistrationPending) {
			t.Fatalf("the lost registration: %v", err)
		}
		f.mu.Lock()
		f.agents = append(f.agents, Agent{ID: "055", Name: name, Status: "never_connected", RegisterIP: "any", IP: "any", DateAdd: "2027-01-01T00:00:00+00:00"})
		f.reg.keys["055"] = testKeyOf("055")
		f.mu.Unlock()
		fl.next()
		_, err := fl.s.InstallAgent(ctx, req)
		var taken *NameTakenError
		if !errors.As(err, &taken) || taken.Name != name {
			t.Errorf("somebody else's agent: %v", err)
		}
		if got := agentsNamed(f, name); len(got) != 1 || got[0] != "055" || len(f.removed()) != 0 {
			t.Errorf("agents of the name %v, removed %v", got, f.removed())
		}
	})
}
