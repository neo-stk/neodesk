package wazuh

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// How agents are linked to devices (B2, design rule 7, W60).
//
// A connection sees the devices of its scope: a connection of the server
// every device that is not deleted, a connection of an organization the
// devices of that organization (org_devices). It never links to, or
// suggests, a device outside it; host names repeat across organizations.
// A link holds only while the device's organization fits the connection:
// moving, deleting or re-numbering a device acts on its links in the same
// transaction (db package, wazuh_links.go), and every read checks the fit
// again (linkFits).
//
// Only two proofs link without a person, both ones NeoDesk can
// authenticate: the device reports the agent as its own over its sealed
// channel together with the fingerprint of the key NeoDesk issued for it
// (reported_device_id, part C3), and NeoDesk registered the agent for the
// device (registered_device_id, C1); agent_proofs.go works both out. A
// report without the matching key proves nothing and is the strongest
// suggestion (DeviceReportScore). The device's report is the
// stronger. A proof naming a device the connection can't see, or one that
// isn't there, links nothing. When several live agents prove the same
// device, the stronger proof wins, then the connected agent; agents still
// equal link nothing until one of them is gone. A proof beats a person's
// link to the same device and says so: an audit entry and a note of the
// sync name the link it replaced. A person who unlinks a proven link
// refuses that proof (refused_proof); the sync doesn't apply it again while
// it stays the same.
//
// Everything else is a suggestion that a person confirms or rejects,
// singly or in bulk, and that the sync never applies: the agent's label
// neodesk.device_id (LabelScore, "the agent says it is this device": the
// label is written by whoever is root on the endpoint, so it proves
// nothing), the form <host name>-<device id> NeoDesk gives the agents it
// registers (NeoDeskNameScore), the device's host name (HostNameScore) or
// its first part (ShortNameScore), plus AddressScore for an address in
// common. A rejected suggestion stays rejected while the agent exists. A
// device that has a linked agent is suggested for no other.
//
// Every change of a link is a write of the row the change read (its rev):
// a person's link or unlink and the sync never overwrite each other, and
// one linked agent per connection and device is a unique index.

// Scores of a suggestion.
const (
	DeviceReportScore = 150
	LabelScore        = 100
	NeoDeskNameScore  = 60
	HostNameScore     = 50
	ShortNameScore    = 40
	AddressScore      = 30
	MACScore          = AddressScore
)

// Reasons of a suggestion, in its reasons column and answers.
const (
	ReasonDeviceReport = "device_report"
	ReasonLabel        = "label"
	ReasonNeoDeskName  = "neodesk_name"
	ReasonHostName     = "host_name"
	ReasonShortName    = "short_name"
	ReasonAddress      = "address"
	ReasonMAC          = "mac"
)

// device is a device a connection may link to.
type device struct {
	ID    string
	Host  string
	Addr  string
	OrgID string
	// Orgs are all of the device's organizations (a device may be in
	// several): a server connection's row fits while its organization is
	// one of them, or none
	Orgs []string
	// Key is the device row's identity (deviceKey): the same across a new
	// id, another for a new device under an old id.
	Key string
}

// deviceKey is a device row's identity: its install's uuid and when the
// row was made.
const deviceKey = `COALESCE(p.uuid, '') || '|' || COALESCE(CAST(p.created_at AS TEXT), '')`

// peersAlive is the condition of a device that is not deleted and not a
// quick support session's temporary device.
func peersAlive(db *store.DB) string {
	return db.Pick(`COALESCE(p.soft_deleted, 0) = 0`, `NOT p.soft_deleted`) +
		` AND COALESCE(p.device_type, '') <> 'quick_support'`
}

// deviceOrg is a device's organization as everything else in the
// console reads it: the first of org_devices.
const deviceOrg = `COALESCE((SELECT MIN(od.org_id) FROM org_devices od WHERE od.device_id = p.id), '')`

// scopeCondition limits peers p to what a connection sees.
func scopeCondition(c *Connection) (string, []any) {
	if c.Scope == ScopeOrganization {
		return ` AND EXISTS (SELECT 1 FROM org_devices od2 WHERE od2.device_id = p.id AND od2.org_id = ?)`, []any{c.OrgID}
	}
	return "", nil
}

// visibleDevices reads the devices a connection sees, by id. An error
// (a console without the signal server's tables) means nothing is
// changed, never that every device is gone.
func (s *Service) visibleDevices(ctx context.Context, c *Connection) (map[string]device, error) {
	cond, args := scopeCondition(c)
	rows, err := s.o.DB.Query(ctx, `SELECT p.id, COALESCE(p.hostname, ''), COALESCE(p.ip, ''), `+deviceOrg+`, `+deviceKey+`
		FROM peers p WHERE `+peersAlive(s.o.DB)+cond, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]device{}
	for rows.Next() {
		var d device
		var addr string
		if err := rows.Scan(&d.ID, &d.Host, &addr, &d.OrgID, &d.Key); err != nil {
			return nil, err
		}
		d.Addr = normalAddr(addr)
		if c.Scope == ScopeOrganization {
			d.OrgID = c.OrgID
		}
		out[d.ID] = d
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	orgs, err := s.OrgsOfDevices(ctx)
	if err != nil {
		return nil, err
	}
	for id, d := range out {
		d.Orgs = orgs[id]
		out[id] = d
	}
	return out, nil
}

// normalAddr is the address of "host:port", "[v6]:port" or a plain
// address; "" for anything else.
func normalAddr(s string) string {
	s = strings.TrimSpace(s)
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return ""
	}
	return a.Unmap().WithZone("").String()
}

