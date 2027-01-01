package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
	"github.com/neodeskapp/neodesk/neodesk-server/policy"
)

// Terminal and file sessions on a managed Mac while nobody is signed in
// (#1283). They follow the rules of a device without a desktop (shell.go)
// and need three things more:
//
//   - every organization of the Mac switched them on
//     (security.allow_shell_signed_out);
//   - the key of the Mac's background service is approved (service_key.go);
//   - that key signs for the session. Only root reads it, and the app is
//     root only at the login window, so the app of a signed-in person can't
//     ask for itself.
//
// The app asks twice. The first question brings a challenge, which this
// server signed and which names the device, the session, its kind, the
// account that opened it and the time. The second one brings the service's
// signature of it. Only then is the session claimed, and each is claimed
// once.

const (
	shellChallengeLabel = "neodesk shell challenge"
	shellProofLabel     = "neodesk shell caller"
	// shellChallengeMaxAge is how long a challenge can be answered
	shellChallengeMaxAge = time.Minute
	// signedOutReportMaxAge is how long the service's word that nobody is
	// signed in counts. It says so every five minutes, and at once when that
	// changes. Seven minutes let one request fail (the service asks again
	// after a minute) without closing the files in between.
	signedOutReportMaxAge = 7 * time.Minute
)

// rootShell is the Mac's own word on its shell, from root's install-time
// file: the account it runs as, "" for none, and whether it takes root from
// the console. An app that opens no such session doesn't send it.
type rootShell struct {
	User string `json:"user"`
	Root bool   `json:"root"`
	// SignedIn says whether anybody has a session at the Mac; nil from a
	// service that doesn't say, which counts as yes. It isn't kept here but
	// as serviceKeyRecord.SignedOutAt
	SignedIn *bool `json:"signed_in,omitempty"`
}

// nobodySignedIn reports whether the Mac is online and its approved service
// said no longer than signedOutReportMaxAge ago that nobody is signed in. It
// only decides what is worth asking the Mac for: the Mac looks itself when a
// session opens, and proves it (answersShellChallenge).
func (s *Server) nobodySignedIn(deviceID string, record serviceKeyRecord) bool {
	if record.Approved == nil || record.Shell == nil || record.SignedOutAt == 0 || s.peers == nil {
		return false
	}
	age := s.now().Sub(time.Unix(record.SignedOutAt, 0))
	return age >= 0 && age <= signedOutReportMaxAge && s.peers.IsOnline(deviceID, config.RegTimeout)
}

// signedOutQuestion is the part of the caller question an app at a Mac's
// login window adds.
type signedOutQuestion struct {
	Kind      string `json:"kind"`
	Challenge string `json:"challenge"`
	Proof     string `json:"proof"`
}

type shellChallenge struct {
	Device  string `json:"device"`
	Session string `json:"session"`
	Kind    string `json:"kind"`
	Account int64  `json:"account"`
	// At is Unix time in milliseconds
	At int64 `json:"at"`
}

