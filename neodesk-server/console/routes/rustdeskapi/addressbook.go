package rustdeskapi

import (
	"context"
	"fmt"
	"net/http"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/addressbooks"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// RustDesk clients keep their address book on the server: the data is a
// JSON text inside the JSON of the request and of the answer, which is
// stored as it came. What a client reads back is merged with the devices
// of the console (devicegroups.MergeAddressBookData) and cut to the
// caller's device scope.

// addressBookPeerIDs is getAddressBookPeerIds: the ids of the peers of the
// account's legacy and personal address books. A book that cannot be read
// adds the ids read before the failure.
func (h *handlers) addressBookPeerIDs(ctx context.Context, user *tokenUser) map[string]bool {
	ids := map[string]bool{}
	if user == nil || user.id() == 0 {
		return ids
	}
	for _, abType := range []string{"legacy", "personal"} {
		data, _, err := h.d.DeviceGroups.AddressBook(ctx, user.id(), abType)
		if err != nil {
			h.ab.Warn(fmt.Sprintf("Failed to read %s address book for user %s:", abType, user.Username), err.Error())
			continue
		}
		parsed := devicegroups.ParseAddressBookData(data)
		peers, _ := parsed.Get("peers").([]any)
		for _, p := range peers {
			var raw any = undefined{}
			if peer, ok := p.(*goapi.Object); ok {
				raw = or(peer.Get("id"), "")
				if !peer.Has("id") {
					raw = ""
				}
			} else if p != nil {
				raw = ""
			}
			if isUndefined(raw) {
				raw = ""
			}
			text, err := str(raw)
			if err != nil {
				h.ab.Warn(fmt.Sprintf("Failed to read %s address book for user %s:", abType, user.Username), err.Error())
				break
			}
			if id := jsTrim(text); id != "" {
				ids[id] = true
			}
		}
	}
	return ids
}

// listDevices are the devices of the device layer with the account's
// device scope over them, nil without a limit. An account with a limited
// scope gets an error when the scope or the list can't be read.
func (h *handlers) listDevices(ctx context.Context, user *tokenUser, filters goapi.DeviceFilters) ([]*goapi.Object, *access.DeviceScope, error) {
	devices, listed := h.d.Backend.ListDevices(ctx, filters)
	scope, err := h.d.DeviceGroups.DeviceScopeForUser(ctx, user.sessionUser(), devices)
	if err == nil && scope != nil {
		err = listed
	}
	if err != nil {
		h.peersLog.Warn(fmt.Sprintf("Failed to apply device group scope for %s:", user.Username), err.Error())
		return nil, nil, err
	}
	return devices, scope, nil
}

// filterDevices is filterDevicesForRustDeskUser: the devices of the
// account's device scope, and for an account that may not browse the
// inventory only those in its address books. A failure of the scope is an
// error.
func (h *handlers) filterDevices(ctx context.Context, user *tokenUser, filters goapi.DeviceFilters) ([]*goapi.Object, error) {
	devices, scope, err := h.listDevices(ctx, user, filters)
	if err != nil {
		return nil, err
	}
	return h.inAddressBooks(ctx, user, access.FilterByScope(devices, scope, deviceID)), nil
}

// inAddressBooks keeps every device for an account that may browse the
// inventory, and for any other only the devices of its address books.
func (h *handlers) inAddressBooks(ctx context.Context, user *tokenUser, devices []*goapi.Object) []*goapi.Object {
	if h.canBrowseDeviceInventory(ctx, user) {
		return devices
	}
	allowed := h.addressBookPeerIDs(ctx, user)
	if len(allowed) == 0 {
		return []*goapi.Object{}
	}
	out := []*goapi.Object{}
	for _, d := range devices {
		if allowed[deviceID(d)] {
			out = append(out, d)
		}
	}
	return out
}

// deviceLimit is every device and the set of device ids among them that
// the account may see through the client API, nil when it may see every
// device: its device scope, and for an account that may not browse the
// inventory the devices of its address books. It keeps none when the scope
// cannot be read.
func (h *handlers) deviceLimit(ctx context.Context, user *tokenUser) ([]*goapi.Object, map[string]bool) {
	devices, scope, err := h.listDevices(ctx, user, goapi.DeviceFilters{})
	if err != nil {
		return nil, map[string]bool{}
	}
	return devices, h.limitOf(ctx, user, devices, scope)
}

// limitOf is deviceLimit for devices and a scope read before.
func (h *handlers) limitOf(ctx context.Context, user *tokenUser, devices []*goapi.Object, scope *access.DeviceScope) map[string]bool {
	if scope.Unlimited() && h.canBrowseDeviceInventory(ctx, user) {
		return nil
	}
	keep := map[string]bool{}
	for _, d := range h.inAddressBooks(ctx, user, access.FilterByScope(devices, scope, deviceID)) {
		keep[deviceID(d)] = true
	}
	return keep
}

// allowedDevice reports whether a device id is in a deviceLimit.
func allowedDevice(limit map[string]bool, id string) bool {
	return limit == nil || limit[id]
}

// deviceID is String(device.id).
func deviceID(d *goapi.Object) string {
	if d == nil {
		return "undefined"
	}
	if !d.Has("id") {
		return "undefined"
	}
	return strOr(d.Get("id"))
}

// visibleDevices is the devices part of getConsoleDeviceContext: every
// device of the device layer, cut to the account's scope. The folders and
// assignments it also read played no part in what its callers answered.
func (h *handlers) visibleDevices(ctx context.Context, user *tokenUser) ([]*goapi.Object, error) {
	return h.filterDevices(ctx, user, goapi.DeviceFilters{})
}

func anyList(devices []*goapi.Object) []any {
	out := make([]any, len(devices))
	for i, d := range devices {
		out[i] = d
	}
	return out
}

// syncedAddressBook is buildSyncedAddressBook: the stored data as it is
// for a pro account; for the others the data merged with the visible
// devices (no device is added, banned and deleted ones leave) and without
// the server's devices outside the account's scope.
func (h *handlers) syncedAddressBook(ctx context.Context, user *tokenUser, abType string) (string, error) {
	stored, _, err := h.d.DeviceGroups.AddressBook(ctx, user.id(), abType)
	if err != nil {
		return "", err
	}
	data := "{}"
	if truthy(stored) {
		data = strOr(stored)
	}
	if user.isPro() {
		return data, nil
	}
	devices, err := h.visibleDevices(ctx, user)
	if err != nil {
		return "", err
	}
	merged := jsJSON(devicegroups.MergeAddressBookData(data, devicegroups.MergeOptions{Devices: anyList(devices), KnownOnly: true}))

	// Removed ones too: an id that is missing here counts as typed
	all, scope, err := h.listDevices(ctx, user, goapi.DeviceFilters{IncludeDeleted: true})
	if err != nil {
		return "", err
	}
	if scope != nil {
		known := make([]any, len(all))
		for i, d := range all {
			if d != nil {
				known[i] = d.Get("id")
			}
		}
		merged = jsJSON(devicegroups.FilterAddressBookPeersByScope(merged, scope.Has, known))
	}
	return merged, nil
}

// syncedTags is getSyncedAddressBookTags: for a pro account the tags of
// its legacy address book, else the tags of the visible devices with the
// address book's own added, in either case trimmed, without empty ones
// and sorted.
func (h *handlers) syncedTags(ctx context.Context, user *tokenUser) ([]string, error) {
	if user.isPro() {
		raw, err := h.d.DeviceGroups.AddressBookTags(ctx, user.id())
		list, isList := raw.([]any)
		if err != nil || !isList {
			return []string{}, nil
		}
		tags := []string{}
		for _, tag := range list {
			text, err := str(or(tag, ""))
			if err != nil {
				return []string{}, nil
			}
			if text = jsTrim(text); text != "" {
				tags = append(tags, text)
			}
		}
		devicegroups.SortLikeLocaleCompare(tags)
		return tags, nil
	}
	devices, err := h.visibleDevices(ctx, user)
	if err != nil {
		return nil, err
	}
	tags := devicegroups.CollectVisibleTags(anyList(devices))
	seen := map[string]bool{}
	for _, tag := range tags {
		if key := lowerJS(jsTrim(tag)); key != "" {
			seen[key] = true
		}
	}
	raw, err := h.d.DeviceGroups.AddressBookTags(ctx, user.id())
	if err == nil {
		for _, tag := range iterate(raw) {
			text, err := str(or(tag, ""))
			if err != nil {
				break
			}
			value := jsTrim(text)
			key := lowerJS(value)
			if key != "" && !seen[key] {
				seen[key] = true
				tags = append(tags, value)
			}
		}
	}
	devicegroups.SortLikeLocaleCompare(tags)
	return tags, nil
}

// iterate is what for...of visits of a value: the items of a list, the
// characters of a text; a value that cannot be iterated visits nothing
// (the loop threw, and the caller ignored that).
func iterate(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case string:
		out := make([]any, 0, utf8.RuneCountInString(x))
		for _, r := range x {
			out = append(out, string(r))
		}
		return out
	}
	return nil
}