// usefulAddr reports whether an agent's address can be compared: not
// "any", no network, no loopback or unspecified address.
func usefulAddr(s string) string {
	a, err := netip.ParseAddr(s)
	if err != nil || a.IsLoopback() || a.IsUnspecified() {
		return ""
	}
	return a.Unmap().String()
}

// proofOf is the strongest proof an agent carries: its kind and device.
// A label is no proof.
func proofOf(a *AgentRow) (kind, deviceID string) {
	switch {
	case a.ReportedDeviceID != "":
		return LinkReported, a.ReportedDeviceID
	case a.RegisteredDeviceID != "":
		return LinkRegistered, a.RegisteredDeviceID
	}
	return "", ""
}

func proofKey(kind, deviceID string) string {
	if kind == "" {
		return ""
	}
	return kind + ":" + deviceID
}

func proofRank(kind string) int {
	switch kind {
	case LinkReported:
		return 2
	case LinkRegistered:
		return 1
	}
	return 0
}

// linkFits reports whether a link to a device holds for the connection:
// the device is one it sees, and for a connection of the server the row's
// organization is the device's now. None holds on a connection that names
// no group (groupMissing).
func linkFits(c *Connection, devices map[string]device, a *AgentRow) bool {
	// An organization's connection sees only its organization's devices.
	// A connection of the server fits every device (W98): its row fits
	// while the row's organization is none (the device had none when it
	// was linked) or still one of the device's; a device moved elsewhere
	// shows nothing, also before the lifecycle's statements ran
	if groupMissing(c) {
		return false
	}
	d, ok := devices[a.DeviceID]
	if !ok || c.Scope == ScopeOrganization || a.OrgID == "" {
		return ok
	}
	return slices.Contains(d.Orgs, a.OrgID)
}

