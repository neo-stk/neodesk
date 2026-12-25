package ndapi

import (
	"context"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
)

// Who may register (the audit of 2026-11-13, finding C1). A device id the
// console does not know yet is admitted by one of three proofs:
//
//  1. the operator approved a LAN registration request of the id
//     (pending_registrations, status approved) and, when that request
//     carried a key, the registration brings the same key;
//  2. an enrollment token of an agent template (POST /api/nd/enroll), which
//     admits one device: the first one that redeems it;
//  3. in open enrollment mode, an Ed25519 proof of possession of the key it
//     registers (proof.go), unless the id waits for approval or was
//     rejected. The answer is 503 while the mode can't be read.
//
// Without one the registration is refused, unless ND_REGISTER_ALLOW_OPEN
// is true, 1 or yes. A banned or removed device is always refused. A known
// device registers again freely while its key and uuid stay; changing
// either needs a proof made with the key it has. The first key of a device
// the server knows without one (firstKey) needs the device's token, an
// approval of that key or that the device was enrolled with it, and so does
// an enrollment token for a device the server knows. The first uuid of a
// known device is stored only when the request carries the device's token
// or a proof made with its key, and is left out otherwise. While the
// device has no key, its token also changes the uuid.
//
// A device admitted by a template or by the proof of its key gets its
// device token in the answer (authn.IssueDeviceToken), and so does a
// known device that proves its key and brings no device token of its own,
// for example after "Issue a new token" ended its token. That holds for a
// device somebody admitted (letIn), and for every one in open mode. Any other
// is answered like a new one. A device admitted
// by an approval gets its token from the registration's status
// (register-status); an open registration gives none.

// refusal is the answer of a refused registration: {"error": code,
// "message": text}.
type refusal struct {
	status  int
	Error   string `json:"error"`
	Message string `json:"message"`
}

// registered is the answer of a registration.
type registered struct {
	Success           bool       `json:"success"`
	DeviceID          string     `json:"device_id"`
	ServerTime        httpx.Time `json:"server_time"`
	HeartbeatInterval int        `json:"heartbeat_interval_seconds"`
	DeviceToken       string     `json:"device_token,omitempty"`
}

// renamed is the refusal of an id the signal server renamed.
type renamed struct {
	Error   string `json:"error"`
	NewID   string `json:"new_id"`
	Message string `json:"message"`
}

// register answers POST /api/nd/register with the body {device_id, uuid,
// hostname, platform, version, public_key, enrollment_token}: the device
// is written into the console's device table, online, with its info.
func (h *handlers) register(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	body := jsreq.Body(r)
	field := func(name string) any { return jsreq.Prop(body, name) }
	identified := callerOf(r).deviceID

	claimed := ""
	if s, ok := field("device_id").(string); ok {
		claimed = trim(s)
	}
	if claimed != "" && identified != claimed {
		fail(w, r, http.StatusForbidden, "device_id mismatch")
		return
	}
	// identifyDevice always names a device id of the right form, so the
	// two checks of the old route on the id itself (device_id is required,
	// invalid_device_id) never answer
	id := identified
	if claimed != "" {
		id = claimed
	}

	ctx := r.Context()
	uuid, publicKey := orValue(field("uuid"), ""), orValue(field("public_key"), "")
	check, err := checkRename(ctx, h.d.Store, id, uuid, publicKey, ip)
	if err != nil {
		h.serverError(w, r, "Register error:", err, "Registration failed")
		return
	}
	if check.reject && check.newID != "" {
		kit.JSON(w, r, http.StatusConflict, renamed{
			Error: "Device ID has been changed", NewID: check.newID,
			Message: "This device ID was renamed to " + check.newID + ". Please update your configuration.",
		})
		return
	}
	effective := id
	if check.redirectID != "" {
		effective = check.redirectID
	}

	policy, err := h.registerPolicy(r, effective, uuid, publicKey)
	if err != nil {
		h.serverError(w, r, "Register error:", err, "Registration failed")
		return
	}
	if policy.refused != nil {
		kit.JSON(w, r, policy.refused.status, policy.refused)
		return
	}

	info := jsreq.Stringify(goapi.NewObject(
		"hostname", orValue(field("hostname"), ""),
		"os", orValue(field("platform"), ""),
		"version", orValue(field("version"), ""),
		"ip", ip,
	))
	raw := kit.Body(r)
	// Only a key is stored
	key := jsbind.Null
	if _, ok := canonicalKey(publicKey); ok {
		key = jsbind.Of(raw.Get("public_key"))
	}
	newUUID := jsbind.Of(raw.Get("uuid"))
	if policy.leaveUUID {
		newUUID = jsbind.Null
	}
	err = upsertPeer(ctx, h.d.Store, effective, newUUID, key, info, ip)
	if err != nil {
		h.serverError(w, r, "Register error:", err, "Registration failed")
		return
	}
	_ = updateOnlineStatus(ctx, h.d.Store, jsbind.String(effective))
	answer := registered{Success: true, DeviceID: effective, ServerTime: httpx.TimeOf(h.now()), HeartbeatInterval: 15}
	if policy.issue && !callerOf(r).byDeviceToken {
		token, err := h.d.Authn.IssueDeviceToken(ctx, effective, authn.NoteRegistrationToken)
		if err != nil {
			h.serverError(w, r, "Register error:", err, "Registration failed")
			return
		}
		answer.DeviceToken = token
	}
	kit.JSON(w, r, http.StatusOK, answer)
}

