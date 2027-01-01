// Package folders holds the folder routes: device folders with the
// accounts and user groups that may see their devices, and putting
// devices into folders.
//
// A folder's access lists live on a device group with the guid
// "folder_<id>", which the routes create or refresh on the way.
//
// The routes hand ids and fields to the database as the request gave
// them, so an answer can depend on the database: a folder id that is no
// number is "not found" on SQLite and a server error on PostgreSQL.
//
// PATCH /api/devices/{id}/folder is behind the device scope check the
// device group puts in front of every address below /api/devices/{id}
// (kit.RequireDeviceInScope); the device group comes first in the table.
package folders

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

type handlers struct {
	d       *kit.Deps
	groups  *devicegroups.Service
	backend *goapi.Backend
	log     *kit.Logger
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	h := &handlers{d: d, groups: d.DeviceGroups, backend: d.Backend, log: d.Log}
	r := d.Router
	r.Get("/api/folders", h.list, d.RequireAuth, d.RequirePermission("device.view"))
	r.Post("/api/folders", h.create, d.RequireAuth, d.RequirePermission("device.edit"))
	r.Patch("/api/folders/{id}", h.update, d.RequireAuth, d.RequirePermission("device.edit"))
	r.Delete("/api/folders/{id}", h.remove, d.RequireAuth, d.RequirePermission("device.edit"))
	r.Post("/api/folders/{id}/devices", h.assignDevices, d.RequireAuth, d.RequirePermission("device.edit"))
	r.Patch("/api/devices/{id}/folder", h.assignDevice, d.RequireAuth, d.RequirePermission("device.edit"))
}

// answer sends a JSON answer written as JSON.stringify writes it.
func answer(w http.ResponseWriter, r *http.Request, status int, v any) {
	goapipath.WriteJSON(w, r, status, v)
}

// done is {"success":true}.
type done struct {
	Success bool `json:"success"`
}
