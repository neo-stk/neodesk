package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Either SKU can identify a managed Companion or a generic incoming-only build.
const (
	companionSKU    = "neodesk-companion"
	oldCompanionSKU = "neodesk-support"

	fleetRestrictedCode = "support_agent_restricted"
	fleetIncomingOnly   = "Incoming-only builds cannot run fleet tasks or telemetry commands"
	fleetUpdateNeeded   = "Update NeoDesk Companion to run fleet tasks or telemetry commands"
	fleetWaits          = "An administrator has to allow this server on the computer first: open NeoDesk Companion there and choose Allow. After that it takes a few seconds"
)

func isCompanionSKU(sku string) bool { return sku == companionSKU || sku == oldCompanionSKU }

// fleetRestriction returns the reason a device cannot receive fleet work.
// A legacy identity can identify an incoming-only build but only a verified
// heartbeat can affirm that a device is managed.
func (s *Server) fleetRestriction(deviceID string) string {
	return restrictionOf(s.verifiedIdentity(deviceID), func() *db.TelemetrySnapshot {
		snapshot, err := s.db.GetTelemetrySnapshot(deviceID, "identity")
		if err != nil {
			return nil
		}
		return snapshot
	})
}

// restrictionOf is fleetRestriction of a device's verified identity;
// reported reads its legacy identity snapshot when the verified one names
// no product.
func restrictionOf(identity verifiedDeviceIdentity, reported func() *db.TelemetrySnapshot) string {
	if identity.ProductSKU == "" {
		snapshot := reported()
		if snapshot == nil {
			return ""
		}
		if err := json.Unmarshal([]byte(snapshot.Payload), &identity); err != nil {
			return ""
		}
		identity.Companion, identity.WaitsForAdministrator = nil, false
	}
	if !isCompanionSKU(identity.ProductSKU) {
		return ""
	}
	if identity.WaitsForAdministrator {
		return fleetWaits
	}
	if identity.Companion == nil {
		return fleetUpdateNeeded
	}
	if !*identity.Companion {
		return fleetIncomingOnly
	}
	return ""
}

func writeFleetRestriction(w http.ResponseWriter, message string) {
	body := map[string]any{"error": fleetRestrictedCode, "message": message}
	if message == fleetWaits {
		body["waits_for_administrator"] = true
	}
	writeJSON(w, http.StatusForbidden, body)
}

// fleetTargetError is a target text that names something unknown or a
// device that takes no fleet work.
type fleetTargetError struct {
	status  int
	message string
	code    string
	names   []string
	// waits: every device named waits for the word of an administrator there,
	// which the console says in its language
	waits bool
}

func (e *fleetTargetError) write(w http.ResponseWriter) {
	body := map[string]any{"error": e.message}
	if e.code != "" {
		body["code"] = e.code
	}
	if len(e.names) > 0 {
		body["names"] = e.names
	}
	if e.waits {
		body["waits_for_administrator"] = true
	}
	writeJSON(w, e.status, body)
}

// fleetDevicesUnread is the error of a target text whose devices or groups
// can't be read: a task never runs on the part that could.
func fleetDevicesUnread(err error) *fleetTargetError {
	log.Printf("[fleet] targets: %v", err)
	return &fleetTargetError{status: http.StatusInternalServerError, message: "Could not read the devices"}
}

// fleetTargets is what a target text resolved to.
type fleetTargets struct {
	// Devices are the device ids, each once, in the order they came.
	Devices []string
	// Skipped are restricted devices named by a group, tag or organization.
	Skipped []string
	// SkipReasons records why each device was skipped.
	SkipReasons map[string]string
	// Orgs are the organizations every one of the devices is in.
	Orgs map[string]bool
}

