package api

// Device verification with the security chip (#1465), slice 1.
//
// Every device already owns one Ed25519 key — the device key — that is its
// identity for every signed answer (RegisterPk, telemetry). The chip key
// does not replace it and the device key is NOT sealed to the chip. Instead
// the chip key vouches for the device key:
//
//   - At the first attestation the device generates a non-exportable P-256
//     key in its security chip and sends a binding: a chip-key signature
//     over (device_id, device_key, chip_pub, nonce). The server stores
//     chip_pub, trusting the first chip on sight.
//   - A binding blob alone proves nothing — a cloned disk carries the same
//     blob. So the server runs a challenge: it hands out a fresh nonce, the
//     chip key signs it (over device_id, device_key, nonce), and the server
//     checks the signature against the stored chip_pub. Only a device that
//     still holds the chip key can answer. The device key goes into both
//     messages, so every proof is bound to the identity, not just the first.
//
// The whole exchange is over the device API, device-token-authenticated and
// signed like the resource rules (console/routes/policies). The device's
// background service, at its start and once a day (and on an administrator's
// "Check now"), POSTs its binding report, GETs a fresh challenge (a signed
// answer), and POSTs the chip's answer.
//
// Replica-safe (several servers behind one address): the open challenge and
// the record live in the database, not in memory. The challenge is taken
// with one delete-and-return statement so it is single-use across replicas;
// the record is changed with a compare-and-swap loop, not an in-process
// lock, so two requests landing on two replicas never overwrite each other.
//
// States surfaced to the console (console/static/files/lang/en.json):
//
//	verified          binding ok and a fresh challenge answered recently. It
//	                  stays so during an administrator's "Check now", with
//	                  checking beside it, until the device answers or was
//	                  online for attestCheckTimeout without an answer
//	stale             was verified, but no fresh challenge in a few days
//	pending           bound, waiting for a challenge answer
//	failed            a cloned device: it has the binding but cannot sign the
//	                  fresh challenge, or the binding signature is wrong
//	chip_changed      a different chip_pub reported (TPM cleared, new board) —
//	                  an administrator accepts the new chip before it verifies.
//	                  The chip it replaces is remembered: when that one reports
//	                  again, there are two computers
//	two_computers     both the known chip and a different one report, in turns
//	                  — a copy and the original: sticky, red, until an admin
//	                  names the real one. The chip not chosen is remembered:
//	                  when it reports again, the device is back in this state
//	reported_no_chip  a device whose chip was known reported none (BIOS toggle
//	                  or a chip-less copy): visible, not red, until an admin
//	                  confirms it
//	none              the device has no security chip — neutral, never a failure
//	revoked           an administrator revoked the device; sticky until lifted
//
// revoked, two_computers and reported_no_chip are sticky: no device report
// or challenge answer clears them, only an administrator does.
//
// On Linux and macOS the chip belongs to the app's root service, which gets
// the device token only for a server with HTTPS. A device there that never
// answered is listed with needs_https while the server has none.

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Attestation states, as the console reads them.
const (
	attestStateNone           = "none"
	attestStatePending        = "pending"
	attestStateVerified       = "verified"
	attestStateStale          = "stale"
	attestStateFailed         = "failed"
	attestStateChipChanged    = "chip_changed"
	attestStateTwoComputers   = "two_computers"
	attestStateReportedNoChip = "reported_no_chip"
	attestStateRevoked        = "revoked"
)

// Binding and challenge message formats. The server (verify) and the client
// (sign) build these byte-for-byte the same way, so a change here is a
// change to src/attestation on the client too. Both carry the device's
// Ed25519 key, so every proof is bound to the identity.
const (
	attestBindingTag   = "nd-attest-bind-v1"
	attestChallengeTag = "nd-attest-chal-v1"
)

const (
	// attestConfigPrefix stores one JSON record per device, and
	// attestPendingPrefix the open challenge. Both are in
	// db.deviceConfigPrefixes, so they follow an ID change and go on a
	// device delete.
	attestConfigPrefix  = "device_attest_rec_"
	attestPendingPrefix = "device_attest_pending_"
	// attestChallengeTTL is how long a handed-out challenge stays valid. It
	// is single-use (taken from the database) and short, so a captured nonce
	// is worthless minutes later.
	attestChallengeTTL = 5 * time.Minute
	// attestStaleAfter is how long a challenge answer keeps a device green.
	attestStaleAfter = 72 * time.Hour
	// attestCheckTimeout is how long an online device may take to answer a
	// "Check now" before its last proof stops counting. The apps ask for one
	// at least every five minutes.
	attestCheckTimeout = 10 * time.Minute
	// attestReportLimit caps an attestation request body.
	attestReportLimit = 16 << 10
	// attestRejectedLimit is how many rejected chips a record remembers, the
	// latest ones.
	attestRejectedLimit = 5
	// attestCASRetries bounds the compare-and-swap loop on a record.
	attestCASRetries = 10
	// p256PointLen is an uncompressed SEC1 P-256 public key: 0x04 || X || Y.
	p256PointLen = 65
	// p256SigLen is a raw ECDSA P-256 signature: r || s, 32 bytes each.
	p256SigLen = 64
)

