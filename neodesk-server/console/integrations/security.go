package integrations

import (
	"context"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// Security events (security.*) say what the server refused or noticed:
// an address on the blocklist, a banned device trying to register, a
// device's key that doesn't match, a rate limit, a relay leg the relay
// refused, device tokens refused again and again, a new device, a join
// request that has waited long.
//
// The refusals come from outside, so one address can raise them as fast as
// it can send. Each is queued once per type, reason and address (an IPv6
// address by its /64, a relay node by its ID) in SecurityWindow; the next
// one queued for that key says in "suppressed" how many were left out. A
// key whose window ends with some left out and nothing after them sends a
// summary (FlushSecurity): an event of the same type with "summary": "yes"
// (ordinary events don't carry the key), the count in "suppressed", the
// key's reason, and only what the key itself names (its address when it
// is one address, its relay node), nothing of the last event it counted.
// Counts past the keys the cap tells apart go into one summary of the type
// without an address. A count leaves the cap only once its summary is in
// the queue. Over every key together at most SecurityBudget events and
// summaries a window are queued, so many forged addresses can't fill the
// queue either; the last flush when the instance stops keeps to the budget
// too and logs how many it couldn't send, which are lost. The budget and
// the windows are per process: each instance of a cluster has its own.
//
// A new device and a waiting join request are one event per item of the
// security alerts: they are not capped, and the alerts mark an item as
// told only once its event is queued. NeoDesk's own detections (package
// detections) are one event per detection: an account's sweep that goes
// on is told once an hour, a raised role, a first fleet task and a break
// of the audit log's chain once.
//
// A device ID a request only claimed (the ID of a registration from a
// blocked address, of a key that doesn't match) goes into claimed_id; the
// event's device, and with it its organization, is set only for a device
// the server knows to be that device.

// The security events. A kind is the part after "security.".
const (
	// SecurityAddressBlocked: an address or device ID on the blocklist
	// tried to register.
	SecurityAddressBlocked Type = "security.address_blocked"
	// SecurityBannedDevice: a banned device tried to register.
	SecurityBannedDevice Type = "security.banned_device"
	// SecurityKeyMismatch: a device's key or uuid didn't match.
	SecurityKeyMismatch Type = "security.key_mismatch"
	// SecurityRateLimited: an address went past the registration limit.
	SecurityRateLimited Type = "security.rate_limited"
	// SecurityRelayRefused: the relay refused a leg.
	SecurityRelayRefused Type = "security.relay_refused"
	// SecurityNewDevice: a device got in without an admin's click (the
	// security alert "new device").
	SecurityNewDevice Type = "security.new_device"
	// SecurityJoinRequestWaiting: a join request has waited longer than
	// JoinRequestWaitingAfter.
	SecurityJoinRequestWaiting Type = "security.join_request_waiting"
	// SecurityDeviceTokenRefused: an address had device tokens refused
	// again and again.
	SecurityDeviceTokenRefused Type = "security.device_token_refused"
	// What NeoDesk detected itself (package detections), one event each:
	// SecurityRaisedRoleUsed: an account used a permission its role was
	// raised to minutes before.
	SecurityRaisedRoleUsed Type = "security.raised_role_used"
	// SecuritySessionSweep: an account opened sessions to many different
	// devices in a short time.
	SecuritySessionSweep Type = "security.session_sweep"
	// SecurityFirstFleetTask: an account's first fleet task went to many
	// devices.
	SecurityFirstFleetTask Type = "security.first_fleet_task"
	// SecurityAuditChainBroken: the audit log's hash chain is broken, or
	// the log went backwards.
	SecurityAuditChainBroken Type = "security.audit_chain_broken"
)

// Detected reports whether t is a detection of NeoDesk's own (package
// detections) rather than something from outside.
func Detected(t Type) bool {
	switch t {
	case SecurityRaisedRoleUsed, SecuritySessionSweep, SecurityFirstFleetTask, SecurityAuditChainBroken:
		return true
	}
	return false
}

// JoinRequestWaitingAfter is how long a join request waits before it is a
// security event.
const JoinRequestWaitingAfter = time.Hour

// securityKinds are the kinds the signal and relay servers publish on
// the bus (events.EventSecurity).
var securityKinds = map[string]Type{
	"address_blocked": SecurityAddressBlocked, "banned_device": SecurityBannedDevice,
	"key_mismatch": SecurityKeyMismatch, "rate_limited": SecurityRateLimited, "relay_refused": SecurityRelayRefused,
}

// oneShot are the security events that are one per item: not capped.
func oneShot(t Type) bool {
	return t == SecurityNewDevice || t == SecurityJoinRequestWaiting || Detected(t)
}

// The cap of the security events.
const (
	SecurityWindow = time.Minute
	SecurityBudget = 600
	// maxSecurityKeys is how many keys the cap keeps apart; past it, the
	// keys whose window passed with nothing left out go first, and a new
	// key then counts in its type's overflow key.
	maxSecurityKeys = 20000
	// securityFlushEvery is how often the bridge sends the summaries of
	// keys whose window ended.
	securityFlushEvery = 10 * time.Second
)

// securityCap decides which security events are queued.
type securityCap struct {
	mu          sync.Mutex
	windowStart time.Time
	queued      int
	byKey       map[string]*capWindow
}

type capWindow struct {
	start      time.Time
	suppressed int
	// tmpl is the summary of the key: what the key names, no more
	tmpl Security
}

// capAddress is the part of an address the cap keys on: an IPv6 address
// by its /64, every other address as it is.
func capAddress(address string) string {
	ip := net.ParseIP(address)
	if ip == nil || ip.To4() != nil {
		return address
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// capKey is the key of an event in the cap.
func capKey(sec Security) string {
	who := capAddress(sec.Address)
	switch {
	case who != "" && sec.NodeID != "":
		// a node's word about an address never holds back what this server
		// saw of it, nor another node's
		who += "@node:" + sec.NodeID
	case who != "":
	case sec.NodeID != "":
		who = "node:" + sec.NodeID
	default:
		who = "id:" + sec.ClaimedID + sec.DeviceID
	}
	return string(sec.Type) + "|" + sec.Reason + "|" + who
}

// overflowKey is where an event counts when the cap can't keep its key.
func overflowKey(sec Security) string { return string(sec.Type) + "|overflow" }

// summaryOf is the summary template of a key that sec opened: its type and
// reason, its address when the key is that one address, its relay node;
// for the overflow key the type alone.
func summaryOf(sec Security, overflow bool) Security {
	sum := Security{Type: sec.Type, Reason: sec.Reason, summary: true}
	if overflow {
		sum.Reason = ""
		return sum
	}
	if capAddress(sec.Address) == sec.Address {
		sum.Address = sec.Address
	}
	sum.NodeID, sum.ReportedBy = sec.NodeID, sec.ReportedBy
	return sum
}

// note counts an event and reports whether to queue it, with how many of
// its key were left out since the last one queued. An event that stands for
// several (a relay node's report of refused connections) counts as many.
func (c *securityCap) note(sec Security, now time.Time) (ok bool, suppressed int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byKey == nil {
		c.byKey = map[string]*capWindow{}
	}
	if now.Sub(c.windowStart) >= SecurityWindow {
		c.windowStart, c.queued = now, 0
	}
	key := capKey(sec)
	overflow := false
	w := c.byKey[key]
	if w == nil && len(c.byKey) >= maxSecurityKeys {
		for k, old := range c.byKey {
			if old.suppressed == 0 && now.Sub(old.start) >= SecurityWindow {
				delete(c.byKey, k)
			}
		}
		if len(c.byKey) >= maxSecurityKeys {
			key, overflow = overflowKey(sec), true
			w = c.byKey[key]
		}
	}
	if w != nil && now.Sub(w.start) < SecurityWindow {
		w.suppressed += sec.times()
		return false, 0
	}
	if overflow || c.queued >= SecurityBudget {
		if w == nil {
			// counted, so the key's next event or its summary says so
			w = &capWindow{start: now, tmpl: summaryOf(sec, overflow)}
			c.byKey[key] = w
		}
		w.suppressed += sec.times()
		return false, 0
	}
	c.queued++
	if w == nil {
		c.byKey[key] = &capWindow{start: now, tmpl: summaryOf(sec, false)}
		return true, 0
	}
	suppressed = w.suppressed
	w.start, w.suppressed = now, 0
	return true, suppressed
}

// pendingSummary is a summary due for a key, with the count it carries.
type pendingSummary struct {
	key   string
	count int
	sec   Security
}

// due takes the summaries of the keys whose window ended with events left
// out (every key with events left out when all), as many as the window's
// budget has room for, and forgets the keys whose window ended with none.
// The counts stay in the cap until done says their summary is queued;
// left is how many were left out of the summaries due.
func (c *securityCap) due(now time.Time, all bool) (out []pendingSummary, left int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.windowStart) >= SecurityWindow {
		c.windowStart, c.queued = now, 0
	}
	keys := make([]string, 0, len(c.byKey))
	for k := range c.byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		w := c.byKey[k]
		if !all && now.Sub(w.start) < SecurityWindow {
			continue
		}
		if w.suppressed == 0 {
			delete(c.byKey, k)
			continue
		}
		if c.queued >= SecurityBudget {
			left += w.suppressed
			continue
		}
		c.queued++
		out = append(out, pendingSummary{key: k, count: w.suppressed, sec: w.tmpl})
	}
	return out, left
}

// done takes the count of a summary that went into the queue out of the
// cap; events counted after it was taken stay for the next one.
func (c *securityCap) done(p pendingSummary) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.byKey[p.key]
	if w == nil {
		return
	}
	w.suppressed -= p.count
	if w.suppressed <= 0 {
		delete(c.byKey, p.key)
	}
}

