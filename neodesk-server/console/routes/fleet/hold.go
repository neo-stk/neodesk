package fleet

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/goapipath"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/maintenance"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// holdTypes are the task types that can hold the alerts of their devices
// while they run.
var holdTypes = map[string]bool{"update": true, "install": true, "restart": true, "script": true}

// createTask is POST /api/panel/fleet/tasks: the create route. The API
// server keeps hold_alerts with a task of the types update, install,
// restart and script, and each run of it, whatever started it, has the
// console open a maintenance window for its devices (OpenHold). A task
// that runs at once has its window open when the API server answers: the
// answer carries it as maintenance_window.
func (h *handlers) createTask(d *kit.Deps) http.HandlerFunc {
	// the API server's task route
	path := "/fleet/tasks"
	plain := h.create(path)
	return func(w http.ResponseWriter, r *http.Request) {
		body := spread(requestBody(r))
		taskType, _ := body.Get("type").(string)
		if !goapi.Truthy(body.Get("hold_alerts")) || !holdTypes[taskType] || d.Maintenance == nil {
			// without the option the route is the plain create, answers
			// included
			plain(w, r)
			return
		}
		creator := "admin"
		if user := kit.User(r); user != nil && user.Username != "" {
			creator = user.Username
		}
		body.Set("created_by", creator)
		resp, err := h.api.Request(r.Context(), http.MethodPost, path, goapipath.Body(body))
		if err != nil {
			status, data := goapipath.FailureOf(err, "Go server unreachable")
			goapipath.WriteJSON(w, r, status, data)
			return
		}
		data := resp.Data()
		if obj, ok := data.(*goapi.Object); ok && resp.Status == http.StatusCreated {
			taskID := textOf(obj.Get("id"))
			if win, err := openWindowOf(r.Context(), d, taskID); err != nil {
				holdFailed(d, taskID, "not read", err)
			} else if win != nil {
				obj.Set("maintenance_window", win)
			}
		}
		goapipath.WriteJSON(w, r, resp.Status, data)
	}
}

// openWindowOf is the open window of a fleet task, nil for none.
func openWindowOf(ctx context.Context, d *kit.Deps, taskID string) (*maintenance.Window, error) {
	if taskID == "" {
		return nil, nil
	}
	windows, err := maintenance.ListWindows(ctx, d.Store)
	if err != nil {
		return nil, err
	}
	for _, win := range windows {
		if win.Source == maintenance.SourceFleetTask && win.FleetTaskID == taskID && win.Schedule == maintenance.Once && win.EndMS == 0 {
			return win, nil
		}
	}
	return nil, nil
}

// OpenHold holds the alerts of the devices of a fleet task's run (#618):
// a maintenance window for them from now until the task's last device
// reported, plus graceMin minutes (-1 for the default). The API server
// calls it for each run of a task that holds alerts, whatever started
// it. A window of the task that is still open takes the run's devices
// instead of a second one.
func OpenHold(ctx context.Context, d *kit.Deps, taskID, taskName, creator string, devices []string, graceMin int) *maintenance.Window {
	if d == nil || d.Maintenance == nil || d.Store == nil || len(devices) == 0 || taskID == "" {
		return nil
	}
	now := time.Now()
	win, err := openWindowOf(ctx, d, taskID)
	if err != nil {
		// A second window beside an open one would be nobody's to end
		holdFailed(d, taskID, "not made", err)
		return nil
	}
	if win != nil {
		scope := strings.Split(win.Scope, "\n")
		added := 0
		for _, id := range devices {
			if !slices.Contains(scope, id) {
				scope = append(scope, id)
				added++
			}
		}
		if added == 0 {
			return win
		}
		win.Scope, win.UpdatedMS = strings.Join(scope, "\n"), httpx.MilliTime(now.UnixMilli())
		if err := maintenance.UpdateWindow(ctx, d.Store, win); err != nil {
			holdFailed(d, taskID, "not made", err)
			return nil
		}
		d.Maintenance.Invalidate()
		d.Maintenance.Sweep(ctx)
		return win
	}
	name := strings.TrimSpace(taskName)
	if name == "" {
		name = "#" + taskID
	}
	// A window's name has up to 120 characters, also after "Fleet task "
	name = "Fleet task " + name
	if r := []rune(name); len(r) > 120 {
		name = string(r[:119]) + "…"
	}
	if strings.TrimSpace(creator) == "" {
		creator = "admin"
	}
	win = &maintenance.Window{
		Name: name, Scope: strings.Join(devices, "\n"), Schedule: maintenance.Once,
		StartMS: httpx.MilliTime(now.UnixMilli()), GraceMin: maintenance.DefaultGraceMin, Days: []string{},
		Source: maintenance.SourceFleetTask, FleetTaskID: taskID,
		CreatedBy: creator, CreatedMS: httpx.MilliTime(now.UnixMilli()), UpdatedMS: httpx.MilliTime(now.UnixMilli()),
	}
	if graceMin >= 0 && graceMin <= maintenance.MaxGraceMin {
		win.GraceMin = graceMin
	}
	if err := maintenance.InsertWindow(ctx, d.Store, win); err != nil {
		holdFailed(d, taskID, "not made", err)
		return nil
	}
	d.Maintenance.Invalidate()
	if d.Audit != nil {
		_ = d.Audit.Write(ctx, 0, "maintenance_window_created",
			"Window "+win.ID+": "+win.Name+", fleet task "+taskID+", "+strconv.Itoa(len(devices))+" devices, for "+creator, "")
	}
	d.Maintenance.Sweep(ctx)
	return win
}

func holdFailed(d *kit.Deps, taskID, what string, err error) {
	if d.Log != nil {
		d.Log.Child("Maintenance").Error("Window of fleet task "+taskID+" "+what+":", err)
	}
}

// textOf is a JSON value as the API server reads it as text: a text as it
// is, a number in digits, a list or an object as JSON, none as "".
func textOf(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case nil:
		return ""
	}
	return jsreq.Stringify(v)
}