// attestRecord is the stored record of one device. Sticky flags (Revoked,
// TwoComputers, ReportedNoChip) live beside the base Status so a device
// report or challenge answer cannot clear what only an administrator may.
type attestRecord struct {
	DeviceID        string `json:"device_id"`
	Hostname        string `json:"hostname,omitempty"`
	Status          string `json:"status"` // base: pending, verified, failed, chip_changed
	ChipKind        string `json:"chip_kind,omitempty"`
	ChipPub         string `json:"chip_pub,omitempty"`       // the known/bound chip, base64 SEC1
	KnownSince      string `json:"known_since,omitempty"`    // first bound (trust on first sight)
	OtherChipPub    string `json:"other_chip_pub,omitempty"` // a different chip that reported
	OtherSince      string `json:"other_since,omitempty"`    // when the other chip first reported
	ChipAnswered    string `json:"chip_answered,omitempty"`  // when the known chip last answered a challenge
	ChipAddress     string `json:"chip_address,omitempty"`   // the address it last reported or answered from
	OtherAnswered   string `json:"other_answered,omitempty"` // the same two of the other chip
	OtherAddress    string `json:"other_address,omitempty"`
	LastVerified    string `json:"last_verified,omitempty"` // last successful challenge
	LastCheck       string `json:"last_check,omitempty"`    // last challenge attempt
	Recheck         string `json:"recheck_requested,omitempty"`
	NoChipSince     string `json:"no_chip_since,omitempty"`     // when it reported no chip
	Revoked         bool   `json:"revoked,omitempty"`           // sticky; only an admin lift clears
	TwoComputers    bool   `json:"two_computers,omitempty"`     // sticky; only an admin clears
	ReportedNoChip  bool   `json:"reported_no_chip,omitempty"`  // sticky; only an admin clears
	NewChipAnswered bool   `json:"new_chip_answered,omitempty"` // while chip_changed, the new chip answered
	NewRegistration bool   `json:"new_registration,omitempty"`  // Recheck came from a new registration, not an admin
	Checking        bool   `json:"checking,omitempty"`          // Recheck is a "Check now" on a verified device, whose last proof still counts
	// RejectedChips are the chips an administrator did not choose while two
	// computers answered, and the ones an accepted new chip replaced; the
	// latest attestRejectedLimit, oldest first.
	RejectedChips []attestChip `json:"rejected_chips,omitempty"`
}

// attestChip is one chip that reported as a device.
type attestChip struct {
	Pub      string `json:"pub"` // base64 SEC1
	Since    string `json:"since,omitempty"`
	Answered string `json:"answered,omitempty"`
	Address  string `json:"address,omitempty"`
}

func (rec *attestRecord) knownChip() attestChip {
	return attestChip{Pub: rec.ChipPub, Since: rec.KnownSince, Answered: rec.ChipAnswered, Address: rec.ChipAddress}
}

func (rec *attestRecord) otherChip() attestChip {
	return attestChip{Pub: rec.OtherChipPub, Since: rec.OtherSince, Answered: rec.OtherAnswered, Address: rec.OtherAddress}
}

func (rec *attestRecord) setKnownChip(c attestChip) {
	rec.ChipPub, rec.KnownSince, rec.ChipAnswered, rec.ChipAddress = c.Pub, c.Since, c.Answered, c.Address
}

func (rec *attestRecord) setOtherChip(c attestChip) {
	rec.OtherChipPub, rec.OtherSince, rec.OtherAnswered, rec.OtherAddress = c.Pub, c.Since, c.Answered, c.Address
}

// rejected returns the chip with this key if an administrator rejected it.
func (rec *attestRecord) rejected(pub string) (attestChip, bool) {
	i := slices.IndexFunc(rec.RejectedChips, func(c attestChip) bool { return c.Pub == pub })
	if i < 0 {
		return attestChip{}, false
	}
	return rec.RejectedChips[i], true
}

// reject remembers a chip as rejected and drops the oldest ones over the limit.
func (rec *attestRecord) reject(c attestChip) {
	rec.forgetRejected(c.Pub)
	rec.RejectedChips = append(rec.RejectedChips, c)
	if over := len(rec.RejectedChips) - attestRejectedLimit; over > 0 {
		rec.RejectedChips = slices.Delete(rec.RejectedChips, 0, over)
	}
}

// forgetRejected takes the chip with this key off the rejected ones.
func (rec *attestRecord) forgetRejected(pub string) {
	rec.RejectedChips = slices.DeleteFunc(rec.RejectedChips, func(c attestChip) bool { return c.Pub == pub })
}

// Why an accept is refused.
var (
	errAttestUnchanged  = errors.New("the device's chip has not changed")
	errAttestChooseChip = errors.New("two computers answer as this device: chip_hash must name the chip of the real one")
	errAttestOtherChip  = errors.New("that chip is not one the device reports now")
)

// accept binds the device to the chip with this short hash, one of the two on
// record; the device is pending until that chip answers a fresh challenge.
// The chip left over, a copy's or the one a new mainboard replaced, is
// remembered as rejected.
// The record stays as it is when it returns an error.
func (rec *attestRecord) accept(hash string, now time.Time) error {
	if rec.Status != attestStateChipChanged && !rec.TwoComputers {
		return errAttestUnchanged
	}
	if hash == "" && rec.TwoComputers {
		return errAttestChooseChip
	}
	var chosen, left attestChip
	switch hash {
	case "":
		return errAttestOtherChip
	case attestChipHash(rec.ChipPub):
		chosen, left = rec.knownChip(), rec.otherChip()
	case attestChipHash(rec.OtherChipPub):
		chosen, left = rec.otherChip(), rec.knownChip()
	default:
		return errAttestOtherChip
	}
	rec.forgetRejected(chosen.Pub)
	if left.Pub != "" {
		rec.reject(left)
	}
	rec.setKnownChip(chosen)
	rec.setOtherChip(attestChip{})
	rec.TwoComputers = false
	rec.ReportedNoChip = false
	rec.NoChipSince = ""
	rec.NewChipAnswered = false
	rec.LastVerified = ""
	rec.requireProof(now)
	rec.Status = attestStatePending
	return nil
}

