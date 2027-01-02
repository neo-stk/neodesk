// Package fleet holds the fleet management routes of the console:
// resource mapping, scheduled tasks, workflows and compliance, and the two
// routes agents report to. Every route passes its call on to the API
// server and answers with what it said. The agents' routes name the
// device of the agent's token as device_id.
package fleet

import (
	"net/http"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qs"
	"github.com/neodeskapp/neodesk/neodesk-server/renamed"
)

type handlers struct {
	api *goapi.Client
	d   *kit.Deps
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	h := &handlers{api: d.GoAPI, d: d}
	r := d.Router
	manage := []kit.Middleware{d.RequireAuth, d.RequirePermission("org.manage_devices")}

	r.Get("/api/panel/fleet/availability", h.availability, manage...)
	// The organizations whose resources the account manages (orgs.go)
	r.Get("/api/panel/fleet/organizations", h.organizations, manage...)

	// Resource mapping, of the organizations the account is a member of
	// (orgs.go)
	r.Get("/api/panel/fleet/resources/{orgId}", h.memberOf("/fleet/resources/{orgId}", h.pass("GET", "/fleet/resources/{orgId}")), manage...)
	r.Post("/api/panel/fleet/resources/{orgId}", h.memberOf("/fleet/resources/{orgId}", h.passBody("POST", "/fleet/resources/{orgId}")), manage...)
	r.Put("/api/panel/fleet/resources/{orgId}/{resourceId}", h.memberOf("/fleet/resources/{orgId}/{resourceId}", h.passBody("PUT", "/fleet/resources/{orgId}/{resourceId}")), manage...)
	r.Delete("/api/panel/fleet/resources/{orgId}/{resourceId}", h.memberOf("/fleet/resources/{orgId}/{resourceId}", h.pass("DELETE", "/fleet/resources/{orgId}/{resourceId}")), manage...)

	// Task scheduler
	// An account with a device scope sees and changes only the tasks,
	// workflows and compliance rows of its devices (scope.go)
	r.Get("/api/panel/fleet/tasks", h.scoped("tasks", h.keepTask, "/fleet/tasks",
		filter{param: "org_id", key: "org_id", id: true},
		filter{param: "status", key: "status"},
		filter{param: "device_id", key: "device_id", id: true},
	), manage...)
	r.Get("/api/panel/fleet/tasks/{taskId}", h.ownTask(h.pass("GET", "/fleet/tasks/{taskId}")), manage...)
	r.Post("/api/panel/fleet/tasks", h.bodyTargets(h.createTask(d)), manage...)
	r.Put("/api/panel/fleet/tasks/{taskId}", h.ownTask(h.bodyTargets(h.passBody("PUT", "/fleet/tasks/{taskId}"))), manage...)
	r.Delete("/api/panel/fleet/tasks/{taskId}", h.ownTask(h.pass("DELETE", "/fleet/tasks/{taskId}")), manage...)
	r.Get("/api/panel/fleet/tasks/{taskId}/output", h.ownTask(h.pass("GET", "/fleet/tasks/{taskId}/output")), manage...)
	r.Post("/api/panel/fleet/tasks/{taskId}/retry", h.ownTask(h.pass("POST", "/fleet/tasks/{taskId}/retry")), manage...)
	r.Post("/api/panel/fleet/tasks/{taskId}/run", h.ownTask(h.pass("POST", "/fleet/tasks/{taskId}/run")), manage...)
	r.Post("/api/panel/fleet/tasks/{taskId}/cancel", h.ownTask(h.pass("POST", "/fleet/tasks/{taskId}/cancel")), manage...)

	// Workflows
	r.Get("/api/panel/fleet/workflows", h.scoped("workflows", h.keepWorkflow, "/fleet/workflows"), manage...)
	r.Get("/api/panel/fleet/workflows/{workflowId}", h.ownWorkflow(h.pass("GET", "/fleet/workflows/{workflowId}")), manage...)
	r.Post("/api/panel/fleet/workflows", h.bodyWorkflow(h.create("/fleet/workflows")), manage...)
	r.Put("/api/panel/fleet/workflows/{workflowId}", h.ownWorkflow(h.bodyWorkflow(h.passBody("PUT", "/fleet/workflows/{workflowId}"))), manage...)
	r.Delete("/api/panel/fleet/workflows/{workflowId}", h.ownWorkflow(h.pass("DELETE", "/fleet/workflows/{workflowId}")), manage...)
	r.Post("/api/panel/fleet/workflows/{workflowId}/execute", h.ownWorkflow(h.bodyWorkflow(h.passBody("POST", "/fleet/workflows/{workflowId}/execute"))), manage...)
	r.Get("/api/panel/fleet/workflows/{workflowId}/history", h.ownWorkflow(h.pass("GET", "/fleet/workflows/{workflowId}/history")), manage...)

	// Compliance
	r.Get("/api/panel/fleet/compliance", h.scoped("devices", keepDevice, "/fleet/compliance", filter{param: "org_id", key: "org_id", id: true}), manage...)
	r.Get("/api/panel/fleet/compliance/{deviceId}", h.ownDevice(h.pass("GET", "/fleet/compliance/{deviceId}")), manage...)
	r.Post("/api/panel/fleet/compliance/{deviceId}/scan", h.ownDevice(h.pass("POST", "/fleet/compliance/{deviceId}/scan")), manage...)
	r.Post("/api/panel/fleet/compliance/{deviceId}/remediate", h.ownDevice(h.passBody("POST", "/fleet/compliance/{deviceId}/remediate")), manage...)

	// Agents report back with their device token: the body goes on with
	// the token's device as device_id, whatever the body named
	device := []kit.Middleware{d.RequireDeviceToken, d.RequireTokenDeviceMatch}
	r.Post("/api/nd/fleet/task-result", h.fromDevice("/fleet/task-result"), device...)
	r.Post("/api/nd/fleet/software", h.fromDevice("/fleet/software"), device...)
}