// syncTags is syncAddressBookTagsToConsole: for an account that may
// change devices (canSyncDeviceTags), the tags of every peer of the
// book with a valid device id go to the device on the server. A device the
// account does not see keeps its tags, and so does one that would leave a tag
// group closed to the account with them (devicegroups.MayRetag).
func (h *handlers) syncTags(ctx context.Context, user *tokenUser, data, abType string) {
	if !h.canSyncDeviceTags(ctx, user) {
		return
	}
	updates := devicegroups.CollectPeerTagUpdates(data)
	if len(updates) == 0 {
		return
	}
	mayTag, err := h.mayTag(ctx, user)
	if err != nil {
		h.ab.Error(fmt.Sprintf("Tags of the %s address book of %s not synced:", abType, user.Username), err.Error())
		return
	}
	synced := 0
	for _, update := range updates {
		if !isValidDeviceID(update.ID) {
			continue
		}
		if may, err := mayTag(update); err != nil || !may {
			if err != nil {
				h.ab.Error(fmt.Sprintf("Tags of device %s not synced:", update.ID), err.Error())
			}
			continue
		}
		result := h.d.Backend.SetPeerTags(ctx, update.ID, update.Tags)
		if result != nil && result.Get("success") != false {
			synced++
		}
	}
	if synced > 0 {
		h.ab.Info(fmt.Sprintf("Synced %d peer tag set(s) from %s address book for user %s", synced, abType, user.Username))
	}
}