// requireProof asks for a fresh proof, before which no older one counts.
func (rec *attestRecord) requireProof(now time.Time) {
	rec.Recheck = now.Format(time.RFC3339)
	rec.Checking = false
	rec.NewRegistration = false
}

// checkNow asks for a fresh proof on an administrator's "Check now". A
// verified device stays verified meanwhile. A proof that is asked for already
// stays as it is: pressing again neither gives a device more time nor makes
// one verified that has to prove itself first.
func (rec *attestRecord) checkNow(now time.Time) {
	rec.NewRegistration = false
	if rec.Recheck != "" {
		return
	}
	verified := attestDisplayStatus(rec, now, time.Time{}) == attestStateVerified
	rec.requireProof(now)
	rec.Checking = verified
}

// proofAnswered ends the wait for a proof.
func (rec *attestRecord) proofAnswered() {
	rec.Recheck = ""
	rec.Checking = false
	rec.NewRegistration = false
}

// checkUnanswered reports whether a device still showed a sign of life
// attestCheckTimeout after a "Check now" it hasn't answered. seen is the last
// one, so this stays true when the device goes offline afterwards; one that
// went offline before has to prove itself anyway when it registers again.
func (rec *attestRecord) checkUnanswered(seen time.Time) bool {
	since, err := time.Parse(time.RFC3339, rec.Recheck)
	return err != nil || !seen.Before(since.Add(attestCheckTimeout))
}

// attestPending is an open, single-use challenge for a device.
type attestPending struct {
	Nonce  string `json:"nonce"`
	Issued string `json:"issued"`
}

// attestBindingMessage is the message a chip key signs to bind itself to a
// device's Ed25519 identity.
func attestBindingMessage(deviceID string, deviceKey, chipPub []byte, nonce string) []byte {
	return fmt.Appendf(nil, "%s\n%s\n%s\n%s\n%s",
		attestBindingTag,
		deviceID,
		base64.StdEncoding.EncodeToString(deviceKey),
		base64.StdEncoding.EncodeToString(chipPub),
		nonce)
}

// attestChallengeMessage is the message a chip key signs to answer a fresh
// server challenge. It carries the device key, so the answer is bound to the
// identity each time.
func attestChallengeMessage(deviceID string, deviceKey []byte, nonce string) []byte {
	return fmt.Appendf(nil, "%s\n%s\n%s\n%s",
		attestChallengeTag,
		deviceID,
		base64.StdEncoding.EncodeToString(deviceKey),
		nonce)
}

// parseP256PublicKey reads an uncompressed SEC1 P-256 point and rejects one
// that is malformed or off the curve.
func parseP256PublicKey(sec1 []byte) (*ecdsa.PublicKey, error) {
	if len(sec1) != p256PointLen || sec1[0] != 4 {
		return nil, fmt.Errorf("chip public key is not a 65-byte uncompressed P-256 point")
	}
	if _, err := ecdh.P256().NewPublicKey(sec1); err != nil {
		return nil, fmt.Errorf("chip public key is not on the P-256 curve: %w", err)
	}
	return &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(sec1[1:33]),
		Y:     new(big.Int).SetBytes(sec1[33:65]),
	}, nil
}

// verifyP256 checks a raw r||s ECDSA P-256 signature over SHA-256(message).
func verifyP256(pub *ecdsa.PublicKey, message, sig []byte) bool {
	if len(sig) != p256SigLen {
		return false
	}
	digest := sha256.Sum256(message)
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	return ecdsa.Verify(pub, digest[:], r, s)
}

func parseChip(chipPubB64 string) (*ecdsa.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(chipPubB64)
	if err != nil {
		return nil, err
	}
	return parseP256PublicKey(raw)
}

// attestChipHash is the short hash of a chip key the console shows and the
// accept action carries, so an administrator accepts exactly the chip they
// saw. 64 bits, so that nobody can make a key for a copy that shows the same
// hash as the original's. Empty for an empty key.
func attestChipHash(chipPubB64 string) string {
	if chipPubB64 == "" {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(chipPubB64)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:8])
}

// errNoDeviceKey: the device has not registered its Ed25519 key yet.
var errNoDeviceKey = errors.New("device has no registered identity key")

// noDeviceKeyCode says so in an answer. An app that has just joined can prove
// its chip before the signal server has its key, so it tries again soon.
const noDeviceKeyCode = "no_device_key"

// refuseWithoutKey answers for a failed deviceIdentityKey: 400 no_device_key
// for a device without a key, a server error when it can't be read.
func refuseWithoutKey(w http.ResponseWriter, err error) {
	if errors.Is(err, errNoDeviceKey) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "code": noDeviceKeyCode})
		return
	}
	writeInternalError(w, err, "load device")
}

// deviceIdentityKey is the Ed25519 key the device is registered with — the
// same key telemetry checks against (peer.PK / RegisterPk) — or errNoDeviceKey.
func (s *Server) deviceIdentityKey(deviceID string) ([]byte, error) {
	peerInfo, err := s.db.GetPeer(deviceID)
	if err != nil {
		return nil, err
	}
	if peerInfo == nil || len(peerInfo.PK) != 32 {
		return nil, errNoDeviceKey
	}
	key := make([]byte, 32)
	copy(key, peerInfo.PK)
	return key, nil
}

// --- The record, changed replica-safe ---

func (s *Server) loadAttestRecord(deviceID string) (*attestRecord, error) {
	return loadAttestRecord(s.db, deviceID)
}

