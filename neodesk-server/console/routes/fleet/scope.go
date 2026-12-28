package fleet

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// The console calls the API server as itself, which sees every device. So
// these routes hold an account to its device scope (folders, device
// groups with an access list, per-account grants) here: a task, a
// workflow or a compliance row is the account's only when every device
// it names is in its scope. An account without a limit, and every admin,
// goes straight on.

const outOfScope = "Device is outside your device scope"

// scope is the device scope of the request's account, nil when it sees
// every device.
func (h *handlers) scope(r *http.Request) (*access.DeviceScope, error) {
	if h.d == nil || h.d.DeviceGroups == nil {
		return nil, nil
	}
	ctx := r.Context()
	return h.d.DeviceGroups.LimitedScope(ctx, kit.User(r), func() []*goapi.Object {
		if h.d.Backend == nil {
			return nil
		}
		return h.d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{IncludeDeleted: true})
	})
}

// covers reports whether every device a target text names now is in the
// scope. A text the API server cannot resolve (an unknown name, no
// devices) counts as outside: the account cannot show it is its own.
func (h *handlers) covers(ctx context.Context, scope *access.DeviceScope, targets string) bool {
	if scope.Unlimited() {
		return true
	}
	if strings.TrimSpace(targets) == "" {
		return false
	}
	resp, err := h.api.Post(ctx, "/fleet/targets/resolve", goapipath.Body(goapi.NewObject("targets", targets)))
	if err != nil {
		return false
	}
	obj, _ := resp.Data().(*goapi.Object)
	if obj == nil {
		return false
	}
	devices, _ := obj.Get("devices").([]any)
	for _, device := range devices {
		id, _ := device.(string)
		if !scope.Has(id) {
			return false
		}
	}
	return len(devices) > 0
}

// coversRuns reports whether every device of a task's last run is in the
// scope: the runs keep the devices the task named when it started.
func coversRuns(scope *access.DeviceScope, runs any) bool {
	list, _ := runs.([]any)
	for _, item := range list {
		run, _ := item.(*goapi.Object)
		if run == nil || !scope.Has(run.Str("device_id")) {
			return false
		}
	}
	return true
}

// triggerTargets are the device texts of a workflow's triggers.
func triggerTargets(nodes any) []string {
	list, _ := nodes.([]any)
	var out []string
	for _, n := range list {
		node, _ := n.(*goapi.Object)
		if node == nil || !strings.HasPrefix(node.Str("type"), "trigger_") {
			continue
		}
		config := node.Object("config")
		if config == nil {
			out = append(out, "")
			continue
		}
		out = append(out, textOf(config.Get("targets")))
	}
	return out
}

// chainDepth is how many workflows deep a chain is followed; the API
// server runs no longer one.
const chainDepth = 4

