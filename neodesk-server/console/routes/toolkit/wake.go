package toolkit

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/meshcentral"
	"github.com/neodeskapp/neodesk/neodesk-server/wake"
)

// Wake is how wake-on-LAN gets from a hardware address to the relay node
// of the device's site. Tests replace the parts; a nil part is the real
// one.
type Wake struct {
	// Router sends through relay nodes. Default: wake.Default, the
	// running server's, nil while relay nodes are off.
	Router func() *wake.Router
	// Devices lists the devices that have the hardware address, as ids.
	// Default: the devices whose inventory or mesh agent reported it.
	Devices func(ctx context.Context, mac net.HardwareAddr) []string
	// Device returns the device the account of the request may see as the
	// router takes it, false for a device it may not see or that is gone.
	// Default: the device layer and the device scope of the account.
	Device func(r *http.Request, id string) (wake.Device, bool)
}

func (wk Wake) router() *wake.Router {
	if wk.Router != nil {
		return wk.Router()
	}
	return wake.Default()
}

// wakeDevice finds the device a hardware address belongs to: one the
// account may see, the first at a site when several report the address.
// The zero Device means no known device has it: the packet then leaves
// from the server, as every packet did before sites.
//
// The relay node sends only for a device central knows at its site, so an
// address nobody reported never goes through a node, and an account can
// reach a node's LAN only through a device in its own scope.
func (h *handlers) wakeDevice(r *http.Request, mac net.HardwareAddr) wake.Device {
	list := h.wake.Devices
	if list == nil {
		list = h.devicesWithMAC
	}
	find := h.wake.Device
	if find == nil {
		find = h.scopedDevice
	}
	router := h.wake.router()
	var first wake.Device
	for _, id := range list(r.Context(), mac) {
		dev, ok := find(r, id)
		if !ok {
			continue
		}
		if router.HasSite(dev) {
			return dev
		}
		if first.ID == "" {
			first = dev
		}
	}
	return first
}

// scopedDevice reads a device and checks that the account may see it.
func (h *handlers) scopedDevice(r *http.Request, id string) (wake.Device, bool) {
	user := kit.User(r)
	if h.d == nil || h.d.Backend == nil || user == nil {
		return wake.Device{}, false
	}
	device := h.d.Backend.GetDeviceByID(r.Context(), id, false)
	if device == nil {
		return wake.Device{}, false
	}
	switch user.Role {
	case "super_admin", "admin", "global_admin", "server_admin":
	default:
		if h.d.DeviceGroups == nil {
			return wake.Device{}, false
		}
		if ok, err := h.d.DeviceGroups.UserCanAccessDevice(r.Context(), user, device); err != nil || !ok {
			return wake.Device{}, false
		}
	}
	return wake.Device{ID: id, IP: device.Str("ip")}, true
}

// devicesWithMAC lists the devices whose inventory names the address for
// one of its network interfaces, then the mesh devices whose agent did.
func (h *handlers) devicesWithMAC(ctx context.Context, mac net.HardwareAddr) []string {
	if h.d == nil {
		return nil
	}
	want := strings.ToLower(strings.ReplaceAll(mac.String(), ":", ""))
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if h.d.Store != nil {
		rows, err := store.Select(ctx, h.d.Store, "SELECT device_id, hardware FROM device_inventory")
		if err == nil {
			for rows.Next() {
				var id, hardware sql.NullString
				if rows.Scan(&id, &hardware) != nil {
					continue
				}
				if inventoryHasMAC(hardware.String, want) {
					add(id.String)
				}
			}
			rows.Close()
		}
	}
	if h.d.Sites != nil && h.d.Sites.DB() != nil {
		for _, id := range meshcentral.PeersWithMAC(h.d.Sites.DB(), want) {
			add(id)
		}
	}
	return out
}

// inventoryHasMAC reports whether a hardware document lists the address
// (12 lower-case hex digits) for a network interface. PostgreSQL may hold
// the document as a JSON text of the document.
func inventoryHasMAC(document, want string) bool {
	if !strings.Contains(document, "network_interfaces") {
		return false
	}
	var hw struct {
		Interfaces []struct {
			MAC string `json:"mac"`
		} `json:"network_interfaces"`
	}
	if err := json.Unmarshal([]byte(document), &hw); err != nil {
		var text string
		if json.Unmarshal([]byte(document), &text) != nil || json.Unmarshal([]byte(text), &hw) != nil {
			return false
		}
	}
	for _, nic := range hw.Interfaces {
		got := strings.ToLower(strings.NewReplacer(":", "", "-", "", ".", "").Replace(strings.TrimSpace(nic.MAC)))
		if got == want {
			return true
		}
	}
	return false
}

// logWake writes the audit entry of a wake: the address, the device, and
// the relay node that sent the packet or why the server did. The entry is
// the account's.
func (h *handlers) logWake(r *http.Request, mac string, dev wake.Device, route wake.Result) {
	if h.d == nil || h.d.Audit == nil {
		return
	}
	details := "Wake-on-LAN packet for " + mac
	if dev.ID != "" {
		details += " (device " + dev.ID + ")"
	}
	if route.Via == wake.ViaNode {
		details += " sent by relay node " + route.Node.Name + " (" + route.Node.ID + ") at site " + route.Site.Name
	} else {
		details += " sent from the server (" + route.Reason + ")"
	}
	if err := h.d.LogAction(kit.ForDevice(r, dev.ID), "wake_on_lan", details); err != nil {
		h.log.Error("Wake-on-LAN audit entry:", err.Error())
	}
}