func loadAttestRecord(database db.Database, deviceID string) (*attestRecord, error) {
	value, err := database.GetConfig(attestConfigPrefix + deviceID)
	if err != nil {
		return nil, err
	}
	rec := &attestRecord{DeviceID: deviceID}
	if value == "" {
		return rec, nil
	}
	if err := json.Unmarshal([]byte(value), rec); err != nil {
		return nil, fmt.Errorf("%w: %w", errAttestCorrupt, err)
	}
	rec.DeviceID = deviceID
	return rec, nil
}

// updateAttestRecord reads the record, lets mutate change it, and writes it
// back only if nobody else changed it meanwhile (compare-and-swap). It
// retries on a clash, so it is safe when two requests of one device land on
// two replicas — no in-process lock needed. mutate may run more than once,
// so it must decide only from the record it is handed.
func (s *Server) updateAttestRecord(deviceID string, mutate func(*attestRecord)) (*attestRecord, error) {
	return updateAttestRecord(s.db, deviceID, mutate)
}

func updateAttestRecord(database db.Database, deviceID string, mutate func(*attestRecord)) (*attestRecord, error) {
	key := attestConfigPrefix + deviceID
	for attempt := 0; attempt < attestCASRetries; attempt++ {
		raw, err := database.GetConfig(key)
		if err != nil {
			return nil, err
		}
		rec := &attestRecord{DeviceID: deviceID}
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), rec); err != nil {
				return nil, fmt.Errorf("%w: %w", errAttestCorrupt, err)
			}
			rec.DeviceID = deviceID
		}
		mutate(rec)
		data, err := json.Marshal(rec)
		if err != nil {
			return nil, err
		}
		if raw == "" {
			ok, err := database.AddConfig(key, string(data))
			if err != nil {
				return nil, err
			}
			if ok {
				return rec, nil
			}
		} else {
			ok, err := database.CompareAndSwapConfig(key, raw, string(data))
			if err != nil {
				return nil, err
			}
			if ok {
				return rec, nil
			}
		}
	}
	return nil, fmt.Errorf("attestation record for %s kept changing under concurrent writes", deviceID)
}

// --- The challenge, kept in the database ---

// issueAttestationChallenge stores a fresh challenge for the device (one
// open at a time) and returns its nonce.
func (s *Server) issueAttestationChallenge(deviceID string) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	nonce := base64.StdEncoding.EncodeToString(buf)
	data, err := json.Marshal(attestPending{Nonce: nonce, Issued: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		return "", err
	}
	if err := s.db.SetConfig(attestPendingPrefix+deviceID, string(data)); err != nil {
		return "", err
	}
	return nonce, nil
}

// takeAttestationChallenge reports whether nonce is this device's live
// challenge and consumes it in one delete-and-return statement, so it is
// single-use even when the GET and the answer hit different replicas. A
// mismatched, expired or already-used nonce returns false and changes
// nothing the caller acts on.
func (s *Server) takeAttestationChallenge(deviceID, nonce string) (bool, error) {
	value, found, err := s.db.TakeConfig(attestPendingPrefix + deviceID)
	if err != nil || !found {
		return false, err
	}
	var p attestPending
	if json.Unmarshal([]byte(value), &p) != nil || p.Nonce != nonce {
		return false, nil
	}
	issued, err := time.Parse(time.RFC3339, p.Issued)
	if err != nil || time.Since(issued) > attestChallengeTTL {
		return false, nil
	}
	return true, nil
}

// --- State the console shows ---

// attestDisplayStatus is the state the console shows, from the stored record
// and how fresh the last challenge is. Sticky flags win over the base
// status; "verified" means a fresh challenge was answered within
// attestStaleAfter, so a green device always proved its chip recently. seen is
// the device's last sign of life; it counts only while rec.Checking
// (attestDisplay reads it).
func attestDisplayStatus(rec *attestRecord, now, seen time.Time) string {
	switch {
	case rec.Revoked:
		return attestStateRevoked
	case rec.TwoComputers:
		return attestStateTwoComputers
	case rec.ReportedNoChip:
		return attestStateReportedNoChip
	case rec.Status == attestStateChipChanged:
		return attestStateChipChanged
	case rec.ChipPub == "":
		if rec.Status == attestStateFailed {
			return attestStateFailed
		}
		return attestStateNone
	case rec.Status == attestStateFailed:
		return attestStateFailed
	case rec.LastVerified == "":
		return attestStatePending
	}
	verifiedAt, err := time.Parse(time.RFC3339, rec.LastVerified)
	if err != nil {
		return attestStatePending
	}
	// A proof that is asked for and not answered yet: the last one counts on
	// only during a "Check now", and not for good.
	if rec.Recheck != "" && (!rec.Checking || rec.checkUnanswered(seen)) {
		return attestStatePending
	}
	if now.Sub(verifiedAt) <= attestStaleAfter {
		return attestStateVerified
	}
	return attestStateStale
}

// attestationStateOf is the record a /peers/{id}/policy answer carries, or
// nil when the device has none. recheck rides here so the device learns of a
// "Check now" on an answer it already fetches, without a challenge of its own.
func (s *Server) attestationStateOf(deviceID string) (map[string]any, error) {
	value, err := s.db.GetConfig(attestConfigPrefix + deviceID)
	if err != nil || value == "" {
		return nil, err
	}
	rec, err := s.loadAttestRecord(deviceID)
	if err != nil {
		return nil, err
	}
	status, err := attestDisplay(s.db, rec)
	if err != nil {
		return nil, err
	}
	state := map[string]any{
		"status":  status,
		"recheck": rec.Recheck != "",
	}
	if rec.ChipKind != "" {
		state["chip_kind"] = rec.ChipKind
	}
	if rec.KnownSince != "" {
		state["known_since"] = rec.KnownSince
	}
	if rec.LastVerified != "" {
		state["last_verified"] = rec.LastVerified
	}
	return state, nil
}