// relink works out every live agent's link from what is stored and
// writes the ones that changed, each against the row it read, then the
// suggestions. A row a person changed meanwhile is left as the person
// left it.
func (s *Service) relink(ctx context.Context, c *Connection, run *syncRun, now int64, res *SyncResult) error {
	devices, err := s.visibleDevices(ctx, c)
	if err != nil {
		return err
	}
	// The proofs first, from NeoDesk's registrations and the devices'
	// reports (agent_proofs.go)
	unproven, err := s.applyProofs(ctx, c, run, devices)
	if err != nil {
		return err
	}
	agents, err := loadAgents(ctx, s.o.DB, `connection_id = ? AND gone_ms = 0 ORDER BY agent_id`, c.ID)
	if err != nil {
		return err
	}
	if s.beforeRelinkWrite != nil {
		s.beforeRelinkWrite()
	}
	type claim struct {
		a    *AgentRow
		kind string
	}
	claims := map[string][]claim{}
	for _, a := range agents {
		kind, id := proofOf(a)
		if kind == "" || proofKey(kind, id) == a.RefusedProof {
			continue
		}
		if _, ok := devices[id]; !ok {
			continue
		}
		claims[id] = append(claims[id], claim{a, kind})
	}
	winner := map[string]string{} // agent id -> link kind
	taken := map[string]bool{}    // devices a proof holds
	for id, cs := range claims {
		sort.SliceStable(cs, func(i, j int) bool {
			if r1, r2 := proofRank(cs[i].kind), proofRank(cs[j].kind); r1 != r2 {
				return r1 > r2
			}
			return cs[i].a.Status == "active" && cs[j].a.Status != "active"
		})
		if len(cs) > 1 && proofRank(cs[0].kind) == proofRank(cs[1].kind) && (cs[0].a.Status == "active") == (cs[1].a.Status == "active") {
			continue
		}
		winner[cs[0].a.AgentID] = cs[0].kind
		taken[id] = true
	}
	// The holder of each device as read
	holder := map[string]*AgentRow{}
	for _, a := range agents {
		if a.DeviceID != "" {
			holder[a.DeviceID] = a
		}
	}
	type change struct {
		a, next *AgentRow
		note    string
	}
	var ends, starts []change
	for _, a := range agents {
		next := *a
		_, id := proofOf(a)
		note := ""
		switch {
		case winner[a.AgentID] != "":
			next.DeviceID, next.LinkKind, next.LinkedBy = id, winner[a.AgentID], ""
			switch {
			case a.DeviceID == id && !isProof(a.LinkKind) && a.LinkKind != "":
				note = "its own " + a.LinkKind + " link to the device, made by a person, is proven now"
			case holder[id] != nil && holder[id].AgentID != a.AgentID && !isProof(holder[id].LinkKind):
				note = "it replaced the " + holder[id].LinkKind + " link of agent " + holder[id].AgentID
			}
			if a.DeviceID != "" && a.DeviceID != id && !isProof(a.LinkKind) {
				note = joinNote(note, "its own "+a.LinkKind+" link to device "+a.DeviceID+" ended")
			}
		case (a.LinkKind == LinkConfirmed || a.LinkKind == LinkManual) && !taken[a.DeviceID] && linkFits(c, devices, a):
			// a person's link stays while its device is there and fits
		default:
			next.DeviceID, next.LinkKind, next.LinkedBy = "", "", ""
		}
		if next.DeviceID != a.DeviceID || next.LinkKind != a.LinkKind {
			next.LinkedMS = now
			if next.DeviceID == "" {
				next.LinkedMS = 0
			}
		}
		next.OrgID = rowOrg(c, devices, next.DeviceID)
		if next.DeviceID == a.DeviceID && next.LinkKind == a.LinkKind && next.OrgID == a.OrgID && next.LinkedMS == a.LinkedMS {
			continue
		}
		if next.DeviceID == "" {
			ends = append(ends, change{a: a, next: &next})
		} else {
			starts = append(starts, change{a: a, next: &next, note: note})
		}
	}
	// A device's holder that a start displaces ends in the start's own
	// transaction, so both commit or neither does
	displaced := map[string]bool{}
	for _, st := range starts {
		if h := holder[st.next.DeviceID]; h != nil && h.AgentID != st.a.AgentID {
			displaced[h.AgentID] = true
		}
	}
	endRow := func(a *AgentRow) *AgentRow {
		end := *a
		end.DeviceID, end.LinkKind, end.LinkedBy, end.LinkedMS = "", "", "", 0
		end.OrgID = rowOrg(c, devices, "")
		return &end
	}
	for _, ch := range ends {
		if displaced[ch.a.AgentID] {
			continue
		}
		err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
			if err := run.guard(ctx, tx); err != nil {
				return err
			}
			return s.writeDeviceLink(ctx, tx, ch.next)
		})
		switch {
		case err == nil:
			holder[ch.a.DeviceID] = nil
			*ch.a = *ch.next
			res.Unlinked++
		case errors.Is(err, errRaced):
			// a person changed the row meanwhile: theirs stands
		default:
			return err
		}
	}
	for _, ch := range starts {
		d := devices[ch.next.DeviceID]
		h := holder[ch.next.DeviceID]
		if h != nil && (h.AgentID == ch.a.AgentID || h.DeviceID != ch.next.DeviceID) {
			// itself, or a holder whose own start moved it elsewhere
			h = nil
		}
		var hEnd *AgentRow
		if h != nil {
			hEnd = endRow(h)
		}
		next := *ch.next
		next.Rev = ch.a.Rev
		err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
			if err := run.guard(ctx, tx); err != nil {
				return err
			}
			// The device is still the row it was when read: a new id or a
			// new device under the old id is no longer this one
			if err := sameDevice(ctx, tx, s.o.DB, c, d); err != nil {
				return err
			}
			if hEnd != nil {
				if err := s.writeDeviceLink(ctx, tx, hEnd); err != nil {
					return err
				}
			}
			if err := s.writeDeviceLink(ctx, tx, &next); err != nil {
				if isUniqueViolation(err) {
					return errRaced
				}
				return err
			}
			return nil
		})
		switch {
		case err == nil:
			if h != nil {
				*h = *hEnd
				res.Unlinked++
			}
			if ch.a.DeviceID != "" && holder[ch.a.DeviceID] == ch.a {
				holder[ch.a.DeviceID] = nil
			}
			*ch.a = next
			holder[next.DeviceID] = ch.a
			res.Linked++
			if ch.note != "" {
				note := "agent " + next.AgentID + " linked to device " + next.DeviceID + " by " + proofName(next.LinkKind) + "; " + ch.note
				res.Notes = append(res.Notes, note)
				if s.o.Audit != nil {
					s.o.Audit(ConnectionRefs(ctx, c, next.DeviceID), "wazuh_agent_linked", Label(c)+": "+note)
				}
			}
		case errors.Is(err, errRaced), errors.Is(err, ErrDeviceNotVisible):
			res.Notes = append(res.Notes, "agent "+next.AgentID+" was not linked to device "+next.DeviceID+
				" by "+proofName(next.LinkKind)+": the agent, the device or its link changed meanwhile, and stay as they are")
		default:
			return err
		}
	}
	linked := map[string]bool{}
	agents, err = loadAgents(ctx, s.o.DB, `connection_id = ? AND gone_ms = 0 ORDER BY agent_id`, c.ID)
	if err != nil {
		return err
	}
	for _, a := range agents {
		if a.DeviceID != "" && linkFits(c, devices, a) {
			linked[a.DeviceID] = true
		}
	}
	return s.suggest(ctx, c, run, agents, devices, linked, unproven, now, res)
}

// sameDevice checks in q that a device is still the row it was read as:
// the same id, alive, in the connection's scope, with the same identity.
func sameDevice(ctx context.Context, q store.Querier, db *store.DB, c *Connection, d device) error {
	cond, args := scopeCondition(c)
	var key string
	err := q.QueryRow(ctx, `SELECT `+deviceKey+` FROM peers p WHERE p.id = ? AND `+peersAlive(db)+cond,
		append([]any{d.ID}, args...)...).Scan(&key)
	if err != nil || key != d.Key {
		return ErrDeviceNotVisible
	}
	return nil
}

