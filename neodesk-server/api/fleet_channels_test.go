package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// A workflow step sends only to channels its account reaches: saving
// another one is refused, one that is saved already stays and is left out
// when the workflow runs, with a line that says so, and so is one whose limit doesn't take in the
// step. When it can't be told, no picked channel gets anything.
func TestAWorkflowStepReachesItsAccountsChannelsOnly(t *testing.T) {
	srv, _ := fleetServer(t)
	bus := events.NewBus()
	srv.SetEventBus(bus)
	sub := bus.SubscribeBuffered("", 16)
	defer bus.Unsubscribe(sub)
	sent := func() (out []string) {
		for {
			select {
			case ev := <-sub.Ch:
				if ev.Type == events.EventWorkflowMessage {
					out = append(out, ev.Data["channels"])
				}
			default:
				return out
			}
		}
	}
	// the console's call for its signed-in account
	alice := Identity{Username: consoleBridge.Username, Role: consoleBridge.Role, Actor: "alice"}
	srv.SetFleetPermission(func(context.Context, string, string, string) (bool, error) { return true, nil })
	var foreign, unfit []string
	var broken error
	srv.SetFleetChannels(func(_ context.Context, account, _ string, ids []string) ([]string, error) {
		if account != "alice" {
			t.Errorf("asked for the account %q", account)
		}
		return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !slices.Contains(foreign, id) }), broken
	}, func(_ context.Context, _ string, _, ids []string) ([]string, error) {
		return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !slices.Contains(unfit, id) }), nil
	})
	wf := func(channels string) string {
		return `{"name":"Note","nodes":[{"id":"n1","type":"trigger_manual","config":{"targets":"PEERAAA1"}},
			{"id":"n2","type":"action_message","label":"Tell","config":{"message":"hi","channels":"` + channels + `"}}],
			"connections":[{"from":"n1","to":"n2"}]}`
	}
	status, body := callAs(t, srv, alice, http.MethodPost, "/api/fleet/workflows", wf("mine, later"))
	if status != http.StatusCreated {
		t.Fatalf("saved with channels of its own: %d %s", status, body)
	}
	id := strings.TrimFunc(body[strings.Index(body, `"id":`)+5:][:3], func(r rune) bool { return r < '0' || r > '9' })
	if _, err := strconv.Atoi(id); err != nil {
		t.Fatalf("no id in %s", body)
	}
	foreign = []string{"later", "theirs"}
	if status, body = callAs(t, srv, alice, http.MethodPost, "/api/fleet/workflows", wf("theirs")); status != http.StatusForbidden || !strings.Contains(body, "step_channel") {
		t.Errorf("a new workflow with a foreign channel: %d %s", status, body)
	}
	if status, body = callAs(t, srv, alice, http.MethodPatch, "/api/fleet/workflows/"+id, wf("mine, theirs")); status == http.StatusMethodNotAllowed || status == http.StatusNotFound {
		status, body = callAs(t, srv, alice, http.MethodPut, "/api/fleet/workflows/"+id, wf("mine, theirs"))
	}
	if status != http.StatusForbidden || !strings.Contains(body, "step_channel") {
		t.Errorf("a foreign channel added: %d %s", status, body)
	}
	status, body = callAs(t, srv, alice, http.MethodPost, "/api/fleet/workflows/"+id+"/execute", `{}`)
	if got := sent(); status != http.StatusOK || !slices.Equal(got, []string{"mine"}) || !strings.Contains(body, "not sent to 1 of the picked channels") {
		t.Errorf("run: %d, sent to %q: %s", status, got, body)
	}
	unfit = []string{"mine"}
	status, body = callAs(t, srv, alice, http.MethodPost, "/api/fleet/workflows/"+id+"/execute", `{}`)
	if got := sent(); status != http.StatusOK || !slices.Equal(got, []string{""}) || !strings.Contains(body, "this step isn't about") {
		t.Errorf("run with a channel limited to something else: %d, sent to %q: %s", status, got, body)
	}
	unfit, broken = nil, errors.New("no database")
	status, body = callAs(t, srv, alice, http.MethodPost, "/api/fleet/workflows/"+id+"/execute", `{}`)
	if got := sent(); status != http.StatusOK || !slices.Equal(got, []string{""}) || !strings.Contains(body, "not sent to the picked channels") || strings.Contains(body, "no database") {
		t.Errorf("run without an answer: %d, sent to %q: %s", status, got, body)
	}
}