// attestResponse is the record as the console reads it: the display status
// and the chip short-hashes, never the raw chip keys. While two chips are on
// record first_chip_hash names the one seen first.
func attestResponse(rec *attestRecord, now, seen time.Time) map[string]any {
	status := attestDisplayStatus(rec, now, seen)
	out := map[string]any{"device_id": rec.DeviceID, "status": status}
	if rec.Checking && status == attestStateVerified {
		out["checking"] = true
	}
	first := ""
	if rec.ChipPub != "" && rec.OtherChipPub != "" {
		first = rec.ChipPub
		// RFC 3339 in UTC sorts as text
		if rec.OtherSince < rec.KnownSince {
			first = rec.OtherChipPub
		}
	}
	for key, val := range map[string]string{
		"hostname":        rec.Hostname,
		"chip_kind":       rec.ChipKind,
		"chip_hash":       attestChipHash(rec.ChipPub),
		"other_chip_hash": attestChipHash(rec.OtherChipPub),
		"first_chip_hash": attestChipHash(first),
		"known_since":     rec.KnownSince,
		"other_since":     rec.OtherSince,
		"chip_answered":   rec.ChipAnswered,
		"chip_address":    rec.ChipAddress,
		"other_answered":  rec.OtherAnswered,
		"other_address":   rec.OtherAddress,
		"last_verified":   rec.LastVerified,
		"last_check":      rec.LastCheck,
		"no_chip_since":   rec.NoChipSince,
	} {
		if val != "" {
			out[key] = val
		}
	}
	if rec.NewChipAnswered {
		out["new_chip_answered"] = true
	}
	return out
}

// auditAttestChange logs a state change: nothing when the display status is
// unchanged, so a daily re-proof of a steady device writes no entry.
func (s *Server) auditAttestChange(r *http.Request, deviceID, before, after, event string) {
	if before == after || s.auditLog == nil {
		return
	}
	actor, ip := "", ""
	if r != nil {
		actor = actorFromCtx(r)
		ip = s.remoteIP(r)
	}
	s.auditLog.Log(audit.ActionPeerUpdated, ip, deviceID, map[string]string{
		"event": event, "from": before, "to": after, "actor": actor,
	})
}

// attestDisplay is attestDisplayStatus at the current time.
func attestDisplay(database db.Database, rec *attestRecord) (string, error) {
	seen, err := attestSeen(database, rec)
	if err != nil {
		return "", err
	}
	return attestDisplayStatus(rec, time.Now().UTC(), seen), nil
}

// attestSeen is the device's last sign of life on any replica, read only
// while its record's status depends on it.
func attestSeen(database db.Database, rec *attestRecord) (time.Time, error) {
	if !rec.Checking {
		return time.Time{}, nil
	}
	p, err := database.GetPeer(rec.DeviceID)
	if err != nil || p == nil {
		return time.Time{}, err
	}
	return p.LastOnline.Time, nil
}

// --- Device-facing report ---