// Security is one security event before the cap.
type Security struct {
	// Type is one of the Security* types.
	Type Type
	// Address is where it came from, "" when no address is known (a new
	// device).
	Address string
	// DeviceID is the device it is about when the server knows it is that
	// device; ClaimedID a device ID the request only named.
	DeviceID  string
	ClaimedID string
	// NodeID is the relay node that refused, for a relay_refused of a
	// node; "" for the central relay. ReportedBy is "node" for what a
	// relay node counted itself (its identity is proven, its counts are
	// its own word), "" for what this server saw.
	NodeID     string
	ReportedBy string
	// Reason says more in a word ("ip_blocked", "uuid_mismatch").
	Reason string
	// Count is how many times it happened (refused tokens in the window),
	// 0 when not counted.
	Count int64
	// WaitingS is how long a join request has waited, in seconds.
	WaitingS int64
	// UserID and Username are the account a detection is about.
	UserID   int64
	Username string
	// FromRole and ToRole are the roles of a raised role; Reason is then
	// the permission used.
	FromRole, ToRole string
	// Minutes is the time a sweep's devices were counted in.
	Minutes int64
	// TaskID and Task are the first fleet task; Count its devices.
	TaskID, Task string
	// Seq is where the audit log's chain is broken.
	Seq int64
	// Subject names it for people (a device's name).
	Subject string
	// Key, for a one-shot event, keeps it from being queued twice.
	Key string
	// At is when it happened; zero is now.
	At time.Time

	// summary marks the summary of a key whose events were left out
	summary bool
}