// isUniqueViolation reports a refused second link of one device.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") || strings.Contains(msg, "duplicate key") || strings.Contains(msg, "23505")
}

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	return a + " and " + b
}

func proofName(kind string) string {
	switch kind {
	case LinkReported:
		return "the device's own report"
	case LinkRegistered:
		return "NeoDesk's registration"
	}
	return kind
}

// rowOrg is the organization written into an agent's row: the
// connection's, or for a connection of the server the linked device's.
func rowOrg(c *Connection, devices map[string]device, deviceID string) string {
	if c.Scope == ScopeOrganization {
		return c.OrgID
	}
	if deviceID == "" {
		return ""
	}
	return devices[deviceID].OrgID
}

// candidate is a suggested device and why.
type candidate struct {
	deviceID string
	score    int
	reasons  []string
}

// candidatesFor scores the devices that may be an agent's and keeps every
// reason that matched, strongest first: the device's own report of it,
// the device its label names, the name NeoDesk gives the agents it
// registers, the host name, the first part of the host name, then a
// shared address. The strongest report, label or name match is the
// score, the address adds to it. The first part of the host name counts
// only for a device no whole name matched: for the same name it is no
// evidence of its own.
func candidatesFor(a *AgentRow, devices map[string]device, byHost, byShort map[string][]device, linked map[string]bool, reportedBy []string) []candidate {
	scores := map[string]*candidate{}
	add := func(d device, score int, reason string) {
		if linked[d.ID] {
			return
		}
		cand := scores[d.ID]
		if cand == nil {
			cand = &candidate{deviceID: d.ID}
			scores[d.ID] = cand
		}
		cand.score = max(cand.score, score)
		cand.reasons = append(cand.reasons, reason)
	}
	// The device says it runs this agent, without the key NeoDesk issued
	// for it: the strongest suggestion
	for _, id := range reportedBy {
		if d, ok := devices[id]; ok {
			add(d, DeviceReportScore, ReasonDeviceReport)
		}
	}
	// named holds the devices a whole name already matched: the first
	// part of the same name is no evidence of its own for them
	named := map[string]bool{}
	if d, ok := devices[a.LabelDeviceID]; ok && a.LabelDeviceID != "" {
		add(d, LabelScore, ReasonLabel)
	}
	name := strings.ToLower(a.Name)
	if name != "" {
		// <host name>-<device id>, as NeoDesk names the agents it registers
		if i := strings.LastIndex(name, "-"); i > 0 {
			for _, d := range byHost[name[:i]] {
				if strings.EqualFold(d.ID, name[i+1:]) {
					add(d, NeoDeskNameScore, ReasonNeoDeskName)
					named[d.ID] = true
				}
			}
		}
		for _, d := range byHost[name] {
			add(d, HostNameScore, ReasonHostName)
			named[d.ID] = true
		}
		for _, d := range byShort[shortName(name)] {
			if !named[d.ID] {
				add(d, ShortNameScore, ReasonShortName)
			}
		}
	}
	addr := usefulAddr(a.IP)
	out := make([]candidate, 0, len(scores))
	for id, cand := range scores {
		if d := devices[id]; addr != "" && d.Addr == addr {
			cand.score += AddressScore
			cand.reasons = append(cand.reasons, ReasonAddress)
		}
		out = append(out, *cand)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].deviceID < out[j].deviceID
	})
	return out
}

func shortName(s string) string {
	if i := strings.IndexByte(s, '.'); i > 0 {
		return s[:i]
	}
	return s
}

// suggest writes the open suggestions of the connection's live, unlinked
// agents and removes the open ones that no longer hold; a suggestion that
// didn't change is not written. Rejected ones stay.
func (s *Service) suggest(ctx context.Context, c *Connection, run *syncRun, agents []*AgentRow, devices map[string]device, linked map[string]bool,
	reported map[string][]string, now int64, res *SyncResult) error {
	byHost, byShort := map[string][]device{}, map[string][]device{}
	for _, d := range devices {
		h := strings.ToLower(strings.TrimSpace(d.Host))
		if h == "" {
			continue
		}
		byHost[h] = append(byHost[h], d)
		byShort[shortName(h)] = append(byShort[shortName(h)], d)
	}
	candidates := func(a *AgentRow) []candidate {
		return candidatesFor(a, devices, byHost, byShort, linked, reported[a.AgentID])
	}
	var macMatches map[suggestionKey]bool
	if stateEnabled(c, SyncInventory) {
		macMatches = s.candidateMACMatches(ctx, agents, candidates)
	}
	existing := map[suggestionKey]storedSuggestion{}
	rows, err := s.o.DB.Query(ctx, `SELECT agent_id, device_id, state, score, reasons, COALESCE(org_id, '') FROM wazuh_link_suggestions
		WHERE connection_id = ?`, c.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var k suggestionKey
		var st storedSuggestion
		if err := rows.Scan(&k.agent, &k.device, &st.state, &st.score, &st.reasons, &st.org); err != nil {
			rows.Close()
			return err
		}
		existing[k] = st
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	want := map[suggestionKey]bool{}
	return s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		return s.suggestIn(ctx, tx, c, agents, devices, candidates, macMatches, now, res, existing, want)
	})
}