// handlePostAttestation receives a device's attestation report and binding.
// Route: POST /api/peers/{id}/attestation
//
// Body: {platform_data:{attestation:{chip_kind, chip_pub, ed25519_pub,
// binding_nonce, binding_sig}}}. The attestation block is absent when the
// device has no chip, which it also reports.
func (s *Server) handlePostAttestation(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("id"))
	if deviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "device id required"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, attestReportLimit)
	var body struct {
		PlatformData struct {
			Attestation *struct {
				ChipKind     string `json:"chip_kind"`
				ChipPub      string `json:"chip_pub"`
				Ed25519Pub   string `json:"ed25519_pub"`
				BindingNonce string `json:"binding_nonce"`
				BindingSig   string `json:"binding_sig"`
			} `json:"attestation"`
		} `json:"platform_data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	hostname := ""
	if peerInfo, _ := s.db.GetPeer(deviceID); peerInfo != nil {
		hostname = peerInfo.Hostname
	}
	now := time.Now().UTC()

	// No chip reported.
	if body.PlatformData.Attestation == nil {
		s.applyReport(w, r, deviceID, func(rec *attestRecord) {
			if hostname != "" {
				rec.Hostname = hostname
			}
			if rec.Revoked {
				return
			}
			// Reporting is the device's answer to any outstanding "Check now",
			// so clear it; otherwise a chip-less device re-reports every poll.
			rec.proofAnswered()
			// A device whose chip is known reporting none stays visible until
			// an administrator confirms it (not red): a BIOS toggle or a
			// chip-less copy.
			if rec.ChipPub != "" && !rec.ReportedNoChip {
				rec.ReportedNoChip = true
				rec.NoChipSince = now.Format(time.RFC3339)
			}
		})
		return
	}

	att := body.PlatformData.Attestation
	chipPub, err := base64.StdEncoding.DecodeString(att.ChipPub)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "chip_pub is not base64"})
		return
	}
	chipKey, err := parseP256PublicKey(chipPub)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	bindingSig, err := base64.StdEncoding.DecodeString(att.BindingSig)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "binding_sig is not base64"})
		return
	}
	identity, err := s.deviceIdentityKey(deviceID)
	if err != nil {
		refuseWithoutKey(w, err)
		return
	}
	reportedIdentity, idErr := base64.StdEncoding.DecodeString(att.Ed25519Pub)
	// The binding must name the device's registered identity, the same key
	// telemetry checks against, and the chip must have signed exactly this
	// tuple. Only a wrong/other-key binding is a failed binding.
	bindingOK := idErr == nil && bytes.Equal(reportedIdentity, identity) &&
		verifyP256(chipKey, attestBindingMessage(deviceID, identity, chipPub, att.BindingNonce), bindingSig)
	// One spelling per key: base64 has more than one text for the same bytes
	reported := base64.StdEncoding.EncodeToString(chipPub)
	address := s.remoteIP(r)

	s.applyReport(w, r, deviceID, func(rec *attestRecord) {
		if hostname != "" {
			rec.Hostname = hostname
		}
		if rec.Revoked {
			return
		}
		if !bindingOK {
			rec.Status = attestStateFailed
			rec.LastCheck = now.Format(time.RFC3339)
			return
		}
		rec.ChipKind = att.ChipKind
		switch {
		case rec.ChipPub == "":
			rec.setKnownChip(attestChip{Pub: reported, Since: now.Format(time.RFC3339), Address: address})
			rec.Status = attestStatePending
		case reported == rec.ChipPub:
			rec.ChipAddress = address
			// The known chip reported. If a different chip is also on record,
			// the original and a copy both answer as this device.
			if rec.OtherChipPub != "" {
				rec.TwoComputers = true
			} else if rec.Status == attestStateFailed {
				// Only a new proof ends the failure, not the one from before
				rec.Status = attestStatePending
				rec.LastVerified = ""
			}
		default:
			// A different chip: chip_changed until an administrator accepts
			// it; a later report from the known chip turns this into
			// two_computers (above). A chip an administrator rejected is the
			// second computer again, not a new mainboard.
			if reported != rec.OtherChipPub {
				other, wasRejected := rec.rejected(reported)
				if !wasRejected {
					other = attestChip{Pub: reported, Since: now.Format(time.RFC3339)}
				}
				rec.setOtherChip(other)
				rec.NewChipAnswered = false
				if wasRejected {
					rec.TwoComputers = true
				}
			}
			rec.OtherAddress = address
			if !rec.TwoComputers {
				rec.Status = attestStateChipChanged
			}
		}
	})
}

// applyReport runs the record change replica-safe and answers with the
// resulting status, auditing a change.
func (s *Server) applyReport(w http.ResponseWriter, r *http.Request, deviceID string, mutate func(*attestRecord)) {
	before, err := s.currentStatus(deviceID)
	if err != nil {
		writeInternalError(w, err, "load attestation record")
		return
	}
	rec, err := s.updateAttestRecord(deviceID, mutate)
	if err != nil {
		writeInternalError(w, err, "save attestation record")
		return
	}
	after, err := attestDisplay(s.db, rec)
	if err != nil {
		writeInternalError(w, err, "load device")
		return
	}
	s.auditAttestChange(r, deviceID, before, after, "attestation_report")
	writeJSON(w, http.StatusOK, map[string]any{"device_id": deviceID, "status": after})
}

// currentStatus is the display status of the stored record, "" base when the
// device has none.
func (s *Server) currentStatus(deviceID string) (string, error) {
	rec, err := s.loadAttestRecord(deviceID)
	if err != nil {
		return "", err
	}
	return attestDisplay(s.db, rec)
}

// --- Device API: the challenge exchange ---

// handleGetAttestationChallenge answers GET /api/peers/{id}/attestation/challenge:
// a fresh, single-use nonce for the device's chip to sign, and whether an
// administrator asked for a fresh proof. The console serves it as a signed
// answer.
//
// With ?check=1 it only says whether a fresh proof is wanted: no nonce, and
// the open challenge of a proof under way stays valid. The apps ask this way
// every few minutes, so it writes nothing.
func (s *Server) handleGetAttestationChallenge(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("id"))
	if deviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "device id required"})
		return
	}
	answer := map[string]any{"device_id": deviceID}
	if r.URL.Query().Get("check") != "1" {
		nonce, err := s.issueAttestationChallenge(deviceID)
		if err != nil {
			writeInternalError(w, err, "issue attestation challenge")
			return
		}
		answer["nonce"] = nonce
	}
	rec, err := s.loadAttestRecord(deviceID)
	if err != nil {
		writeInternalError(w, err, "load attestation record")
		return
	}
	answer["recheck"] = rec.Recheck != ""
	writeJSON(w, http.StatusOK, answer)
}

// handlePostAttestationChallenge answers POST /api/peers/{id}/attestation/challenge
// with {nonce, signature}: the device's chip signature over the challenge.
func (s *Server) handlePostAttestationChallenge(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("id"))
	r.Body = http.MaxBytesReader(w, r.Body, attestReportLimit)
	var body struct {
		Nonce     string `json:"nonce"`
		Signature string `json:"signature"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	// An expired, unknown or replayed nonce changes nothing; the app just
	// asks for a new challenge. Taken in one statement, so single-use across
	// replicas.
	fresh, err := s.takeAttestationChallenge(deviceID, body.Nonce)
	if err != nil {
		writeInternalError(w, err, "take attestation challenge")
		return
	}
	if !fresh {
		status, _ := s.currentStatus(deviceID)
		writeJSON(w, http.StatusOK, map[string]any{"device_id": deviceID, "verified": false, "stale_nonce": true, "status": status})
		return
	}

	identity, err := s.deviceIdentityKey(deviceID)
	if err != nil {
		refuseWithoutKey(w, err)
		return
	}
	sig, err := base64.StdEncoding.DecodeString(body.Signature)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "signature is not base64"})
		return
	}
	message := attestChallengeMessage(deviceID, identity, body.Nonce)
	now := time.Now().UTC()

	before, err := s.currentStatus(deviceID)
	if err != nil {
		writeInternalError(w, err, "load attestation record")
		return
	}
	signedBy := func(chipPub string) bool {
		key, err := parseChip(chipPub)
		return err == nil && verifyP256(key, message, sig)
	}
	address := s.remoteIP(r)
	verified, registered := false, false
	rec, err := s.updateAttestRecord(deviceID, func(rec *attestRecord) {
		verified, registered = false, false
		// The answers of a rejected chip don't count: they neither fail the
		// chosen one nor answer for it. Its next report brings the finding
		// back.
		for _, c := range rec.RejectedChips {
			if c.Pub != rec.OtherChipPub && signedBy(c.Pub) {
				return
			}
		}
		rec.LastCheck = now.Format(time.RFC3339)
		// The device answered a live challenge, whatever the outcome; clear any
		// standing "Check now" so it does not keep opening the chip every poll.
		registered = rec.NewRegistration
		rec.proofAnswered()
		if rec.Revoked {
			return
		}
		// While chip_changed the app keeps proving. Nothing it answers
		// verifies the device or fails it, only the administrator's accept
		// ends that state.
		changed := rec.Status == attestStateChipChanged && rec.OtherChipPub != "" && !rec.TwoComputers
		switch {
		case signedBy(rec.ChipPub):
			rec.ChipAnswered, rec.ChipAddress = now.Format(time.RFC3339), address
			if !changed {
				verified = true
				rec.LastVerified = now.Format(time.RFC3339)
				rec.Status = attestStateVerified
			}
		case signedBy(rec.OtherChipPub):
			rec.OtherAnswered, rec.OtherAddress = now.Format(time.RFC3339), address
			rec.NewChipAnswered = changed
		case changed, rec.ChipPub == "":
			// Nothing bound to verify against.
		default:
			// A valid nonce with a wrong signature is a failed proof.
			rec.Status = attestStateFailed
		}
	})
	if err != nil {
		writeInternalError(w, err, "save attestation record")
		return
	}
	after, err := attestDisplay(s.db, rec)
	if err != nil {
		writeInternalError(w, err, "load device")
		return
	}
	// A device that proved itself again after it registered is as it was: no
	// entry for every restart
	if !registered || after != attestStateVerified {
		s.auditAttestChange(r, deviceID, before, after, "attestation_challenge")
	}
	writeJSON(w, http.StatusOK, map[string]any{"device_id": deviceID, "verified": verified && after == attestStateVerified, "status": after})
}