// fromDevice is a POST route of an agent: the body goes to the API server
// with device_id set to the device of the request's token, so the API
// server stores what the agent reports for that device only.
func (h *handlers) fromDevice(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body := spread(requestBody(r))
		if device := kit.Device(r); device != nil {
			body.Set("device_id", device.DeviceID)
		}
		goapipath.ProxyToGo(h.api, w, r, http.MethodPost, goapipath.Fixed(path), goapipath.Body(body))
	}
}

type availability struct {
	Success   bool `json:"success"`
	Available bool `json:"available"`
}

// availability answers GET /api/panel/fleet/availability: whether the API
// server has fleet functions at all. One without them answers 404 for
// every fleet path. The fleet page asks here first, so it can say so once.
// Any other answer, and no answer, counts as available: the lists then
// show their own errors.
func (h *handlers) availability(w http.ResponseWriter, r *http.Request) {
	available := true
	if _, err := h.api.Get(r.Context(), "/fleet/tasks"); err != nil {
		available = goapi.AsError(err).Status() != http.StatusNotFound
	}
	kit.JSON(w, r, http.StatusOK, availability{Success: true, Available: available})
}

// pass is a route that calls the API path built from pattern and the
// route's parameters, without a body.
func (h *handlers) pass(method, pattern string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		goapipath.ProxyToGo(h.api, w, r, method, goapipath.PathOf(r, pattern))
	}
}

// passBody is pass with the request's body sent along.
func (h *handlers) passBody(method, pattern string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		goapipath.ProxyToGo(h.api, w, r, method, goapipath.PathOf(r, pattern), goapipath.Body(requestBody(r)))
	}
}

// requestBody is the request's body with the members the console checks or
// sets under their own names only.
func requestBody(r *http.Request) any {
	return goapipath.ExactNames(goapipath.RequestBody(r), "nodes", "targets", "device_id", "created_by")
}

// create is a POST route that adds who is signed in to the body, as
// created_by, before it passes the call on.
func (h *handlers) create(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body := spread(requestBody(r))
		creator := "admin"
		if user := kit.User(r); user != nil && user.Username != "" {
			creator = user.Username
		}
		body.Set("created_by", creator)
		goapipath.ProxyToGo(h.api, w, r, http.MethodPost, goapipath.Fixed(path), goapipath.Body(body))
	}
}

// spread is {...body}: a copy of an object, and for a list an object
// with the indexes as keys.
func spread(body any) *goapi.Object {
	switch value := body.(type) {
	case *goapi.Object:
		return value.Clone()
	case []any:
		out := goapi.NewObject()
		for i, element := range value {
			out.Set(strconv.Itoa(i), element)
		}
		return out
	}
	return goapi.NewObject()
}

// filter is one value of a list route's query that goes on to the API
// server under another name.
type filter struct {
	// param is the name in the console's query, key the name in the API's.
	param, key string
	// id says the value has to pass as a path segment would. Other values
	// are cut to 64 characters.
	id bool
}

const maxFilterLength = 64

// list is a GET route that passes the filters of its query on (see
// listTarget).
func (h *handlers) list(path string, filters ...filter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if target, ok := listTarget(w, r, path, filters...); ok {
			goapipath.ProxyToGo(h.api, w, r, http.MethodGet, goapipath.Fixed(target))
		}
	}
}

// listTarget is the API path of a list route with the filters of its
// query. A filter that is missing or empty is left out. A filter that is
// no single text (org_id[]=a, org_id=a&org_id=b, org_id[x]=a), or no id
// where an id is needed, is answered with 400 "Invalid <param>", and ok is
// false. A filter sent under its name from before 4.0.0 (orgId) is
// refused with 400 and the new name.
func listTarget(w http.ResponseWriter, r *http.Request, path string, filters ...filter) (target string, ok bool) {
	query := qs.Of(r)
	if refused := renamed.Refusal(renamed.FleetList, func(name string) bool {
		return filterNamed(filters, renamedTo(name)) && query.Get(name).Truthy()
	}); refused != "" {
		kit.Fail(w, r, http.StatusBadRequest, refused)
		return "", false
	}
	sent := jsjson.OfMembers(nil, nil)
	for _, f := range filters {
		text, _, err := qs.Text(query, f.param)
		if err == nil && text == "" {
			continue
		}
		if err != nil {
			kit.JSON(w, r, http.StatusBadRequest, goapipath.ErrorBody{Error: "Invalid " + f.param})
			return "", false
		}
		if f.id {
			if text, err = goapipath.AssertSafeAPIID(text, f.param); err != nil {
				kit.JSON(w, r, http.StatusBadRequest, goapipath.ErrorBody{Error: err.Error()})
				return "", false
			}
		} else {
			text = httpx.JSFirst(text, maxFilterLength)
		}
		sent = sent.With(f.key, jsjson.OfText(text))
	}
	target = path
	if search, _ := qs.Encode(sent); search != "" {
		target += "?" + search
	}
	return target, true
}

// filterNamed says one of filters takes param.
func filterNamed(filters []filter, param string) bool {
	for _, f := range filters {
		if f.param == param {
			return true
		}
	}
	return false
}

// renamedTo is the new name of a fleet list filter's old name.
func renamedTo(old string) string {
	for _, f := range renamed.Fields {
		if f.Place == renamed.FleetList && f.Old == old {
			return f.New
		}
	}
	return ""
}