// suggestIn writes the suggestions with tx.
func (s *Service) suggestIn(ctx context.Context, tx *store.Tx, c *Connection, agents []*AgentRow, devices map[string]device, candidates func(*AgentRow) []candidate,
	macMatches map[suggestionKey]bool, now int64, res *SyncResult, existing map[suggestionKey]storedSuggestion, want map[suggestionKey]bool) error {
	// The manager's own agent is no agent waiting for a device: it is never
	// suggested, and a suggestion stored for it before goes
	manager := s.managerAgentOf(c)
	if _, err := tx.Exec(ctx, `DELETE FROM wazuh_link_suggestions WHERE connection_id = ? AND agent_id = ?`, c.ID, manager); err != nil {
		return err
	}
	for _, a := range agents {
		if a.DeviceID != "" || a.AgentID == manager {
			continue
		}
		for _, cand := range candidates(a) {
			k := suggestionKey{a.AgentID, cand.deviceID}
			if macMatches[k] {
				cand.score += MACScore
				cand.reasons = append(cand.reasons, ReasonMAC)
			}
			want[k] = true
			org := devices[cand.deviceID].OrgID
			reasons := strings.Join(cand.reasons, ",")
			old, ok := existing[k]
			switch {
			case ok && old.state == "rejected":
			case ok && old.score == cand.score && old.reasons == reasons && old.org == org:
			case ok:
				if _, err := tx.Exec(ctx, `UPDATE wazuh_link_suggestions SET score = ?, reasons = ?, org_id = ?, updated_ms = ?, review_key = ?
					WHERE connection_id = ? AND agent_id = ? AND device_id = ? AND state = 'open'`,
					cand.score, reasons, nullable(org), now, rand.Text(), c.ID, a.AgentID, cand.deviceID); err != nil {
					return err
				}
			default:
				if _, err := tx.Exec(ctx, `INSERT INTO wazuh_link_suggestions (connection_id, agent_id, device_id, org_id, score,
					reasons, state, created_ms, updated_ms, review_key) VALUES (?, ?, ?, ?, ?, ?, 'open', ?, ?, ?) ON CONFLICT DO NOTHING`,
					c.ID, a.AgentID, cand.deviceID, nullable(org), cand.score, reasons, now, now, rand.Text()); err != nil {
					return err
				}
				res.Suggested++
			}
		}
	}
	for k, st := range existing {
		if st.state == "open" && !want[k] {
			if _, err := tx.Exec(ctx, `DELETE FROM wazuh_link_suggestions WHERE connection_id = ? AND agent_id = ? AND device_id = ? AND state = 'open'`,
				c.ID, k.agent, k.device); err != nil {
				return err
			}
		}
	}
	return nil
}

type suggestionKey struct{ agent, device string }

type storedSuggestion struct {
	state, reasons, org string
	score               int
}

// ---- what people do

// Errors of the link actions.
var (
	// ErrDeviceNotVisible: the device is not there or not in the
	// connection's scope.
	ErrDeviceNotVisible = errors.New("wazuh: the connection can't link to this device")
	// ErrReviewChanged means the reviewed agent or suggestion changed.
	ErrReviewChanged = errors.New("wazuh: the agent or suggestion changed meanwhile")
	// ErrLinkConflict means the device has another linked agent, or the agent is linked already.
	ErrLinkConflict = errors.New("wazuh: the device or the agent is linked already")
	// ErrAgentGone: Wazuh no longer lists the agent.
	ErrAgentGone = errors.New("wazuh: Wazuh no longer lists this agent")
	// ErrSuggestionNotFound: no open suggestion of that agent and device.
	ErrSuggestionNotFound = errors.New("wazuh: no open suggestion of this agent and device")
	// ErrManagerAgent: the manager's own agent (000) links to no device.
	ErrManagerAgent = errors.New("wazuh: the manager's own agent links to no device")
)

// Link links an agent to a device by a person's hand. An agent that is
// linked already, or a device another agent of the connection is linked
// to, is a conflict: unlink first.
func (s *Service) Link(ctx context.Context, connID, agentID, deviceID, by string, expected ...string) (*AgentRow, error) {
	c, err := s.agentConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	d, err := s.visibleDevice(ctx, c, deviceID)
	if err != nil {
		return nil, err
	}
	var out *AgentRow
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		out, err = s.linkTx(ctx, tx, c, agentID, d, by, LinkManual, expected...)
		return err
	})
	if err != nil {
		return nil, err
	}
	// The kept fields follow at once; the next sync writes them again if
	// this fails
	_ = s.writeFields(ctx, c, nil)
	return out, nil
}