// --- Admin panel ---

// handleListAttestations answers GET /api/attestation?limit=&offset=: the
// attestation records of devices the caller may see, newest binding first.
// chip_required marks a device without a proven chip whose organization
// requires one. While the server has no HTTPS the Linux and macOS devices that
// never answered follow, with needs_https.
func (s *Server) handleListAttestations(w http.ResponseWriter, r *http.Request) {
	visible, err := s.visibleDeviceIDs(r)
	if err != nil {
		writeInternalError(w, err, "device scope")
		return
	}
	configs, err := s.db.ListConfigByPrefix(attestConfigPrefix)
	if err != nil {
		writeInternalError(w, err, "list attestation records")
		return
	}
	required, err := s.chipRequiredOn()
	if err != nil {
		writeInternalError(w, err, "organizations that require a chip")
		return
	}
	now := time.Now().UTC()
	type listed struct {
		knownSince string
		answer     map[string]any
	}
	reported := make(map[string]bool, len(configs))
	peers, err := s.db.ListPeers(false)
	if err != nil {
		writeInternalError(w, err, "list devices")
		return
	}
	seen := lastSeen(peers)
	rows := make([]listed, 0, len(configs))
	for _, c := range configs {
		deviceID := strings.TrimPrefix(c.Key, attestConfigPrefix)
		reported[deviceID] = true
		if visible != nil && !visible[deviceID] {
			continue
		}
		var rec attestRecord
		if err := json.Unmarshal([]byte(c.Value), &rec); err != nil {
			continue
		}
		rec.DeviceID = deviceID
		answer := attestResponse(&rec, now, seen[deviceID])
		if required[deviceID] && lacksChip(answer["status"].(string)) {
			answer["chip_required"] = true
		}
		rows = append(rows, listed{knownSince: rec.KnownSince, answer: answer})
	}
	if s.lacksHTTPS(r) {
		for _, p := range peers {
			if reported[p.ID] || visible != nil && !visible[p.ID] || !provesOverHTTPSOnly(p) {
				continue
			}
			answer := needsHTTPSResponse(p)
			if required[p.ID] {
				answer["chip_required"] = true
			}
			rows = append(rows, listed{answer: answer})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].knownSince > rows[j].knownSince })

	limit, offset := queryLimitOffset(r)
	total := len(rows)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	records := make([]map[string]any, 0, end-offset)
	for _, row := range rows[offset:end] {
		records = append(records, row.answer)
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": records, "total": total})
}

// handleGetAttestation answers GET /api/attestation/{id}: one device's
// record, or {status:"unknown"} when it has none, with needs_https when it
// can't answer because the server has no HTTPS.
func (s *Server) handleGetAttestation(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("id"))
	value, err := s.db.GetConfig(attestConfigPrefix + deviceID)
	if err != nil {
		writeInternalError(w, err, "load attestation record")
		return
	}
	if value == "" {
		if s.lacksHTTPS(r) {
			p, err := s.db.GetPeer(deviceID)
			if err != nil {
				writeInternalError(w, err, "load device")
				return
			}
			if p != nil && provesOverHTTPSOnly(p) {
				writeJSON(w, http.StatusOK, needsHTTPSResponse(p))
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"device_id": deviceID, "status": "unknown"})
		return
	}
	rec, err := s.loadAttestRecord(deviceID)
	if err != nil {
		writeInternalError(w, err, "load attestation record")
		return
	}
	seen, err := attestSeen(s.db, rec)
	if err != nil {
		writeInternalError(w, err, "load device")
		return
	}
	writeJSON(w, http.StatusOK, attestResponse(rec, time.Now().UTC(), seen))
}