// policy is what registerPolicy decides about a registration.
type policy struct {
	// refused is the refusal, nil when the registration may go on
	refused *refusal
	// issue says that the device's proof earns it a device token: a
	// template, or the proof of its key
	issue bool
	// leaveUUID says that the uuid of the request is not stored
	leaveUUID bool
}

func refuse(status int, code, message string) policy {
	return policy{refused: &refusal{status: status, Error: code, Message: message}}
}

// registerPolicy is evaluateRegisterPolicy. uuid and publicKey are the
// request's values (uuid || ”, public_key || ”).
func (h *handlers) registerPolicy(r *http.Request, id string, uuid, publicKey any) (policy, error) {
	ctx := r.Context()
	existing, err := registrationState(ctx, h.d.Store, id)
	if err != nil {
		return policy{}, err
	}
	incomingKey, hasIncoming := canonicalKey(orValue(publicKey, ""))
	byToken := carriesTokenOf(r, id)
	if existing != nil {
		if existing.banned {
			return refuse(http.StatusForbidden, "device_banned", "This device is banned"), nil
		}
		if existing.deleted {
			return refuse(http.StatusForbidden, "device_removed", "This device has been removed"), nil
		}
		storedKey, hasStored := canonicalKey(orValue(existing.pk, ""))
		keyChanged := hasIncoming && hasStored && incomingKey != storedKey
		storedUUID := trim(existing.uuid.ToString())
		incoming, err := textOr(uuid, "")
		if err != nil {
			return policy{}, err
		}
		incoming = trim(incoming)
		// Compared as the rename guard compares them: without dashes and
		// letter case
		sameUUID, err := uuidsEqual(incoming, storedUUID)
		if err != nil {
			return policy{}, err
		}
		uuidChanged := storedUUID != "" && incoming != "" && !sameUUID
		if !hasStored {
			if uuidChanged && !byToken {
				return refuse(http.StatusConflict, "identity_change_not_allowed",
					"Device identity is already registered; an operator must change it"), nil
			}
			if hasIncoming {
				first, err := h.firstKey(r, id, incomingKey)
				if err != nil {
					return policy{}, err
				}
				if !first.proven {
					return refuse(http.StatusForbidden, "identity_proof_required",
						"The first key of a known device requires its device token, an approval of this key, or the key it was enrolled with"), nil
				}
			}
			return policy{leaveUUID: storedUUID == "" && !byToken}, nil
		}
		if keyChanged || uuidChanged {
			if reason := h.verifyProof(r, id, storedKey); reason != "" {
				return refuse(http.StatusForbidden, "identity_proof_required",
					"Changing device identity requires proof of possession ("+reason+")"), nil
			}
			return h.provenPolicy(r, id, storedKey, byToken)
		}
		// A known device that signs the request with its key proves it is
		// that device.
		if hasProofHeaders(r) && h.verifyProof(r, id, storedKey) == "" {
			return h.provenPolicy(r, id, storedKey, byToken)
		}
		return policy{leaveUUID: storedUUID == "" && !byToken}, nil
	}

	notAdmitted := notAdmittedPolicy()
	first, err := h.firstKey(r, id, incomingKey)
	if err != nil {
		return policy{}, err
	}
	if first.known && !first.proven {
		// Without a key the registration changes nothing of the device and
		// gets no token: an approval without a key and the open
		// registration let it through, an enrollment token does not
		if !hasIncoming && (first.approvedWithoutKey || h.allowOpenRegister()) {
			return policy{leaveUUID: true}, nil
		}
		return notAdmitted, nil
	}
	// Whoever knows the device's key can name it, so for a known device an
	// enrollment token counts, and the uuid is stored, only with the
	// device's token or a proof made with the key
	signed := truthyValue(publicKey) && h.verifyProof(r, id, publicKey) == ""
	fromDevice := !first.known || byToken || signed
	admission, err := h.admitted(r, id, publicKey, fromDevice)
	if err != nil {
		return policy{}, err
	}
	byProof := admission == admittedNot && signed
	if byProof && !first.known {
		if byProof, err = h.proofAdmits(ctx, id); err != nil && !h.allowOpenRegister() {
			return h.uncheckedPolicy(id, err), nil
		}
	}
	if admission == admittedNot && !byProof && !h.allowOpenRegister() {
		return notAdmitted, nil
	}
	return policy{issue: admission == admittedByTemplate || byProof, leaveUUID: !fromDevice}, nil
}