// sealShellChallenge is the challenge as the app gets it: its JSON and this
// server's signature, both base64url, with a dot between them.
func (s *Server) sealShellChallenge(c shellChallenge) (string, error) {
	if s.keyPair == nil {
		return "", errors.New("the server has no signing key")
	}
	text, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	signature := ed25519.Sign(s.keyPair.PrivateKey, hybrid.Frame(shellChallengeLabel, text))
	return base64.RawURLEncoding.EncodeToString(text) + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// answersShellChallenge reports whether the question answers a challenge
// this server made for want no longer than shellChallengeMaxAge ago, with a
// signature of the key that is approved for the device's service now.
func (s *Server) answersShellChallenge(q signedOutQuestion, want shellChallenge, secret string, now time.Time) bool {
	textPart, signaturePart, _ := strings.Cut(q.Challenge, ".")
	text, err1 := base64.RawURLEncoding.DecodeString(textPart)
	signature, err2 := base64.RawURLEncoding.DecodeString(signaturePart)
	if err1 != nil || err2 != nil || s.keyPair == nil || !ed25519.Verify(s.keyPair.PublicKey, hybrid.Frame(shellChallengeLabel, text), signature) {
		return false
	}
	var made shellChallenge
	if json.Unmarshal(text, &made) != nil {
		return false
	}
	age := now.Sub(time.UnixMilli(made.At))
	want.At = made.At
	if made != want || age < -shellChallengeMaxAge || age > shellChallengeMaxAge {
		return false
	}
	approved := s.approvedServiceKey(want.Device)
	proof, err := base64.StdEncoding.DecodeString(q.Proof)
	if err != nil || len(approved) != ed25519.PublicKeySize {
		return false
	}
	return ed25519.Verify(approved, shellProofText(q.Challenge, secret), proof)
}

// shellProofText is what the service's key signs: the challenge as it came,
// and the caller's secret, which only the caller and this server know.
func shellProofText(challenge, secret string) []byte {
	hashed := sha256.Sum256([]byte(secret))
	return hybrid.Frame(shellProofLabel, []byte(challenge), hashed[:])
}

// approvedServiceKey is the key approved for the device's background
// service, nil without one.
func (s *Server) approvedServiceKey(deviceID string) ed25519.PublicKey {
	record := s.loadServiceKey(deviceID)
	if record.Approved == nil {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(record.Approved.Key)
	if err != nil {
		return nil
	}
	return raw
}

// noteRootShell keeps what the approved service says about the Mac's shell.
func (s *Server) noteRootShell(deviceID string, said *rootShell) error {
	var signedOutAt int64
	if said != nil {
		if said.SignedIn != nil && !*said.SignedIn {
			signedOutAt = s.now().Unix()
		}
		said = &rootShell{User: shellUserOf(said.User), Root: said.Root}
	}
	serviceKeyMu.Lock()
	defer serviceKeyMu.Unlock()
	record, err := s.loadServiceKeyErr(deviceID)
	if err != nil {
		return err
	}
	if record.Approved == nil {
		return nil
	}
	have, _ := json.Marshal(record.Shell)
	next, _ := json.Marshal(said)
	if bytes.Equal(have, next) && record.SignedOutAt == signedOutAt {
		return nil
	}
	record.Shell, record.SignedOutAt = said, signedOutAt
	return s.storeServiceKey(deviceID, record)
}

// signedOutSwitch is whether the organizations of a device let sessions in
// while nobody is signed in.
type signedOutSwitch struct {
	Allowed bool `json:"allowed"`
	// BlockedBy are the organizations that didn't switch it on while
	// another one did, as far as the asking account may see them
	BlockedBy []blockingOrg `json:"blocked_by"`
	// BlockedElsewhere: one the account may not see is among them
	BlockedElsewhere bool `json:"blocked_elsewhere"`
}

type blockingOrg struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (s *Server) signedOutSwitchFor(r *http.Request, deviceID string) (signedOutSwitch, error) {
	out := signedOutSwitch{BlockedBy: []blockingOrg{}}
	orgIDs, err := s.db.DeviceOrgIDs(deviceID)
	if err != nil {
		return out, err
	}
	var off []string
	for _, id := range orgIDs {
		// One that can't be read counts as off
		policies, err := s.orgPoliciesOf(id)
		if err != nil {
			log.Printf("[shell] policy of organization %s: %v", id, err)
		}
		if err != nil || !policy.SwitchedOn(policies, "security", "allow_shell_signed_out") {
			off = append(off, id)
		}
	}
	out.Allowed = len(orgIDs) > 0 && len(off) == 0
	if len(off) == len(orgIDs) {
		// Nobody wants it: nothing blocks
		return out, nil
	}
	for _, id := range off {
		if !s.canReadDeviceOrg(r, id) {
			out.BlockedElsewhere = true
			continue
		}
		entry := blockingOrg{ID: id, Name: id}
		if org, err := s.db.GetOrganization(id); err == nil && org != nil && org.Name != "" {
			entry.Name = org.Name
		}
		out.BlockedBy = append(out.BlockedBy, entry)
	}
	return out, nil
}