// lastSeen is the last sign of life of each device.
func lastSeen(peers []*db.Peer) map[string]time.Time {
	seen := make(map[string]time.Time, len(peers))
	for _, p := range peers {
		seen[p.ID] = p.LastOnline.Time
	}
	return seen
}

// serverHTTPSKey holds what WithServerHTTPS says.
type serverHTTPSKey struct{}

// WithServerHTTPS tells the attestation answers of an in-process call whether
// the apps reach this server over HTTPS, which the console knows.
func WithServerHTTPS(ctx context.Context, on bool) context.Context {
	return context.WithValue(ctx, serverHTTPSKey{}, on)
}

// lacksHTTPS reports whether the caller said that this server has no HTTPS and
// the API port has none of its own.
func (s *Server) lacksHTTPS(r *http.Request) bool {
	on, told := r.Context().Value(serverHTTPSKey{}).(bool)
	return told && !on && !s.cfg.APITLSEnabled()
}

// provesOverHTTPSOnly reports whether the device's app proves its chip only to
// a server with HTTPS: on Linux and macOS. A device without a registered key,
// such as an agent that is no NeoDesk app, proves none.
func provesOverHTTPSOnly(p *db.Peer) bool {
	family := osFamily(p)
	return len(p.PK) == ed25519.PublicKeySize && (family == "linux" || family == "macos")
}

func needsHTTPSResponse(p *db.Peer) map[string]any {
	out := map[string]any{"device_id": p.ID, "status": "unknown", "needs_https": true}
	if p.Hostname != "" {
		out["hostname"] = p.Hostname
	}
	return out
}

// handleSetAttestation answers PUT /api/attestation/{id} with
// {action, chip_hash?}: an administrator's hand action, recorded in the audit
// log on a change. Nobody but the chip can make a device "verified":
//
//	accept  accept the chip whose short hash is chip_hash — re-bind to it and
//	        set pending; it verifies only once that chip answers a fresh
//	        challenge. Valid only while chip_changed or two_computers, and
//	        only for a chip the device actually reported (else 409). The
//	        answers of the other chip no longer count, whether it is the
//	        second computer's or the one a new mainboard replaced; its next
//	        report makes the device two_computers.
//	revoke  block the device; sticky.
//	lift    lift a revoke; the device re-proves before it is green.
//	clear   confirm a "reported without its security chip" finding, clearing
//	        it so the device's normal state shows again.
func (s *Server) handleSetAttestation(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("id"))
	r.Body = http.MaxBytesReader(w, r.Body, attestReportLimit)
	var body struct {
		Action   string `json:"action"`
		ChipHash string `json:"chip_hash"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	now := time.Now().UTC()
	before, err := s.currentStatus(deviceID)
	if err != nil {
		writeInternalError(w, err, "load attestation record")
		return
	}

	switch body.Action {
	case "accept":
		// Refused before the change, which would write a record for a
		// device that has none
		rec, err := s.loadAttestRecord(deviceID)
		if err != nil {
			writeInternalError(w, err, "load attestation record")
			return
		}
		if err := rec.accept(body.ChipHash, now); err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
	case "revoke", "lift", "clear":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action must be accept, revoke, lift or clear"})
		return
	}

	var refused error
	rec, err := s.updateAttestRecord(deviceID, func(rec *attestRecord) {
		refused = nil
		switch body.Action {
		case "revoke":
			rec.Revoked = true
		case "lift":
			rec.Revoked = false
			rec.requireProof(now)
			rec.LastVerified = ""
			rec.Status = attestStatePending
		case "clear":
			rec.ReportedNoChip = false
			rec.NoChipSince = ""
		case "accept":
			// A report may have changed the record since the check above
			refused = rec.accept(body.ChipHash, now)
		}
	})
	if err != nil {
		writeInternalError(w, err, "save attestation record")
		return
	}
	if refused != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": refused.Error()})
		return
	}
	after, err := attestDisplay(s.db, rec)
	if err != nil {
		writeInternalError(w, err, "load device")
		return
	}
	s.auditAttestChange(r, deviceID, before, after, "attestation_"+body.Action)
	writeJSON(w, http.StatusOK, map[string]any{"device_id": deviceID, "status": after})
}

// handleRecheckAttestation answers POST /api/attestation/{id}/recheck: an
// administrator's "Check now". It marks that a fresh proof is wanted; the
// device shows pending and re-proves on its next sync tick. It needs a bound
// chip.
func (s *Server) handleRecheckAttestation(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("id"))
	guard, err := s.loadAttestRecord(deviceID)
	if err != nil {
		writeInternalError(w, err, "load attestation record")
		return
	}
	if guard.ChipPub == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "device has no security chip"})
		return
	}
	now := time.Now().UTC()
	before, err := attestDisplay(s.db, guard)
	if err != nil {
		writeInternalError(w, err, "load device")
		return
	}
	rec, err := s.updateAttestRecord(deviceID, func(rec *attestRecord) { rec.checkNow(now) })
	if err != nil {
		writeInternalError(w, err, "save attestation record")
		return
	}
	after, err := attestDisplay(s.db, rec)
	if err != nil {
		writeInternalError(w, err, "load device")
		return
	}
	s.auditAttestChange(r, deviceID, before, after, "attestation_recheck")
	writeJSON(w, http.StatusOK, map[string]any{"device_id": deviceID, "status": after})
}