func notAdmittedPolicy() policy {
	return refuse(http.StatusForbidden, "enrollment_proof_required",
		"Registration requires operator approval, an enrollment token, or an Ed25519 proof of possession")
}

func (h *handlers) uncheckedPolicy(id string, err error) policy {
	h.log.Error("Registration of "+id+" not checked:", err)
	return refuse(http.StatusServiceUnavailable, "enrollment_unchecked", "The server could not check this device right now")
}

// provenPolicy decides about a known device that proved the key the console
// has of it: it goes on, with a device token, when it brings its token, was
// let in, brings an enrollment token or the mode is open.
func (h *handlers) provenPolicy(r *http.Request, id, key string, byToken bool) (policy, error) {
	ctx := r.Context()
	if byToken {
		return policy{issue: true}, nil
	}
	if in, err := letIn(ctx, h.d.Store, id, key); err != nil || in {
		return policy{issue: in}, err
	}
	if admission, err := h.admitted(r, id, key, true); err != nil || admission == admittedByTemplate {
		return policy{issue: true}, err
	}
	mode, err := h.d.GoAPI.EnrollmentMode(ctx)
	switch {
	case mode == "open":
		return policy{issue: true}, nil
	case h.allowOpenRegister():
		return policy{}, nil
	case err != nil:
		return h.uncheckedPolicy(id, err), nil
	}
	return notAdmittedPolicy(), nil
}

// proofAdmits reports whether the proof of its key admits a new device: in
// open mode, unless the id waits for approval or was rejected. An error says
// that the server could not tell.
func (h *handlers) proofAdmits(ctx context.Context, id string) (bool, error) {
	if mode, err := h.d.GoAPI.EnrollmentMode(ctx); err != nil || mode != "open" {
		return false, err
	}
	held, err := waitsOrRejected(ctx, h.d.Store, id)
	return err == nil && !held, err
}

// carriesTokenOf reports whether the request carries a device token of the
// device.
func carriesTokenOf(r *http.Request, id string) bool {
	c := callerOf(r)
	return c.byDeviceToken && c.deviceID == id
}

// knownDevice is what the server knows of a device the console has no key
// of.
type knownDevice struct {
	// known: besides the console's own row there is an approved
	// registration, a row in the signal server's table or a live device
	// token
	known bool
	// proven: the request carries the device's token, or its key is the one
	// the operator approved or the device was enrolled with
	proven bool
	// approvedWithoutKey: the approved registration carried no key
	approvedWithoutKey bool
}