// chained are the IDs of the workflows a workflow's steps start.
func chained(nodes any) []string {
	list, _ := nodes.([]any)
	var out []string
	for _, n := range list {
		node, _ := n.(*goapi.Object)
		if node == nil || node.Str("type") != "result_chain" {
			continue
		}
		config := node.Object("config")
		if config == nil {
			continue
		}
		id := strings.TrimSpace(config.Str("workflow_id"))
		if number, ok := config.Number("workflow_id"); ok {
			id = strconv.FormatInt(int64(number), 10)
		}
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// coversWorkflow reports whether every trigger of a workflow's steps
// names only devices in the scope, and every workflow its steps start
// does too: a started workflow runs on its own triggers' devices. A
// started workflow that cannot be read counts as outside. A workflow
// without triggers names no device.
func (h *handlers) coversWorkflow(ctx context.Context, scope *access.DeviceScope, nodes any) bool {
	return h.coversChain(ctx, scope, nodes, map[string]bool{}, chainDepth)
}

func (h *handlers) coversChain(ctx context.Context, scope *access.DeviceScope, nodes any, seen map[string]bool, depth int) bool {
	for _, targets := range triggerTargets(nodes) {
		if targets != "" && !h.covers(ctx, scope, targets) {
			return false
		}
	}
	for _, id := range chained(nodes) {
		if seen[id] {
			continue
		}
		seen[id] = true
		if depth == 0 {
			return false
		}
		obj := h.load(ctx, "/fleet/workflows/"+goapi.EncodeURIComponent(id))
		if obj == nil || obj.Object("data") == nil {
			return false
		}
		if !h.coversChain(ctx, scope, obj.Object("data").Get("nodes"), seen, depth-1) {
			return false
		}
	}
	return true
}

// fail answers a refusal of the scope check.
func fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	kit.JSON(w, r, status, goapipath.ErrorBody{Error: message})
}

// limited runs the check only for an account with a device scope, and
// next after it; a failure of the scope itself is a 500.
func (h *handlers) limited(next http.HandlerFunc, check func(w http.ResponseWriter, r *http.Request, scope *access.DeviceScope) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := h.scope(r)
		if err != nil {
			fail(w, r, http.StatusInternalServerError, "Could not read your device scope")
			return
		}
		if !scope.Unlimited() && !check(w, r, scope) {
			return
		}
		next(w, r)
	}
}

// load reads an object of the API server for a check: nil when it is not
// there (or the call failed).
func (h *handlers) load(ctx context.Context, path string) *goapi.Object {
	resp, err := h.api.Get(ctx, path)
	if err != nil {
		return nil
	}
	obj, _ := resp.Data().(*goapi.Object)
	return obj
}

// ownTask lets a route of one task on when the task names only devices
// in the scope, now and in its last run, whose output the routes show and
// run again. Else it answers 404 as for a task that is not there.
func (h *handlers) ownTask(next http.HandlerFunc) http.HandlerFunc {
	return h.limited(next, func(w http.ResponseWriter, r *http.Request, scope *access.DeviceScope) bool {
		path, err := goapipath.PathOf(r, "/fleet/tasks/{taskId}")()
		var task *goapi.Object
		var runs any
		if err == nil {
			if obj := h.load(r.Context(), path); obj != nil {
				task, runs = obj.Object("task"), obj.Get("runs")
			}
		}
		if task == nil || !coversRuns(scope, runs) || !h.covers(r.Context(), scope, task.Str("targets")) {
			fail(w, r, http.StatusNotFound, "Task not found")
			return false
		}
		return true
	})
}

// bodyTargets lets a task's create or change on when the devices of its
// body are in the scope (403 otherwise). A body without devices goes on:
// the API server keeps the task's devices or refuses it.
func (h *handlers) bodyTargets(next http.HandlerFunc) http.HandlerFunc {
	return h.limited(next, func(w http.ResponseWriter, r *http.Request, scope *access.DeviceScope) bool {
		body, _ := goapipath.RequestBody(r).(*goapi.Object)
		if body == nil {
			return true
		}
		targets := strings.TrimSpace(textOf(body.Get("targets")))
		if targets == "" {
			targets = strings.TrimSpace(textOf(body.Get("device_id")))
		}
		if targets != "" && !h.covers(r.Context(), scope, targets) {
			fail(w, r, http.StatusForbidden, outOfScope)
			return false
		}
		return true
	})
}

// ownWorkflow lets a route of one saved workflow on when its triggers
// name only devices in the scope, else answers 404. The draft of the
// workflow editor is no saved workflow.
func (h *handlers) ownWorkflow(next http.HandlerFunc) http.HandlerFunc {
	return h.limited(next, func(w http.ResponseWriter, r *http.Request, scope *access.DeviceScope) bool {
		if r.PathValue("workflowId") == "draft" {
			return true
		}
		path, err := goapipath.PathOf(r, "/fleet/workflows/{workflowId}")()
		var wf *goapi.Object
		if err == nil {
			if obj := h.load(r.Context(), path); obj != nil {
				wf = obj.Object("data")
			}
		}
		if wf == nil || !h.coversWorkflow(r.Context(), scope, wf.Get("nodes")) {
			fail(w, r, http.StatusNotFound, "Workflow not found")
			return false
		}
		return true
	})
}