// mayTag returns whether the account may give a device the tags of its
// address book.
func (h *handlers) mayTag(ctx context.Context, user *tokenUser) (func(devicegroups.PeerTags) (bool, error), error) {
	if access.IsAdminRole(user.role()) {
		return func(devicegroups.PeerTags) (bool, error) { return true, nil }, nil
	}
	devices := h.d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{})
	scope, err := h.d.DeviceGroups.DeviceScopeForUser(ctx, user.sessionUser(), devices)
	if err != nil {
		return nil, err
	}
	mayRetag, err := h.d.DeviceGroups.MayRetag(ctx, user.sessionUser())
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*goapi.Object, len(devices))
	for _, device := range devices {
		byID[deviceID(device)] = device
	}
	return func(update devicegroups.PeerTags) (bool, error) {
		device := byID[update.ID]
		if device == nil || !scope.Has(update.ID) {
			return false, nil
		}
		return mayRetag(device, update.Tags)
	}, nil
}

type legacyBook struct {
	Data            string `json:"data"`
	LicensedDevices int    `json:"licensed_devices"`
}

type personalBook struct {
	Data string `json:"data"`
}

// readAddressBook answers GET /api/ab and GET /api/ab/personal.
func (h *handlers) readAddressBook(abType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := h.tokenOrFail(w, r)
		if user == nil {
			return
		}
		data, err := h.syncedAddressBook(r.Context(), user, abType)
		if err != nil {
			// No empty book: the app would take it for the account's and may
			// send it back
			h.ab.Error(fmt.Sprintf("Error reading %s address book:", abType), err.Error())
			fail(w, r, http.StatusInternalServerError, msgServerError)
			return
		}
		if abType == "personal" {
			kit.JSON(w, r, http.StatusOK, personalBook{Data: data})
			return
		}
		kit.JSON(w, r, http.StatusOK, legacyBook{Data: data})
	}
}

// saveAddressBook answers POST /api/ab and POST /api/ab/personal. The data
// is stored as the client sent it: a text as it is, anything else as its
// JSON. The legacy book takes any data but none; the personal book
// answers an empty probe (no data, null or "") with the own book's GUID,
// which moves the apps to the entry by entry API (sharedab.go), as the
// server's API does.
func (h *handlers) saveAddressBook(abType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := h.tokenOrFail(w, r)
		if user == nil {
			return
		}
		data := member(kit.Body(r), "data")
		if abType == "personal" && (isUndefined(data) || data == nil || data == "") {
			h.ownBookProbe(w, r, user)
			return
		}
		if !isUndefined(data) {
			text, isText := data.(string)
			if !isText {
				text = stringify(data)
			}
			ctx := r.Context()
			if abType == "legacy" {
				// A change of one entry has the book from its read to its write
				defer addressbooks.LockPersonal(user.Username)()
			}
			if err := h.d.DeviceGroups.SaveAddressBook(ctx, user.id(), abType, text); err != nil {
				h.ab.Error(fmt.Sprintf("Error saving %s address book:", abType), err.Error())
				fail(w, r, http.StatusInternalServerError, msgServerError)
				return
			}
			h.syncTags(ctx, user, text, abType)
			h.ab.Info(fmt.Sprintf("Saved %s address book for user %s (%d bytes)", abType, user.Username, utf16Len(text)))
		}
		kit.JSON(w, r, http.StatusOK, struct{}{})
	}
}

type tagsAnswer struct {
	Data []string `json:"data"`
}

// addressBookTags answers GET /api/ab/tags.
func (h *handlers) addressBookTags(w http.ResponseWriter, r *http.Request) {
	user := h.tokenOrFail(w, r)
	if user == nil {
		return
	}
	tags, err := h.syncedTags(r.Context(), user)
	if err != nil {
		h.serverFailure(w, r, "Error reading address book tags:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, tagsAnswer{Data: tags})
}

// jsJSON writes JSON text again the way JSON.stringify writes it. The
// address book functions of devicegroups encode with encoding/json, which
// writes -0 as "-0" and escapes U+2028 and U+2029 where JSON.stringify does
// not; a client gets back the bytes Node sent.
func jsJSON(text string) string {
	v, err := goapi.Parse([]byte(text))
	if err != nil {
		return text
	}
	return stringify(v)
}