// times is how many occurrences the event stands for.
func (sec Security) times() int {
	return int(max(sec.Count, 1))
}

// EmitSecurity queues a security event and reports whether it went into
// the queue: false when the cap left it out (it counts in the next one) or
// it couldn't be written (the error says why). A nil service does nothing.
func (s *Service) EmitSecurity(ctx context.Context, sec Security) (bool, error) {
	if s == nil || !strings.HasPrefix(string(sec.Type), "security.") {
		return false, nil
	}
	ev, ok := s.securityEvent(sec)
	if !ok {
		return false, nil
	}
	if err := s.emitOnce(ctx, ev); err != nil {
		return false, err
	}
	return true, nil
}

// EmitSecurityIn queues a one-shot security event (a new device, a
// waiting join request, a detection) in the caller's transaction, so the caller's own
// change (marking the item told) and the event go in together; false when
// the event was queued before (its key). Other types are refused: they
// pass the cap, which a rolled-back transaction would leave counting.
func (s *Service) EmitSecurityIn(ctx context.Context, tx *store.Tx, sec Security) (bool, error) {
	if s == nil || !oneShot(sec.Type) {
		return false, nil
	}
	ev, err := s.prepare(ctx, tx, securityEventOf(sec, 0))
	if err != nil {
		return false, err
	}
	queued, err := s.insertEvent(ctx, tx, ev)
	if err == nil {
		s.poke()
	}
	return queued, err
}