// bodyWorkflow lets a workflow's save or run on when the triggers of the
// steps in its body name only devices in the scope (403 otherwise).
func (h *handlers) bodyWorkflow(next http.HandlerFunc) http.HandlerFunc {
	return h.limited(next, func(w http.ResponseWriter, r *http.Request, scope *access.DeviceScope) bool {
		body, _ := goapipath.RequestBody(r).(*goapi.Object)
		if body != nil && !h.coversWorkflow(r.Context(), scope, body.Get("nodes")) {
			fail(w, r, http.StatusForbidden, outOfScope)
			return false
		}
		return true
	})
}

// ownDevice lets a route of one device's compliance on when the device is
// in the scope (403 otherwise).
func (h *handlers) ownDevice(next http.HandlerFunc) http.HandlerFunc {
	return h.limited(next, func(w http.ResponseWriter, r *http.Request, scope *access.DeviceScope) bool {
		if !scope.Has(r.PathValue("deviceId")) {
			fail(w, r, http.StatusForbidden, outOfScope)
			return false
		}
		return true
	})
}

// scoped is a list route (list, with path and filters): for an account
// with a device scope it answers the API server's list under key with
// only the entries keep says are the account's.
func (h *handlers) scoped(key string, keep func(ctx context.Context, scope *access.DeviceScope, entry *goapi.Object) bool, path string, filters ...filter) http.HandlerFunc {
	plain := h.list(path, filters...)
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := h.scope(r)
		if err != nil {
			fail(w, r, http.StatusInternalServerError, "Could not read your device scope")
			return
		}
		if scope.Unlimited() {
			plain(w, r)
			return
		}
		target, ok := listTarget(w, r, path, filters...)
		if !ok {
			return
		}
		resp, err := h.api.Get(r.Context(), target)
		if err != nil {
			status, data := goapipath.FailureOf(err, "Go server unreachable")
			goapipath.WriteJSON(w, r, status, data)
			return
		}
		data := resp.Data()
		obj, _ := data.(*goapi.Object)
		list, _ := obj.Get(key).([]any)
		kept := make([]any, 0, len(list))
		for _, entry := range list {
			if e, ok := entry.(*goapi.Object); ok && keep(r.Context(), scope, e) {
				kept = append(kept, e)
			}
		}
		if obj == nil {
			// No list to filter: none of it is shown
			obj = goapi.NewObject("success", true)
		}
		obj.Set(key, kept)
		goapipath.WriteJSON(w, r, resp.Status, obj)
	}
}

// keepTask keeps a task of the list whose devices are in the scope.
func (h *handlers) keepTask(ctx context.Context, scope *access.DeviceScope, task *goapi.Object) bool {
	return h.covers(ctx, scope, task.Str("targets"))
}

// keepWorkflow keeps a workflow of the list whose triggers name devices
// in the scope only; the list has no steps, so each is read.
func (h *handlers) keepWorkflow(ctx context.Context, scope *access.DeviceScope, wf *goapi.Object) bool {
	id := wf.Str("id")
	if n, ok := wf.Number("id"); ok {
		id = strconv.FormatInt(int64(n), 10)
	}
	if id == "" {
		return false
	}
	obj := h.load(ctx, "/fleet/workflows/"+goapi.EncodeURIComponent(id))
	if obj == nil || obj.Object("data") == nil {
		return false
	}
	return h.coversWorkflow(ctx, scope, obj.Object("data").Get("nodes"))
}

// keepDevice keeps a compliance row of a device in the scope.
func keepDevice(_ context.Context, scope *access.DeviceScope, row *goapi.Object) bool {
	id := row.Str("device_id")
	if id == "" {
		id = row.Str("id")
	}
	return scope.Has(id)
}