// splitTargets splits a target text: at commas, semicolons and line
// breaks when it has any (so a group name may have spaces), else at
// spaces.
func splitTargets(text string) []string {
	sep := func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' }
	if !strings.ContainsAny(text, ",;\n\r") {
		sep = func(r rune) bool { return r == ' ' || r == '\t' }
	}
	var out []string
	for _, part := range strings.FieldsFunc(text, sep) {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// fleetGroups finds device groups by name or guid and their members.
type fleetGroups struct {
	s      *Server
	loaded bool
	groups []*db.DeviceGroup
}

// find is the group, nil when there is none.
func (g *fleetGroups) find(ref string) (*db.DeviceGroup, error) {
	if !g.loaded {
		groups, err := g.s.db.ListDeviceGroups()
		if err != nil {
			return nil, err
		}
		g.groups, g.loaded = groups, true
	}
	for _, group := range g.groups {
		if group.GUID == ref {
			return group, nil
		}
	}
	for _, group := range g.groups {
		if strings.EqualFold(group.Name, ref) {
			return group, nil
		}
	}
	return nil, nil
}

// members are the device ids of a group: its members, the devices with
// its tag for a tag group, or the devices whose field values meet its
// filter for a field group.
func (g *fleetGroups) members(group *db.DeviceGroup) ([]string, error) {
	if group.SourceType == devicefields.GroupSource {
		all, err := g.s.allPeerIDs()
		if err != nil {
			return nil, err
		}
		return g.s.fieldGroupMembers(context.Background(), group.TagFilter, all)
	}
	if group.SourceType == "tag" && group.TagFilter != "" {
		peers, err := g.s.db.ListPeersByTag(group.TagFilter)
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, p := range peers {
			ids = append(ids, p.ID)
		}
		return ids, nil
	}
	if store, ok := g.s.db.(db.PanelGroupStore); ok {
		return store.ListDeviceGroupPeerIDs(group.GUID)
	}
	return nil, nil
}

// fleetTargetOptions change what resolveFleetTargets keeps. The zero value
// is what a fleet task takes.
type fleetTargetOptions struct {
	// keepCompanions keeps NeoDesk Companion devices, also one named by
	// its id: a maintenance window holds their alerts as any device's.
	keepCompanions bool
	// allowEmpty answers a text whose groups have no devices (yet) with
	// no devices instead of refusing it.
	allowEmpty bool
	// org keeps only the devices of this organization, as a caller held
	// to it would see them: a run of an organization's task without a
	// request (its schedule) reaches no device of another one.
	org string
	// ignoreUnavailable keeps the eligible devices even when another
	// explicit device or group in the text disappeared or became restricted:
	// a retry still checks the remaining current targets.
	ignoreUnavailable bool
}

// handleResolveFleetTargets answers POST /api/fleet/targets/resolve with
// the body {"targets": "<text>"}: the devices a target text names now,
// Companions and empty groups included, as {"devices": [...]}. The
// console's maintenance windows name their devices as fleet tasks do and
// resolve them here; a text that names something unknown is refused as a
// task's would be (400, code unknown_targets).
func (s *Server) handleResolveFleetTargets(w http.ResponseWriter, r *http.Request) {
	body, ok := readFleetBody(w, r)
	if !ok {
		return
	}
	targets, terr := s.resolveFleetTargets(r, body.text("targets"), fleetTargetOptions{keepCompanions: true, allowEmpty: true})
	if terr != nil {
		terr.write(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "devices": nonNil(targets.Devices)})
}

const fleetMaxTargets = 500

// resolveFleetTargets reads a task's target text: device ids, device
// group names, org:<id>, group:<name or guid>, tag:<tag> and
// field:<key>:<op>:<value> (the devices whose device field meets the
// condition, devicefields.ParseConditions; several field targets add up,
// like every other target). With a request, only what the caller may see
// counts, devices and fields alike: a field target on a field the caller
// doesn't see is refused like one on a field that doesn't exist. A
// scheduled run (no request) judges with every field, as it does with
// every device. A name that is nothing
// the caller may see is refused (400). A restricted device named by its
// id is refused (403), and one a group, tag or organization brings in is skipped.
func (s *Server) resolveFleetTargets(r *http.Request, text string, opts ...fleetTargetOptions) (*fleetTargets, *fleetTargetError) {
	var opt fleetTargetOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	tokens := splitTargets(text)
	if len(tokens) == 0 {
		return nil, &fleetTargetError{status: http.StatusBadRequest, message: "Enter at least one device ID or group"}
	}
	if len(tokens) > fleetMaxTargets {
		return nil, &fleetTargetError{status: http.StatusBadRequest, message: "Name at most 500 devices or groups"}
	}
	groups := &fleetGroups{s: s}
	// A text split at spaces that is, as a whole, a group's name (with or
	// without group:) names that group: "All laptops" is one target
	if len(tokens) > 1 && !strings.ContainsAny(text, ",;\n\r") {
		whole := strings.TrimSpace(text)
		name := whole
		if kind, value, ok := strings.Cut(whole, ":"); ok && strings.EqualFold(kind, "group") {
			name = strings.TrimSpace(value)
		}
		if group, err := groups.find(name); err != nil {
			return nil, fleetDevicesUnread(err)
		} else if group != nil {
			tokens = []string{whole}
		}
	}
	scopeOrg := ""
	if r != nil {
		scopeOrg = getOrgIDFromCtx(r)
	}
	type pick struct {
		id       string
		explicit bool
	}
	var picks []pick
	var unknown []string
	for _, token := range tokens {
		kind, value, prefixed := strings.Cut(token, ":")
		if !prefixed {
			kind, value = "", token
		}
		kind = strings.ToLower(kind)
		value = strings.TrimSpace(value)
		switch {
		case kind == "org" && value != "":
			if scopeOrg != "" && value != scopeOrg {
				unknown = append(unknown, token)
				continue
			}
			org, err := s.db.GetOrganization(value)
			if err != nil {
				return nil, fleetDevicesUnread(err)
			}
			if org == nil {
				unknown = append(unknown, token)
				continue
			}
			devices, err := s.db.ListOrgDevices(value)
			if err != nil {
				return nil, fleetDevicesUnread(err)
			}
			for _, d := range devices {
				picks = append(picks, pick{id: d.DeviceID})
			}
		case kind == "group" && value != "":
			group, err := groups.find(value)
			if err != nil {
				return nil, fleetDevicesUnread(err)
			}
			if group == nil {
				unknown = append(unknown, token)
				continue
			}
			ids, err := groups.members(group)
			if err != nil {
				return nil, fleetDevicesUnread(err)
			}
			for _, id := range ids {
				picks = append(picks, pick{id: id})
			}
		case kind == "tag" && value != "":
			peers, err := s.db.ListPeersByTag(value)
			if err != nil {
				return nil, fleetDevicesUnread(err)
			}
			for _, p := range peers {
				picks = append(picks, pick{id: p.ID})
			}
		case kind == "field" && value != "":
			ids, ferr := s.fleetFieldTarget(r, token, value)
			if ferr != nil {
				return nil, ferr
			}
			for _, id := range ids {
				picks = append(picks, pick{id: id})
			}
		default:
			p, err := s.db.GetPeer(token)
			if err != nil {
				return nil, fleetDevicesUnread(err)
			}
			if p != nil && !p.SoftDeleted {
				picks = append(picks, pick{id: p.ID, explicit: true})
				continue
			}
			group, err := groups.find(token)
			if err != nil {
				return nil, fleetDevicesUnread(err)
			}
			if group == nil {
				unknown = append(unknown, token)
				continue
			}
			ids, err := groups.members(group)
			if err != nil {
				return nil, fleetDevicesUnread(err)
			}
			for _, id := range ids {
				picks = append(picks, pick{id: id})
			}
		}
	}

	// What the caller may see, and only devices the server knows
	ids := make([]string, 0, len(picks))
	for _, p := range picks {
		ids = append(ids, p.id)
	}
	known, err := s.db.GetPeersByIDs(ids)
	if err != nil {
		return nil, fleetDevicesUnread(err)
	}
	var visible map[string]bool
	if r != nil {
		peers := make([]*db.Peer, 0, len(known))
		for _, p := range known {
			peers = append(peers, p)
		}
		if visible, err = s.visiblePeerSet(r, peers); err != nil {
			return nil, fleetDevicesUnread(err)
		}
	}
	out := &fleetTargets{}
	seen := map[string]bool{}
	var restricted []string
	reasons := make(map[string][]string)
	for _, p := range picks {
		if seen[p.id] {
			continue
		}
		seen[p.id] = true
		if known[p.id] == nil || (visible != nil && !visible[p.id]) {
			if p.explicit {
				unknown = append(unknown, p.id)
			}
			continue
		}
		orgs, err := s.db.DeviceOrgIDs(p.id)
		if err != nil {
			return nil, fleetDevicesUnread(err)
		}
		if opt.org != "" && !slices.Contains(orgs, opt.org) {
			continue
		}
		if !opt.keepCompanions {
			if reason := s.fleetRestriction(p.id); reason != "" {
				if p.explicit {
					restricted = append(restricted, p.id)
					reasons[reason] = append(reasons[reason], p.id)
				} else {
					out.Skipped = append(out.Skipped, p.id)
					if out.SkipReasons == nil {
						out.SkipReasons = make(map[string]string)
					}
					out.SkipReasons[p.id] = reason
				}
				continue
			}
		}
		out.Devices = append(out.Devices, p.id)
		out.keepOrgs(orgs)
	}
	if opt.ignoreUnavailable {
		return out, nil
	}
	if len(unknown) > 0 {
		return nil, &fleetTargetError{status: http.StatusBadRequest,
			message: "Unknown devices or groups: " + strings.Join(unknown, ", "), code: "unknown_targets", names: unknown}
	}
	allSkipped := len(restricted) == 0 && len(out.Devices) == 0 && !opt.allowEmpty && len(out.Skipped) > 0
	if allSkipped {
		for _, id := range out.Skipped {
			reason := out.SkipReasons[id]
			restricted = append(restricted, id)
			reasons[reason] = append(reasons[reason], id)
		}
	}
	if len(restricted) > 0 {
		var messages []string
		for _, reason := range []string{fleetIncomingOnly, fleetUpdateNeeded, fleetWaits} {
			if ids := reasons[reason]; len(ids) > 0 {
				messages = append(messages, reason+": "+strings.Join(ids, ", "))
			}
		}
		status, code := http.StatusForbidden, fleetRestrictedCode
		if allSkipped {
			status, code = http.StatusBadRequest, "no_devices"
		}
		return nil, &fleetTargetError{status: status,
			message: strings.Join(messages, ". "), code: code, names: restricted,
			waits: len(reasons[fleetWaits]) == len(restricted)}
	}
	if len(out.Devices) == 0 && !opt.allowEmpty {
		return nil, &fleetTargetError{status: http.StatusBadRequest, message: "The devices and groups named have no devices", code: "no_devices"}
	}
	return out, nil
}

// keepOrgs narrows Orgs to the organizations the next device is in too.
func (t *fleetTargets) keepOrgs(orgs []string) {
	if t.Orgs == nil {
		t.Orgs = map[string]bool{}
		for _, org := range orgs {
			t.Orgs[org] = true
		}
		return
	}
	for org := range t.Orgs {
		if !slices.Contains(orgs, org) {
			delete(t.Orgs, org)
		}
	}
}

// singleOrg is the one organization all devices are in, "" when there is
// none or more than one.
func (t *fleetTargets) singleOrg() string {
	if len(t.Orgs) != 1 {
		return ""
	}
	for org := range t.Orgs {
		return org
	}
	return ""
}

// fleetOrgAllowed reports whether the caller may see orgID's fleet data,
// as requireOrgMembership decides.
func (s *Server) fleetOrgAllowed(r *http.Request, orgID string) bool {
	role := getRoleFromCtx(r)
	if auth.IsSuperAdminRole(role) || role == auth.RoleGlobalAdmin {
		return true
	}
	return s.inOrg(r, orgID)
}

// fleetOrgDevices are the device ids of the organizations: one, or every
// organization when orgID is "".
func (s *Server) fleetOrgDevices(orgID string) ([]string, map[string]string, error) {
	var orgs []string
	if orgID != "" {
		orgs = []string{orgID}
	} else {
		all, err := s.db.ListOrganizations()
		if err != nil {
			return nil, nil, err
		}
		for _, o := range all {
			orgs = append(orgs, o.ID)
		}
	}
	var ids []string
	orgOf := map[string]string{}
	for _, org := range orgs {
		devices, err := s.db.ListOrgDevices(org)
		if err != nil {
			return nil, nil, err
		}
		for _, d := range devices {
			if _, dup := orgOf[d.DeviceID]; !dup {
				ids = append(ids, d.DeviceID)
				orgOf[d.DeviceID] = org
			}
		}
	}
	sort.Strings(ids)
	return ids, orgOf, nil
}

// allPeerIDs are the ids of the devices that are not deleted, in order.
func (s *Server) allPeerIDs() ([]string, error) {
	peers, err := s.db.ListPeers(false)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(peers))
	for _, p := range peers {
		ids = append(ids, p.ID)
	}
	sort.Strings(ids)
	return ids, nil
}

// fleetFieldTarget resolves a target field:<key>:<op>:<value>: the devices
// whose field meets the condition, judged with what the caller sees of
// the fields (every field without a request).
func (s *Server) fleetFieldTarget(r *http.Request, token, condition string) ([]string, *fleetTargetError) {
	refused := func(err error) *fleetTargetError {
		ref := devicefields.IsRefusal(err)
		if ref == nil {
			return &fleetTargetError{status: http.StatusInternalServerError, message: "Could not read the device fields"}
		}
		return &fleetTargetError{status: http.StatusBadRequest, message: ref.English, code: "device_field_" + ref.Code, names: []string{token}}
	}
	fields := s.fields()
	if fields == nil {
		return nil, &fleetTargetError{status: http.StatusBadRequest, message: "Unknown devices or groups: " + token, code: "unknown_targets", names: []string{token}}
	}
	conds, err := devicefields.ParseConditions([]string{condition})
	if err != nil {
		return nil, refused(err)
	}
	viewer := devicefields.System
	if r != nil {
		viewer = s.fieldViewer(r)
	}
	all, err := s.allPeerIDs()
	if err != nil {
		return nil, fleetDevicesUnread(err)
	}
	ids, err := fields.Match(context.Background(), viewer, conds, all)
	if err != nil {
		return nil, refused(err)
	}
	return ids, nil
}

// hiddenFieldTarget stands in a target text for a field target on a field
// the reader doesn't see.
const hiddenFieldTarget = "field:(hidden)"

// maskFleetTargets is a target text as the caller may read it: a field
// target on a field it doesn't see is replaced by hiddenFieldTarget (one
// on a key no field has stays: it hides nothing). With
// no request it is the text the audit log keeps, without targets on
// restricted fields. A text without field targets stays as it is. When the
// fields can't be read, every field target is replaced and err says why.
func (s *Server) maskFleetTargets(r *http.Request, text string) (masked string, err error) {
	if !strings.Contains(strings.ToLower(text), "field:") {
		return text, nil
	}
	var all, visible []*devicefields.Field
	if fields := s.fields(); fields == nil {
		err = errors.New("the device fields are not available")
	} else if all, err = fields.Fields(context.Background()); err == nil {
		viewer := &devicefields.Viewer{AllOrgs: true}
		if r != nil {
			viewer = s.fieldViewer(r)
		}
		visible = devicefields.Visible(all, viewer)
	}
	tokens := splitTargets(text)
	changed := false
	for i, token := range tokens {
		kind, value, prefixed := strings.Cut(token, ":")
		if !prefixed || strings.ToLower(kind) != "field" {
			continue
		}
		key, _, _ := strings.Cut(strings.TrimSpace(value), ":")
		key = strings.TrimSpace(key)
		if err != nil || devicefields.ByKey(all, key) != nil && devicefields.ByKey(visible, key) == nil {
			tokens[i] = hiddenFieldTarget
			changed = true
		}
	}
	if !changed {
		return text, err
	}
	return strings.Join(tokens, ", "), err
}