// securityEvent is the event of a security event that passes the cap; a
// one-shot event always passes.
func (s *Service) securityEvent(sec Security) (Event, bool) {
	suppressed := 0
	if !oneShot(sec.Type) {
		ok, n := s.secCap.note(sec, s.o.Now())
		if !ok {
			return Event{}, false
		}
		suppressed = n
	}
	return securityEventOf(sec, suppressed), true
}

// securityEventOf is the event of a security event; numbers that aren't
// known are left out.
func securityEventOf(sec Security, suppressed int) Event {
	if Detected(sec.Type) {
		return detectionEventOf(sec)
	}
	data := map[string]any{"from_ip": sec.Address, "reason": sec.Reason, "claimed_id": sec.ClaimedID}
	if sec.Count > 0 {
		data["count"] = sec.Count
	}
	if suppressed > 0 {
		data["suppressed"] = int64(suppressed)
	}
	if sec.Type == SecurityRelayRefused {
		data["node_id"] = sec.NodeID
		data["reported_by"] = "server"
		if sec.ReportedBy == "node" {
			data["reported_by"] = "node"
		}
	}
	if sec.summary {
		data["summary"] = "yes"
	}
	if sec.Type == SecurityJoinRequestWaiting && sec.WaitingS > 0 {
		data["waiting_seconds"] = sec.WaitingS
	}
	ev := Event{Type: sec.Type, OccurredAt: httpx.TimeOf(sec.At), Subject: sec.Subject, Link: AuditLink(), Data: data, Key: sec.Key}
	if sec.DeviceID != "" {
		ev.Device = &Device{ID: sec.DeviceID}
		ev.Link = DeviceLink(sec.DeviceID)
	}
	if ev.Subject == "" {
		ev.Subject = sec.Reason
	}
	return ev
}

// detectionEventOf is the event of a detection: the account it is about
// and what it did.
func detectionEventOf(sec Security) Event {
	data := map[string]any{"reason": sec.Reason}
	if sec.UserID != 0 {
		data["user_id"], data["username"] = sec.UserID, sec.Username
	}
	link := AuditLink()
	switch sec.Type {
	case SecurityRaisedRoleUsed:
		data["from_role"], data["to_role"] = sec.FromRole, sec.ToRole
	case SecuritySessionSweep:
		data["device_count"], data["minutes"] = sec.Count, sec.Minutes
	case SecurityFirstFleetTask:
		data["device_count"], data["task_id"], data["task"] = sec.Count, sec.TaskID, sec.Task
		link = FleetLink()
	case SecurityAuditChainBroken:
		data["seq"] = sec.Seq
	}
	subject := sec.Subject
	if subject == "" {
		subject = sec.Reason
	}
	return Event{Type: sec.Type, OccurredAt: httpx.TimeOf(sec.At), Subject: subject, Link: link, Data: data, Key: sec.Key}
}

// FlushSecurity queues the summaries of the keys whose window ended with
// events left out, within the budget; all takes every key with events left
// out, whatever its window (the bridge's last pass before the instance
// stops), still within the budget, and logs how many it couldn't send.
func (s *Service) FlushSecurity(ctx context.Context, all bool) {
	if s == nil {
		return
	}
	due, left := s.secCap.due(s.o.Now(), all)
	for _, p := range due {
		if _, err := s.emit(ctx, securityEventOf(p.sec, p.count)); err != nil {
			s.logError("Summary of "+string(p.sec.Type)+" not queued:", err)
			continue
		}
		s.secCap.done(p)
	}
	if all && left > 0 {
		s.logError("Security events left out and not summed up at the stop (the budget was used):", strconv.Itoa(left))
	}
}