// linkTx links an agent within tx against the row it reads: the agent
// must be unlinked and live and not the manager's own, the device free.
func (s *Service) linkTx(ctx context.Context, tx *store.Tx, c *Connection, agentID string, d device, by, kind string, expected ...string) (*AgentRow, error) {
	if agentID == s.managerAgentOf(c) {
		return nil, ErrManagerAgent
	}
	a, err := readReviewedAgent(ctx, tx, c.ID, agentID, firstVersion(expected))
	if err != nil {
		return nil, err
	}
	if a.GoneMS != 0 {
		return nil, ErrAgentGone
	}
	if a.DeviceID != "" {
		if a.DeviceID == d.ID {
			return a, nil
		}
		return nil, ErrLinkConflict
	}
	if err := sameDevice(ctx, tx, s.o.DB, c, d); err != nil {
		return nil, err
	}
	var other int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_agents WHERE connection_id = ? AND device_id = ? AND agent_id <> ?`,
		c.ID, d.ID, agentID).Scan(&other); err != nil {
		return nil, err
	}
	if other > 0 {
		return nil, ErrLinkConflict
	}
	// A proof of another device that the person overrules is refused, so
	// the next sync doesn't undo the person's link
	if pk, pid := proofOf(a); pk != "" && pid != d.ID {
		a.RefusedProof = proofKey(pk, pid)
	}
	a.DeviceID, a.LinkKind, a.LinkedBy, a.LinkedMS = d.ID, kind, by, s.o.Now().UnixMilli()
	a.OrgID = rowOrg(c, map[string]device{d.ID: d}, d.ID)
	if err := s.writeDeviceLink(ctx, tx, a); err != nil {
		if firstVersion(expected) != "" && errors.Is(err, errRaced) {
			return nil, ErrReviewChanged
		}
		// Changed meanwhile, or the unique index found another link
		return nil, ErrLinkConflict
	}
	if _, err := tx.Exec(ctx, `DELETE FROM wazuh_link_suggestions WHERE connection_id = ? AND agent_id = ? AND state = 'open'`, c.ID, agentID); err != nil {
		return nil, err
	}
	return a, nil
}

// Unlink removes an agent's link against the row it reads. A proven link
// is refused: the sync doesn't apply the same proof again. The device is
// not suggested for the agent again either (a rejected suggestion).
func (s *Service) Unlink(ctx context.Context, connID, agentID, by string, expected ...string) (*AgentRow, string, error) {
	c, err := s.agentConnection(ctx, connID)
	if err != nil {
		return nil, "", err
	}
	var out *AgentRow
	var was string
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		a, err := readReviewedAgent(ctx, tx, connID, agentID, firstVersion(expected))
		if err != nil {
			return err
		}
		out, was = a, a.DeviceID
		if was == "" {
			return nil
		}
		wasOrg := a.OrgID
		if pk, pid := proofOf(a); pk != "" {
			a.RefusedProof = proofKey(pk, pid)
		}
		now := s.o.Now().UnixMilli()
		a.DeviceID, a.LinkKind, a.LinkedBy, a.LinkedMS = "", "", "", 0
		a.OrgID = rowOrg(c, nil, "")
		if err := s.writeDeviceLink(ctx, tx, a); err != nil {
			if errors.Is(err, errRaced) {
				if firstVersion(expected) != "" {
					return ErrReviewChanged
				}
				return ErrLinkConflict
			}
			return err
		}
		if wasOrg == "" {
			wasOrg = deviceOrgOf(ctx, tx, c, was)
		}
		_, err = tx.Exec(ctx, `INSERT INTO wazuh_link_suggestions (connection_id, agent_id, device_id, org_id, score, reasons, state,
			created_ms, updated_ms, decided_ms, decided_by) VALUES (?, ?, ?, ?, 0, '', 'rejected', ?, ?, ?, ?)
			ON CONFLICT (connection_id, agent_id, device_id) DO UPDATE SET state = 'rejected', decided_ms = excluded.decided_ms,
			decided_by = excluded.decided_by, updated_ms = excluded.updated_ms`,
			connID, agentID, was, nullable(wasOrg), now, now, now, by)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	if was != "" {
		_ = s.writeFields(ctx, c, nil)
	}
	return out, was, nil
}

// A version is an opaque snapshot of the registration and its link revision.
func agentReviewVersion(key string, rev int64) string {
	return fmt.Sprintf("%s:%d", key, rev)
}

func firstVersion(expected []string) string {
	if len(expected) != 0 {
		return expected[0]
	}
	return ""
}

func readReviewedAgent(ctx context.Context, tx *store.Tx, connID, agentID, expected string) (*AgentRow, error) {
	a, err := loadAgent(ctx, tx, connID, agentID)
	if expected != "" && (errors.Is(err, ErrAgentNotFound) || (err == nil && expected != agentReviewVersion(a.RowKey, a.Rev))) {
		return nil, ErrReviewChanged
	}
	return a, err
}

func (s *Service) reviewSuggestion(ctx context.Context, tx *store.Tx, c *Connection, p Pair) error {
	if p.AgentVersion != "" {
		// Hold this row through Reject, which only writes the suggestion.
		res, err := tx.Exec(ctx, `UPDATE wazuh_agents SET rev = rev WHERE connection_id = ? AND agent_id = ?
			AND (row_key || ':' || CAST(rev AS TEXT)) = ? AND gone_ms = 0`, c.ID, p.AgentID, p.AgentVersion)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrReviewChanged
		}
	}
	var version string
	scope, scopeArgs := scopeSuggestions(s.o.DB, c, "s")
	args := append([]any{c.ID, p.AgentID, p.DeviceID}, scopeArgs...)
	err := tx.QueryRow(ctx, `SELECT s.review_key FROM wazuh_link_suggestions s
		WHERE s.connection_id = ? AND s.agent_id = ? AND s.device_id = ? AND s.state = 'open'`+
		scope+s.o.DB.Pick("", " FOR UPDATE"), args...).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && p.SuggestionVersion != "" && version != p.SuggestionVersion) {
		if p.SuggestionVersion != "" {
			return ErrReviewChanged
		}
		return ErrSuggestionNotFound
	}
	return err
}

// Pair names a suggestion: an agent and a device.
type Pair struct {
	AgentID           string `json:"agent_id"`
	DeviceID          string `json:"device_id"`
	AgentVersion      string `json:"agent_version,omitempty"`
	SuggestionVersion string `json:"suggestion_version,omitempty"`
}

// Outcome is what a bulk action did with one pair: confirmed, rejected,
// conflict (the device or the agent is linked meanwhile), not_found
// (no open suggestion of that pair), gone (Wazuh no longer lists the
// agent), not_visible (the device left the connection's scope) or manager
// (the manager's own agent links to no device). OrgID is the device's
// organization, for the audit entries.
type Outcome struct {
	AgentID  string `json:"agent_id"`
	DeviceID string `json:"device_id"`
	Outcome  string `json:"outcome"`
	OrgID    string `json:"-"`
}

// Confirm links each pair's agent to its device, each in a transaction of
// its own: a conflict in one leaves the others as they are.
func (s *Service) Confirm(ctx context.Context, connID string, pairs []Pair, by string) ([]Outcome, error) {
	c, err := s.agentConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	out := make([]Outcome, 0, len(pairs))
	for _, p := range pairs {
		o := Outcome{AgentID: p.AgentID, DeviceID: p.DeviceID}
		d, derr := s.visibleDevice(ctx, c, p.DeviceID)
		o.OrgID = d.OrgID
		err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
			if err := lockConnection(c.ID)(ctx, tx); err != nil {
				return err
			}
			if err := s.reviewSuggestion(ctx, tx, c, p); err != nil {
				return err
			}
			if derr != nil {
				return derr
			}
			_, err := s.linkTx(ctx, tx, c, p.AgentID, d, by, LinkConfirmed, p.AgentVersion)
			return err
		})
		if errors.Is(err, ErrSuggestionNotFound) {
			o.Outcome = "not_found"
		} else {
			o.Outcome = outcomeOf(err, "confirmed")
			if o.Outcome == "error" {
				return out, err
			}
		}
		out = append(out, o)
	}
	_ = s.writeFields(ctx, c, nil)
	return out, nil
}

// Reject marks each pair's open suggestion rejected; it stays so.
func (s *Service) Reject(ctx context.Context, connID string, pairs []Pair, by string) ([]Outcome, error) {
	c, err := s.agentConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	now := s.o.Now().UnixMilli()
	out := make([]Outcome, 0, len(pairs))
	for _, p := range pairs {
		o := Outcome{AgentID: p.AgentID, DeviceID: p.DeviceID, Outcome: "rejected", OrgID: deviceOrgOf(ctx, s.o.DB, c, p.DeviceID)}
		err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
			if err := lockConnection(c.ID)(ctx, tx); err != nil {
				return err
			}
			if err := s.reviewSuggestion(ctx, tx, c, p); err != nil {
				return err
			}
			return affected(tx.Exec(ctx, `UPDATE wazuh_link_suggestions SET state = 'rejected', decided_ms = ?, decided_by = ?, updated_ms = ?
				WHERE connection_id = ? AND agent_id = ? AND device_id = ? AND state = 'open'`, now, by, now, connID, p.AgentID, p.DeviceID))
		})
		o.Outcome = outcomeOf(err, "rejected")
		if o.Outcome == "error" {
			return out, err
		}
		out = append(out, o)
	}
	return out, nil
}

func outcomeOf(err error, ok string) string {
	switch {
	case err == nil:
		return ok
	case errors.Is(err, ErrLinkConflict):
		return "conflict"
	case errors.Is(err, ErrAgentGone):
		return "gone"
	case errors.Is(err, ErrDeviceNotVisible):
		return "not_visible"
	case errors.Is(err, ErrAgentNotFound), errors.Is(err, ErrSuggestionNotFound), errors.Is(err, ErrChanged):
		return "not_found"
	case errors.Is(err, ErrReviewChanged):
		return "review_changed"
	case errors.Is(err, ErrManagerAgent):
		return "manager"
	}
	return "error"
}

// usableConnection loads a connection whose organization is there.
func (s *Service) usableConnection(ctx context.Context, connID string) (*Connection, error) {
	c, err := loadConnection(ctx, s.o.DB, connID)
	if err != nil {
		return nil, err
	}
	if err := orgGone(ctx, s.o.DB, c); err != nil {
		return nil, err
	}
	return c, nil
}

// agentConnection is usableConnection for what works on the connection's
// agents: it needs its group as well.
func (s *Service) agentConnection(ctx context.Context, connID string) (*Connection, error) {
	c, err := s.usableConnection(ctx, connID)
	if err == nil && groupMissing(c) {
		return nil, groupRefusal(c)
	}
	return c, err
}

// visibleDevice reads one device the connection sees.
func (s *Service) visibleDevice(ctx context.Context, c *Connection, id string) (device, error) {
	var d device
	if !DeviceIDPattern.MatchString(id) {
		return d, ErrDeviceNotVisible
	}
	cond, args := scopeCondition(c)
	var addr string
	err := s.o.DB.QueryRow(ctx, `SELECT p.id, COALESCE(p.hostname, ''), COALESCE(p.ip, ''), `+deviceOrg+`, `+deviceKey+` FROM peers p
		WHERE p.id = ? AND `+peersAlive(s.o.DB)+cond, append([]any{id}, args...)...).Scan(&d.ID, &d.Host, &addr, &d.OrgID, &d.Key)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrDeviceNotVisible
	}
	if err != nil {
		return d, err
	}
	d.Addr = normalAddr(addr)
	if c.Scope == ScopeOrganization {
		d.OrgID = c.OrgID
	}
	orgs, err := s.OrgsOfDevice(ctx, d.ID)
	if err != nil {
		return d, err
	}
	d.Orgs = orgs
	return d, nil
}

// DeviceOrg is the organization a device's rows of the connection carry:
// the connection's, or for a connection of the server the device's own.
func (s *Service) DeviceOrg(ctx context.Context, c *Connection, id string) string {
	return deviceOrgOf(ctx, s.o.DB, c, id)
}

func deviceOrgOf(ctx context.Context, q store.Querier, c *Connection, id string) string {
	if c.Scope == ScopeOrganization {
		return c.OrgID
	}
	var org string
	_ = q.QueryRow(ctx, `SELECT `+deviceOrg+` FROM peers p WHERE p.id = ?`, id).Scan(&org)
	return org
}

// Relink works the links and suggestions of a connection out again from
// what is stored, without asking Wazuh.
func (s *Service) Relink(ctx context.Context, connID string) (*SyncResult, error) {
	c, err := s.agentConnection(ctx, connID)
	if err != nil {
		return nil, err
	}
	res := &SyncResult{ConnectionID: connID}
	return res, s.relink(ctx, c, nil, s.o.Now().UnixMilli(), res)
}

// OrgsOfDevice lists the organizations a device is in (org_devices): a
// device may be in several, and is held to each. None for a device of no
// organization or a console without organizations; an error when they
// can't be read.
func (s *Service) OrgsOfDevice(ctx context.Context, id string) ([]string, error) {
	if ok, err := tableThere(ctx, s.o.DB, "org_devices"); err != nil || !ok {
		return nil, err
	}
	rows, err := s.o.DB.Query(ctx, `SELECT org_id FROM org_devices WHERE device_id = ? ORDER BY org_id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var org string
		if err := rows.Scan(&org); err != nil {
			return nil, err
		}
		out = append(out, org)
	}
	return out, rows.Err()
}