// firstKey looks at the first key a registration brings for a device the
// console has no key of; key is "" when it brings none. The proof of
// possession of the key itself says nothing about the device.
func (h *handlers) firstKey(r *http.Request, id, key string) (knownDevice, error) {
	ctx := r.Context()
	d := knownDevice{proven: carriesTokenOf(r, id)}
	reg, err := h.regs.ByDeviceID(ctx, id)
	if err != nil {
		return d, err
	}
	if reg != nil && reg.Get("status") == "approved" {
		reviewed, ok := canonicalKey(orValue(reg.Get("public_key"), ""))
		d.known, d.approvedWithoutKey = true, !ok
		d.proven = d.proven || ok && reviewed == key
	}
	onServer, enrolled, err := enrolledKey(ctx, h.d.Store, id)
	if err != nil {
		return d, err
	}
	if onServer {
		has, ok := canonicalKey(enrolled)
		d.known = true
		d.proven = d.proven || ok && has == key
	}
	if !d.known {
		d.known, err = h.d.Authn.HasDeviceToken(ctx, id)
	}
	return d, err
}

// hasProofHeaders reports whether the request carries the three headers
// of a proof of possession.
func hasProofHeaders(r *http.Request) bool {
	timestamp, nonce, signature := proofHeaders(r)
	return timestamp != "" && nonce != "" && signature != ""
}

// How admitted admitted a device id the console does not know.
const (
	admittedNot = iota
	admittedByApproval
	admittedByTemplate
)

// admitted is resolveAdmissionGrant: an approval of the operator for the
// id, with the key the approver reviewed when the request carried one,
// or, with redeem, an enrollment token in the body that is, or now
// becomes, bound to the id. A failed lookup of the approval counts as none.
func (h *handlers) admitted(r *http.Request, id string, publicKey any, redeem bool) (int, error) {
	ctx := r.Context()
	if reg, err := h.regs.ByDeviceID(ctx, id); err == nil && reg != nil && reg.Get("status") == "approved" {
		reviewed, hasReviewed := canonicalKey(orValue(reg.Get("public_key"), ""))
		incoming, hasIncoming := canonicalKey(orValue(publicKey, ""))
		if !hasReviewed || hasIncoming && reviewed == incoming {
			return admittedByApproval, nil
		}
	}

	if !redeem {
		return admittedNot, nil
	}
	raw, err := textOr(jsreq.Prop(jsreq.Body(r), "enrollment_token"), "")
	if err != nil {
		return admittedNot, err
	}
	token := cut(trim(raw), 64)
	if token == "" || !h.redeemToken(r, token, id) {
		return admittedNot, nil
	}
	return admittedByTemplate, nil
}

// redeemToken is findByEnrollmentToken followed by redeemEnrollmentToken:
// the template of the token admits the device it was redeemed for, and a
// template not yet redeemed is redeemed for this one.
func (h *handlers) redeemToken(r *http.Request, token, deviceID string) bool {
	ctx := r.Context()
	clean := trim(token)
	if clean == "" || length(clean) > 64 {
		return false
	}
	if found, _ := enrollmentTemplate(ctx, h.d.Store, clean); !found {
		return false
	}
	// redeemEnrollmentToken checks the device and looks the template up
	// again
	device := trim(deviceID)
	if device == "" {
		return false
	}
	found, bound := enrollmentTemplate(ctx, h.d.Store, clean)
	if !found {
		return false
	}
	if bound.Truthy() {
		if boundTo := trim(bound.ToString()); boundTo != "" {
			return boundTo == device
		}
	}
	return bindTemplate(ctx, h.d.Store, clean, device)
}

// allowOpenRegister is the old escape hatch ND_REGISTER_ALLOW_OPEN, read
// on each registration.
func (h *handlers) allowOpenRegister() bool {
	raw := ""
	if h.d.Config != nil && h.d.Config.Getenv != nil {
		raw = h.d.Config.Getenv("ND_REGISTER_ALLOW_OPEN")
	}
	return envvar.SwitchOr(raw, false)
}

// truthyValue is the truth of a value of the request.
func truthyValue(v any) bool { return goapi.Truthy(v) }