// OrgsOfDevices is OrgsOfDevice of every device that has an
// organization.
func (s *Service) OrgsOfDevices(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	if ok, err := tableThere(ctx, s.o.DB, "org_devices"); err != nil || !ok {
		return out, err
	}
	rows, err := s.o.DB.Query(ctx, `SELECT device_id, org_id FROM org_devices ORDER BY device_id, org_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, org string
		if err := rows.Scan(&id, &org); err != nil {
			return nil, err
		}
		out[id] = append(out[id], org)
	}
	return out, rows.Err()
}

// tableThere reports whether a table of the signal server is there; an
// error when that can't be read.
func tableThere(ctx context.Context, db *store.DB, name string) (bool, error) {
	var exists bool
	err := db.QueryRow(ctx, db.Pick(
		`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`,
		`SELECT to_regclass(?) IS NOT NULL`), name).Scan(&exists)
	return exists, err
}

// MembershipsOf reads the organizations an account is a member of
// (org_users), as devicefields.Memberships does, but answers an error
// when they can't be read instead of none: the routes refuse then.
func (s *Service) MembershipsOf(ctx context.Context, userID int64, username string) (map[string]bool, error) {
	orgs := map[string]bool{}
	if ok, err := tableThere(ctx, s.o.DB, "org_users"); err != nil || !ok {
		return orgs, err
	}
	// The rows linked to the account; a database whose org_users has no
	// such column, the rows of its name (devicefields.Memberships)
	n, err := columnCount(ctx, s.o.DB, "org_users", "server_user_id")
	if err != nil {
		return nil, err
	}
	var rows *sql.Rows
	if n > 0 {
		rows, err = s.o.DB.Query(ctx, `SELECT org_id FROM org_users WHERE server_user_id = ? AND server_user_id > 0`, userID)
	} else {
		rows, err = s.o.DB.Query(ctx, `SELECT org_id FROM org_users WHERE username = ?`, username)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var org string
		if err := rows.Scan(&org); err != nil {
			return nil, err
		}
		orgs[org] = true
	}
	return orgs, rows.Err()
}
