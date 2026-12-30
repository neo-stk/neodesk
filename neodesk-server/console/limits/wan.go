package limits

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/heartbeatsize"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// The client API port's connection timeouts. The listener's http.Server
// gets them: ReadHeaderTimeout and ReadTimeout from WANRequestTimeout,
// IdleTimeout from WANKeepAliveTimeout (package listen).
const (
	WANRequestTimeout   = 10 * time.Second
	WANKeepAliveTimeout = 5 * time.Second
)

// wanMethods says which methods a path of the client API port takes: "*"
// for any, else the listed ones.
var wanMethods = map[string][]string{
	"/api/login":                         {"POST"},
	"/api/logout":                        {"POST"},
	"/api/currentUser":                   {"GET", "POST"},
	"/api/login-options":                 {"GET"},
	"/api/oidc/auth":                     {"POST"},
	"/api/oidc/auth-query":               {"GET"},
	"/api/oidc/callback":                 {"GET"},
	"/api/auth/oidc/callback":            {"GET"},
	"/api/heartbeat":                     {"POST"},
	"/api/sysinfo":                       {"POST"},
	"/api/sysinfo_ver":                   {"POST"},
	"/api/telemetry/key":                 {"GET"},
	"/api/branding":                      {"GET"},
	"/api/devices/register":              {"POST"},
	"/api/devices/register/status":       {"GET"},
	"/api/devices/deploy":                {"POST"},
	"/api/pairing/redeem":                {"POST"},
	"/api/pairing/config":                {"POST"},
	"/api/peers":                         {"GET"},
	"/api/audit":                         {"GET"},
	"/api/audit/conn":                    {"*"},
	"/api/audit/file":                    {"*"},
	"/api/audit/alarm":                   {"*"},
	"/api/billing/activity":              {"POST"},
	"/api/device-group":                  {"*"},
	"/api/device-group/accessible":       {"GET"},
	"/api/user/group":                    {"GET"},
	"/api/user-groups":                   {"*"},
	"/api/strategies":                    {"*"},
	"/api/strategies/assign":             {"POST"},
	"/api/devices":                       {"GET"},
	"/api/ab":                            {"*"},
	"/api/ab/personal":                   {"*"},
	"/api/ab/tags":                       {"GET"},
	"/api/ab/settings":                   {"POST"},
	"/api/ab/shared/profiles":            {"POST"},
	"/api/ab/peers":                      {"POST"},
	"/api/users":                         {"GET"},
	"/api/software":                      {"GET"},
	"/api/software/client-download-link": {"GET"},
	"/api/health":                        {"GET"},
	"/api/server/pubkey":                 {"GET"},
	"/api/server-key":                    {"GET"},
	"/api/server-key/fingerprint":        {"GET"},
	"/api/group":                         {"*"},
	"/api/group/get":                     {"*"},
	"/api/peers/list":                    {"*"},
	"/api/nd/register-request":           {"POST"},
	"/api/nd/register-status":            {"GET"},
	"/api/device-password/answer":        {"POST"},
	"/api/restart-notice":                {"POST"},
	// The apps' device policy, recording rule, resource rules, the proof of
	// their security chip and Data protection rules, with their device token;
	// the server's API hands them to the console
	"/api/nd/device-policy":          {"GET"},
	"/api/nd/recording-rule":         {"GET"},
	"/api/nd/resource-policy":        {"GET"},
	"/api/nd/resource-policy/report": {"POST"},
	"/api/nd/resource-policy/events": {"POST"},
	"/api/nd/attestation":            {"POST"},
	"/api/nd/attestation-challenge":  {"GET", "POST"},
	"/api/nd/dlp-policies":           {"GET"},
	"/api/nd/dlp-policies/report":    {"POST"},
	"/api/nd/dlp-events":             {"POST"},
	// The recordings the apps make, in parts (wanRecordUpload)
	"/api/record": {"POST"},
}

// Where the files installed Companions and NeoDesk Headless update from are
// (companionupdates).
const (
	companionUpdatePrefix = "/api/companion-update/"
	headlessUpdatePrefix  = "/api/headless-update/"
)

// wanPatterns are the paths with a parameter that take GET only.
var wanPatterns = []*regexp.Regexp{
	regexp.MustCompile(`^/api/peer-key/[a-zA-Z0-9_-]{1,32}$`),
	// the files installed Companions and NeoDesk Headless update from
	// (companionupdates)
	regexp.MustCompile(`^/api/(companion-update/(generic|embedded)|headless-update)/[A-Za-z0-9_-][A-Za-z0-9._-]{0,199}/[A-Za-z0-9_-][A-Za-z0-9._-]{0,199}$`),
}

// PeerPath reports the path of one device by a plain device ID, which takes
// GET only and is answered from the account's /api/peers. "online" is a list
// of the server's API, which this port doesn't have.
func PeerPath(p string) bool {
	return wanPeer.MatchString(p) && p != "/api/peers/online"
}

var wanPeer = regexp.MustCompile(`^/api/peers/[A-Za-z0-9_-]{6,16}$`)

// wanAssignPath is the app's --assign, with up to a dozen names and a note
// the administrator writes.
var wanAssignPath = regexp.MustCompile(`^/api/devices/[A-Za-z0-9_-]{1,36}/assign$`)

const wanAssignBodyLimit = 8192

// wanWritePatterns are the paths with a parameter that take a write, with
// the methods each takes: the app's --assign and RustDesk Pro scripts post
// to a device's assign route with its ID or its GUID, and RustDesk's
// strategies.py turns a strategy on and off with a PUT of its status. The
// routes behind them ask for an admin's sign-in, as on the console's port.
var wanWritePatterns = []struct {
	pattern *regexp.Regexp
	methods []string
}{
	{wanAssignPath, []string{http.MethodPost}},
	{regexp.MustCompile(`(?i)^/api/strategies/[0-9a-f-]{36}$`), []string{http.MethodGet, http.MethodDelete}},
	{regexp.MustCompile(`(?i)^/api/strategies/[0-9a-f-]{36}/status$`), []string{http.MethodPut}},
}

// wanAddressBookPatterns are the paths of the address book API that name
// a book (client_shared_ab.go in package api), with the methods each
// takes. Their bodies are an entry, a tag or a list of either, at most
// wanAddressBookBodyLimit bytes.
var wanAddressBookPatterns = []struct {
	pattern *regexp.Regexp
	method  string
}{
	{regexp.MustCompile(`^/api/ab/tags/[A-Za-z0-9-]{1,64}$`), http.MethodPost},
	{regexp.MustCompile(`^/api/ab/peer/add/[A-Za-z0-9-]{1,64}$`), http.MethodPost},
	{regexp.MustCompile(`^/api/ab/peer/update/[A-Za-z0-9-]{1,64}$`), http.MethodPut},
	{regexp.MustCompile(`^/api/ab/peer/[A-Za-z0-9-]{1,64}$`), http.MethodDelete},
	{regexp.MustCompile(`^/api/ab/tag/add/[A-Za-z0-9-]{1,64}$`), http.MethodPost},
	{regexp.MustCompile(`^/api/ab/tag/rename/[A-Za-z0-9-]{1,64}$`), http.MethodPut},
	{regexp.MustCompile(`^/api/ab/tag/update/[A-Za-z0-9-]{1,64}$`), http.MethodPut},
	{regexp.MustCompile(`^/api/ab/tag/[A-Za-z0-9-]{1,64}$`), http.MethodDelete},
}

const wanAddressBookBodyLimit = 65536

// wanAddressBookPerDevice is the budget of one signed-in app for the
// address book entry API a minute. The apps send one request per entry
// and tag they change (adding 50 computers is 50 requests), so these calls
// count apart from the app's other calls and their 60.
const wanAddressBookPerDevice = 600

// wanAddressBookEntryAPI reports a path of the address book entry API.
func wanAddressBookEntryAPI(p string) bool {
	switch p {
	case "/api/ab/settings", "/api/ab/shared/profiles", "/api/ab/peers":
		return true
	}
	_, book := wanAddressBookPath(p)
	return book
}

// wanAddressBookPath reports a path of wanAddressBookPatterns and the
// method it takes.
func wanAddressBookPath(p string) (string, bool) {
	for _, ab := range wanAddressBookPatterns {
		if ab.pattern.MatchString(p) {
			return ab.method, true
		}
	}
	return "", false
}

// wanBodyLimits are the largest request bodies in bytes, by path. Other
// paths have wanDefaultBodyLimit.
var wanBodyLimits = map[string]int64{
	"/api/login":          4096,
	"/api/heartbeat":      heartbeatsize.Plain, // more with an envelope, see largeBodies
	"/api/oidc/auth":      4096,
	"/api/sysinfo":        8192,
	"/api/sysinfo_ver":    512,
	"/api/pairing/redeem": 4096,
	"/api/pairing/config": 512,
	"/api/ab":             524288,
	"/api/ab/personal":    524288,
	// the names, IDs and addresses the other side sent, and for files a path
	// and the names of ten of them
	"/api/audit/conn":  8192,
	"/api/audit/file":  16384,
	"/api/audit/alarm": 8192,
	// every field at its longest (enrollmentFieldCaps in package api), as
	// JSON writes quotes, and what the apps say about themselves
	"/api/devices/register": 8192,
	"/api/device-group":     2048,
	"/api/user-groups":      2048,
	"/api/strategies":       4096,
	"/api/group":            2048,
	"/api/group/get":        2048,
	"/api/peers/list":       2048,
	// a state and a detail of up to 200 characters per kind of rule
	"/api/nd/resource-policy/report": 4096,
	// up to 50 drives with a label of up to 100 characters each
	"/api/nd/resource-policy/events": 16384,
	// the chip's key, the device's key, a nonce and a signature
	"/api/nd/attestation":           4096,
	"/api/nd/attestation-challenge": 4096,
	// an entry with a reason of up to 200 characters per Data protection rule
	"/api/nd/dlp-policies/report": 16384,
	// one event with its details, an object
	"/api/nd/dlp-events": 16384,
	wanRecordUpload:      wanRecordUploadLimit,
}

const wanDefaultBodyLimit = 1024

// sealedLimit is the limit of a request in an envelope whose content may have
// limit bytes (docs/hybrid-encryption.md, Sizes): in base64 a third more, and
// the two keys and the signature beside it.
func sealedLimit(limit int64) int64 { return (limit*4+2)/3 + 4096 }

// BodyLimit is the most bytes the client API port takes for path without an
// envelope.
func BodyLimit(path string) int64 { return bodyLimit(path) }

// bodyLimit is the limit of a body for path without an envelope.
func bodyLimit(path string) int64 {
	if _, book := wanAddressBookPath(path); book {
		return wanAddressBookBodyLimit
	}
	if limit, ok := wanBodyLimits[path]; ok {
		return limit
	}
	if wanAssignPath.MatchString(path) {
		return wanAssignBodyLimit
	}
	return wanDefaultBodyLimit
}

// SealedBody is the most bytes a request for path may have in an envelope. It
// is the same on every port that takes sealed requests.
func SealedBody(path string) int64 {
	if path == wanRecordUpload {
		return sealedLimit(SealedPiece)
	}
	return sealedLimit(bodyLimit(path))
}

// largeBodies bounds the heartbeats above heartbeatsize.Plain that are in
// memory at once. Whoever sends one proves nothing before it was read whole
// and its signature checked, so an address gets wanLargePerAddress of the
// wanLargeBodies places, and one more is answered 503. The apps send again
// what the server did not take.
type largeBodies struct {
	mu    sync.Mutex
	total int
	by    map[string]int
}

const (
	wanLargeBodies     = 32
	wanLargePerAddress = 8
)

// take takes a place for address; done gives it back.
func (l *largeBodies) take(address string) (done func(), ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= wanLargeBodies || l.by[address] >= wanLargePerAddress {
		return nil, false
	}
	l.total++
	l.by[address]++
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.total--
		if l.by[address]--; l.by[address] == 0 {
			delete(l.by, address)
		}
	}, true
}

// wanRecordUpload is where the apps upload the recordings they make:
// ?type=new, part, tail, remove or unrecorded, a part's bytes as
// application/octet-stream. As on the server's API port, a part may be
// as large as the console takes one (recordings.MaxPiece) and the request
// may take five minutes.
const (
	wanRecordUpload      = "/api/record"
	wanRecordUploadLimit = 16_000_000
	wanRecordUploadTime  = 5 * time.Minute
	// SealedPiece is the most bytes one sealed upload carries: opening it
	// takes several times that in memory. The recording rule tells the apps
	SealedPiece = 4_000_000
)

// recordingBusy is the answer to an upload that has to wait: 429 or 503 with
// Retry-After.
type recordingBusy struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Code    string `json:"code"`
}

const recordingBusyCode = "recording_busy"

// RefuseBusy answers a recording upload there is no room for now.
func RefuseBusy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "5")
	httpx.WriteJSON(w, r, http.StatusServiceUnavailable, recordingBusy{Error: "Too many large requests", Code: recordingBusyCode})
}

// viewerUpload is where the browser viewer uploads the recordings it makes,
// on the console's port only.
var viewerUpload = regexp.MustCompile(`^/api/recordings/([0-9a-f]{8,64})/upload/[0-9]+$`)

// ViewerRecording is the recording r uploads a piece of for the browser
// viewer, "" for any other request.
func ViewerRecording(r *http.Request) string {
	if m := viewerUpload.FindStringSubmatch(httpx.RawPath(r)); m != nil && r.Method == http.MethodPut {
		return m[1]
	}
	return ""
}

// recorder is who a recording upload counts for: the token of the computer
// that records, or the browser viewer's recording. "" is no such upload.
func recorder(r *http.Request) string {
	if id := ViewerRecording(r); id != "" {
		return "recording|" + id
	}
	if IsRecordUpload(r) {
		return wanDeviceKey(r, wanRecordUpload, nil)
	}
	return ""
}

// The recording uploads a minute with the right to them, apart from every
// other request (recordingBudget). The apps send a piece a second at most for
// each screen they record, so a computer's budget is four screens at that
// rate. At 1080p and the best quality it is 23 pieces a minute, and an
// address, a reverse proxy's too, carries 260 such computers. The browser
// viewer sends a piece a second of a terminal and one in three of a screen,
// and has the computer's budget for each recording.
const (
	recordingsPerDevice  = 240
	recordingsPerAddress = 6000
)

// recordingBudget counts the recording uploads with a live device token or the
// right to the browser viewer's recording. They don't count against the other
// limits then: who records would use up what the others behind the address have
// for everything else.
type recordingBudget struct {
	limiters []*Limiter
	// may reports whether an upload has the right to its recording. The
	// limiters count in front of it, so nobody has it looked up at will
	may func(r *http.Request) bool
}

// newRecordingBudget is a budget for the addresses cfg.Key names.
func newRecordingBudget(cfg Config, may func(*http.Request) bool) *recordingBudget {
	cfg.WindowMs = 60 * 1000
	device, address := cfg, cfg
	device.Max, device.Key = recordingsPerDevice, func(r *http.Request) string { return recorder(r) + "|" + cfg.Key(r) }
	address.Max, address.Name = recordingsPerAddress, strings.TrimSuffix(cfg.Name, "Limiter")+"AddressLimiter"
	return &recordingBudget{[]*Limiter{New(device), New(address)}, may}
}

// recordingCounted marks a request a recordingBudget has counted.
type recordingCounted struct{}

// take counts r when it is a recording upload. own says that it has the right
// to its recording, so no other limit counts r. counted is r with a mark then: an
// upload from the client API port passes the console's limits as well, and
// isn't counted twice. When ok is false, take has answered 429.
func (b *recordingBudget) take(w http.ResponseWriter, r *http.Request) (counted *http.Request, own, ok bool) {
	if r.Context().Value(recordingCounted{}) != nil {
		return r, true, true
	}
	if b.may == nil || recorder(r) == "" {
		return r, false, true
	}
	for _, l := range b.limiters {
		if !l.allow(w, r, wanRecordUpload) {
			return r, false, false
		}
	}
	if !b.may(r) {
		return r, false, true
	}
	return r.WithContext(context.WithValue(r.Context(), recordingCounted{}, true)), true, true
}

// IsRecordUpload reports a recording upload of the apps.
func IsRecordUpload(r *http.Request) bool {
	return r.Method == http.MethodPost && httpx.RawPath(r) == wanRecordUpload
}

// Uploads bounds the bytes of recording uploads that are in memory at once:
// an address gets wanUploadsPerAddress of wanUploads, a device
// wanUploadsPerDevice. The ports that take uploads share one. The apps end a
// recording when a part is refused, so a part waits for room before its body
// is read, and is refused only when there was none for Wait.
type Uploads struct {
	// Wait is how long an upload waits for room
	Wait time.Duration

	most, mostPerAddress, mostPerDevice int64

	mu    sync.Mutex
	total int64
	// by is what an address ("address|...") and a device ("device|...") hold
	by map[string]int64
	// freed is closed when an upload gave its room back
	freed chan struct{}
}

const (
	wanUploads           = 8 * wanRecordUploadLimit
	wanUploadsPerAddress = 4 * wanRecordUploadLimit
	// wanUploadsPerDevice is a part that arrives and one that is being
	// stored: the apps send the parts of a session one after the other
	wanUploadsPerDevice = 2 * wanRecordUploadLimit
	// wanUploadWait stays below the 30 seconds the apps wait for an answer
	wanUploadWait = 15 * time.Second
)

// NewUploads is the bound of one server.
func NewUploads() *Uploads {
	return newUploads(wanUploadWait, wanUploads, wanUploadsPerAddress, wanUploadsPerDevice)
}

func newUploads(wait time.Duration, most, perAddress, perDevice int64) *Uploads {
	return &Uploads{Wait: wait, most: most, mostPerAddress: perAddress, mostPerDevice: perDevice, by: map[string]int64{}, freed: make(chan struct{})}
}

// newOpenings is the turns to open a sealed upload that has arrived: four at
// once, three of one address, one of one computer. Each has the piece up to
// four times in memory.
func newOpenings() *Uploads { return newUploads(10*time.Second, 4, 3, 1) }

// Turn waits for the turn to open an upload; done ends it.
func (u *Uploads) Turn(ctx context.Context, address, device string) (done func(), ok bool) {
	return u.take(ctx, bucketKey(address), device, 1)
}

// uploadHeld marks a request whose body has its room already.
type uploadHeld struct{}

// Hold waits for room for r's body, of which at most limit bytes are read,
// from address and device ("" counts for none). held is r with the room
// noted, so that the next handler that asks for the same request takes no
// second one; done gives the room back. Without room ok is false: the body
// was not read and the connection has to close.
func (u *Uploads) Hold(r *http.Request, address, device string, limit int64) (held *http.Request, done func(), ok bool) {
	if r.Context().Value(uploadHeld{}) != nil {
		return r, func() {}, true
	}
	size := r.ContentLength
	if size < 0 || size > limit {
		size = limit
	}
	if address = bucketKey(address); address == "" {
		address = "unknown"
	}
	if done, ok = u.take(r.Context(), address, device, size); !ok {
		return r, nil, false
	}
	return r.WithContext(context.WithValue(r.Context(), uploadHeld{}, true)), done, true
}

// take waits up to Wait for room for size bytes of address and device; done
// gives it back.
func (u *Uploads) take(ctx context.Context, address, device string, size int64) (done func(), ok bool) {
	address, device = "address|"+address, "device|"+device
	perDevice := u.mostPerDevice
	if device == "device|" {
		perDevice = u.most
	}
	timer := time.NewTimer(u.Wait)
	defer timer.Stop()
	for {
		u.mu.Lock()
		if u.total+size <= u.most && u.by[address]+size <= u.mostPerAddress && u.by[device]+size <= perDevice {
			u.total += size
			u.by[address] += size
			u.by[device] += size
			u.mu.Unlock()
			return func() { u.release(address, device, size) }, true
		}
		freed := u.freed
		u.mu.Unlock()
		select {
		case <-freed:
		case <-timer.C:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
}

func (u *Uploads) release(address, device string, size int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.total -= size
	for _, key := range []string{address, device} {
		if u.by[key] -= size; u.by[key] <= 0 {
			delete(u.by, key)
		}
	}
	close(u.freed)
	u.freed = make(chan struct{})
}

// wanSignInPollPath is where the desktop app asks every second whether a
// browser sign-in was allowed.
const wanSignInPollPath = "/api/oidc/auth-query"

// The client API port counts a request per device where it names one, so
// that the computers of an office behind one address don't share one
// budget (#406): a heartbeat or sysinfo call by the device ID in its body,
// a call with a bearer token by that token, in both cases together with
// the address, so that nobody uses up another device's budget by sending
// its ID. Sign-in and enrollment name no device and count per address.
// Device IDs are the caller's word, so every address also has a ceiling
// over all its devices, as on the API port (api heartbeatsPerAddress).
const (
	wanPerDevice      = 60
	wanAddressCeiling = 6000
	// wanCompanionUpdates is an address's budget for the files of
	// Companion updates (manifest, signature, package: three or four a
	// Companion), outside the 60: Companions name no device there, and
	// those of an office behind one address check after start-up at
	// about the same time (#500)
	wanCompanionUpdates = 3000
	wanDeviceIDMaxSize  = 128
)

// wanDeviceBodyPaths are the paths whose JSON body names the device (id,
// else uuid): the heartbeat, sysinfo and the apps' audit posts.
var wanDeviceBodyPaths = map[string]bool{
	"/api/heartbeat": true, "/api/sysinfo": true, "/api/sysinfo_ver": true,
	"/api/audit/conn": true, "/api/audit/file": true, "/api/audit/alarm": true,
}

// wanAddressOnlyPaths are the sign-in and enrollment paths: they count per
// address, also with a bearer token.
var wanAddressOnlyPaths = map[string]bool{
	"/api/login": true, "/api/logout": true, "/api/login-options": true,
	"/api/oidc/auth": true, "/api/oidc/auth-query": true, "/api/oidc/callback": true, "/api/auth/oidc/callback": true,
	"/api/devices/register": true, "/api/devices/register/status": true, "/api/devices/deploy": true,
	"/api/pairing/redeem": true, "/api/pairing/config": true,
	"/api/nd/register-request": true, "/api/nd/register-status": true,
	"/api/device-password/answer": true,
}

var reWANDeviceID = regexp.MustCompile(`^[A-Za-z0-9_+/=-]+$`)

// wanDeviceKey names the device a request counts against, "" for none.
// body is the request's body when it was read whole, else nil.
func wanDeviceKey(r *http.Request, p string, body []byte) string {
	if wanAddressOnlyPaths[p] {
		return ""
	}
	if wanDeviceBodyPaths[p] && body != nil {
		var named struct {
			ID   any `json:"id"`
			UUID any `json:"uuid"`
		}
		if json.Unmarshal(body, &named) == nil {
			id, _ := named.ID.(string)
			uuid, _ := named.UUID.(string)
			if key := wanNamedDevice(id, uuid); key != "" {
				return key
			}
		}
	}
	auth := r.Header.Get("Authorization")
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		if token := strings.TrimSpace(auth[7:]); token != "" {
			sum := sha256.Sum256([]byte(token))
			return "token|" + hex.EncodeToString(sum[:16])
		}
	}
	return ""
}

// wanNamedDevice is the key of a device by the names its body gives.
func wanNamedDevice(id, uuid string) string {
	for _, name := range []string{id, uuid} {
		if name != "" && len(name) <= wanDeviceIDMaxSize && reWANDeviceID.MatchString(name) {
			return "device|" + name
		}
	}
	return ""
}

// wanDevice carries a request's device key to the limiters.
type wanDevice struct{}

// WANOptions configure the client API port's stack.
type WANOptions struct {
	// ClientIP is the client's address (req.ip under TRUST_PROXY).
	ClientIP func(r *http.Request) string
	// Now is the clock of the limiters. nil means time.Now.
	Now func() time.Time
	// Timeout is how long a request may take to be answered. Zero means
	// WANRequestTimeout.
	Timeout time.Duration
	// UploadToken names the device whose live token a recording upload
	// carries, and answers the request when it carries none (ok false). It is
	// asked before the body is read. nil leaves the check to the route.
	UploadToken func(w http.ResponseWriter, r *http.Request) (device string, ok bool)
	// LiveToken reports whether a request carries a live device token, which
	// gives a recording upload a budget of its own (recordingBudget).
	LiveToken func(r *http.Request) bool
	// Uploads is the room for recording uploads, shared with the other ports
	// that take them. nil gives the port its own.
	Uploads *Uploads
	// Log gets one line per request; warn is true for a status of 400 and
	// above. nil writes through the logging package.
	Log func(warn bool, line string)
	// GatewayTimeout answers a request that arrived whole and is not
	// answered in time with 504 {"error":"Gateway Timeout"}, for a port
	// that passes requests on and waits for the answer. Otherwise such a
	// request is closed without an answer.
	GatewayTimeout bool
}

type wanMessage struct {
	Error string `json:"error"`
}

// minute is the window of the client API port's limiters.
const minute = 60 * 1000

// wanAddressKey counts requests per client address.
func wanAddressKey(clientIP func(*http.Request) string) func(*http.Request) string {
	return func(r *http.Request) string {
		if ip := clientIP(r); ip != "" {
			return bucketKey(ip)
		}
		return "unknown"
	}
}

// newCompanionUpdates is the limiter of the update files,
// wanCompanionUpdates a minute per address.
func newCompanionUpdates(clientIP func(*http.Request) string, now func() time.Time, skip func(*http.Request, string) bool) *Limiter {
	return New(Config{Name: "wanCompanionUpdateLimiter", WindowMs: minute, Max: wanCompanionUpdates, Message: wanMessage{"Too many requests"},
		Key: wanAddressKey(clientIP), Now: now, Skip: skip})
}

// CompanionUpdates is the limiter of the update files for a port that
// serves them outside WANStack. It counts every request it sees, so it
// goes in front of the files' handler only.
func CompanionUpdates(clientIP func(*http.Request) string) *Limiter {
	return newCompanionUpdates(clientIP, nil, nil)
}

// WANStack is what every request on the client API port passes, in this
// order:
//
//  1. A timeout (five minutes for a recording upload): a request not
//     answered in time gets 408 while its body is still arriving, and
//     once it has arrived whole is closed without an answer, or gets 504
//     with GatewayTimeout.
//  2. Headers: no caching, no framing, no content types to sniff, and the
//     CORS headers for GET and POST. OPTIONS ends here with 204.
//  3. A log line when the answer is out.
//  4. The path list: 404 for a path that is not on it, 405 for a method
//     the path does not take. Both without a body.
//  5. Limiters per minute: 60 per device for a request that names one
//     (wanDeviceKey) with a ceiling of 6000 per address over all devices,
//     else 60 per address; per address 180 for the sign-in poll (GET
//     /api/oidc/auth-query), 3000 for GET of update files, the
//     Companions' and NeoDesk Headless's together
//     (wanCompanionUpdates, outside the 60), 600 for GET
//     /api/telemetry/key (also outside the 60), 5 for /api/login and
//     /api/logout; 20 for POST under /api/audit/, per device where the
//     post names one, else per address; a recording upload with a live
//     device token (LiveToken) outside all of these, 240 per token and
//     address and 6000 per address (recordingBudget).
//  6. POST needs the media type application/json (any letter case) in
//     its Content-Type, or it gets 415; a recording upload carries bytes.
//  7. A recording upload needs a live device token (UploadToken) and room
//     for its body (Uploads), or it gets 401 or 503 and the connection is
//     closed before the body is read.
//  8. The body limit: 1024 bytes, or the path's own, and for a request in an
//     envelope what its content needs (sealedLimit). A heartbeat with an
//     envelope may have heartbeatsize.Sealed bytes; those above
//     heartbeatsize.Plain are read after the limiters, and a few at once
//     (largeBodies), or the request gets 503. A larger body gets
//     413 and the connection is closed. The body is read here and handed
//     on whole. A body that stops before its end gets 408 when the
//     listener's read deadline passed, 400 otherwise.
func WANStack(opts WANOptions) func(http.Handler) http.Handler {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Timeout <= 0 {
		opts.Timeout = WANRequestTimeout
	}
	if opts.Uploads == nil {
		opts.Uploads = NewUploads()
	}
	if opts.ClientIP == nil {
		opts.ClientIP = httpx.SocketIP
	}
	if opts.Log == nil {
		opts.Log = func(warn bool, line string) {
			if warn {
				line = "WARN: " + line
			}
			logging.Logf("client-api", "%s", line)
		}
	}
	key := wanAddressKey(opts.ClientIP)
	// The desktop app asks for the result of a browser sign-in every
	// second until the person allowed it, next to its own calls; within
	// the 60 of everything else it got 429 after about a minute.
	isSignInPoll := func(r *http.Request) bool { return httpx.RawPath(r) == wanSignInPollPath }
	isCompanionUpdate := func(r *http.Request) bool {
		p := httpx.RawPath(r)
		return r.Method == http.MethodGet && (strings.HasPrefix(p, companionUpdatePrefix) || strings.HasPrefix(p, headlessUpdatePrefix))
	}
	// Without the server's key an app seals nothing, so its fetch doesn't
	// compete with what else goes on behind the address
	isKeyFetch := func(r *http.Request) bool {
		return r.Method == http.MethodGet && httpx.RawPath(r) == telemetryKeyPath
	}
	device := func(r *http.Request) string {
		named, _ := r.Context().Value(wanDevice{}).(string)
		return named
	}
	global := New(Config{Name: "wanGlobalLimiter", WindowMs: minute, Max: 60, Message: wanMessage{"Too many requests"}, Key: key, Now: opts.Now,
		Skip: func(r *http.Request, _ string) bool {
			return isSignInPoll(r) || isCompanionUpdate(r) || isKeyFetch(r) || device(r) != ""
		}})
	keyFetches := New(Config{Name: "wanTelemetryKeyLimiter", WindowMs: minute, Max: TelemetryKeysPerAddress, Message: wanMessage{"Too many requests"}, Key: key, Now: opts.Now,
		Skip: func(r *http.Request, _ string) bool { return !isKeyFetch(r) || device(r) != "" }})
	companionUpdates := newCompanionUpdates(opts.ClientIP, opts.Now,
		func(r *http.Request, _ string) bool { return !isCompanionUpdate(r) || device(r) != "" })
	ceiling := New(Config{Name: "wanAddressCeiling", WindowMs: minute, Max: wanAddressCeiling, Message: wanMessage{"Too many requests"}, Key: key, Now: opts.Now,
		Skip: func(r *http.Request, _ string) bool { return device(r) == "" }})
	isAddressBook := func(r *http.Request) bool { return wanAddressBookEntryAPI(httpx.RawPath(r)) }
	perDevice := New(Config{Name: "wanDeviceLimiter", WindowMs: minute, Max: wanPerDevice, Message: wanMessage{"Too many requests"},
		Key: func(r *http.Request) string { return device(r) + "|" + key(r) }, Now: opts.Now,
		Skip: func(r *http.Request, _ string) bool { return device(r) == "" || isAddressBook(r) }})
	addressBook := New(Config{Name: "wanAddressBookLimiter", WindowMs: minute, Max: wanAddressBookPerDevice, Message: wanMessage{"Too many requests"},
		Key: func(r *http.Request) string { return device(r) + "|" + key(r) }, Now: opts.Now,
		Skip: func(r *http.Request, _ string) bool { return device(r) == "" || !isAddressBook(r) }})
	signInPoll := New(Config{Name: "wanSignInPollLimiter", WindowMs: minute, Max: 180, Message: wanMessage{"Too many requests"}, Key: key, Now: opts.Now,
		Skip: func(r *http.Request, _ string) bool { return !isSignInPoll(r) }})
	audit := New(Config{Name: "wanAuditLimiter", WindowMs: minute, Max: 20, Message: wanMessage{"Audit rate limit exceeded"}, Now: opts.Now,
		Key: func(r *http.Request) string {
			if named := device(r); named != "" {
				return named + "|" + key(r)
			}
			return key(r)
		},
		Skip: func(r *http.Request, _ string) bool {
			return !strings.HasPrefix(httpx.RawPath(r), "/api/audit/") || r.Method != http.MethodPost
		}})
	login := New(Config{Name: "wanLoginLimiter", WindowMs: minute, Max: 5, Message: wanMessage{"Too many requests, please try again later"}, Key: key, Now: opts.Now,
		Skip: func(r *http.Request, _ string) bool {
			p := httpx.RawPath(r)
			return p != "/api/login" && p != "/api/logout"
		}})

	recordings := newRecordingBudget(Config{Name: "wanRecordingLimiter", Message: recordingBusy{Error: "Too many requests", Code: recordingBusyCode}, Key: key, Now: opts.Now}, opts.LiveToken)
	large := &largeBodies{by: map[string]int{}}
	return func(next http.Handler) http.Handler {
		inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := httpx.RawPath(r)
			if status := wanPathStatus(p, r.Method); status != 0 {
				w.WriteHeader(status)
				return
			}
			limit := bodyLimit(p)
			if p != "/api/heartbeat" && r.Header.Get("X-NeoDesk-Envelope") == "1" {
				limit = SealedBody(p)
			}
			// A body that names the device is read before the limiters
			// count; its errors are answered after them, as for any body
			var body []byte
			var err error
			read := false
			if wanDeviceBodyPaths[p] && r.Method == http.MethodPost && isJSON(r.Header.Get("Content-Type")) {
				body, err = io.ReadAll(io.LimitReader(r.Body, limit+1))
				read = true
			}
			var whole []byte
			if read && err == nil && int64(len(body)) <= limit {
				whole = body
			}
			named := wanDeviceKey(r, p, whole)
			sealed := false
			if p == "/api/heartbeat" && read && err == nil && whole == nil {
				var id, uuid string
				if id, uuid, sealed = heartbeatsize.Head(body); sealed {
					named = wanNamedDevice(id, uuid)
				}
			}
			if named != "" {
				r = r.WithContext(context.WithValue(r.Context(), wanDevice{}, named))
			}
			var upload, ok bool
			if r, upload, ok = recordings.take(w, r); !ok {
				return
			}
			for _, l := range []*Limiter{global, companionUpdates, keyFetches, ceiling, perDevice, addressBook, signInPoll, audit, login} {
				if !upload && !l.allow(w, r, p) {
					return
				}
			}
			if r.Method == http.MethodPost && !isJSON(r.Header.Get("Content-Type")) && !IsRecordUpload(r) {
				httpx.WriteJSON(w, r, http.StatusUnsupportedMediaType, wanMessage{"Content-Type must be application/json"})
				return
			}
			if IsRecordUpload(r) {
				// What is refused here has not sent its body yet
				w.Header().Set("Connection", "close")
				device := ""
				if opts.UploadToken != nil {
					var live bool
					if device, live = opts.UploadToken(w, r); !live {
						return
					}
				}
				held, done, ok := opts.Uploads.Hold(r, opts.ClientIP(r), device, limit)
				if !ok {
					RefuseBusy(w, r)
					return
				}
				defer done()
				r = held
				w.Header().Del("Connection")
			}
			if sealed {
				done, ok := large.take(key(r))
				if !ok {
					w.Header().Set("Connection", "close")
					httpx.WriteJSON(w, r, http.StatusServiceUnavailable, wanMessage{"Too many large requests"})
					return
				}
				defer done()
				limit = heartbeatsize.Sealed
				var rest []byte
				rest, err = io.ReadAll(io.LimitReader(r.Body, limit+1-int64(len(body))))
				body = append(body, rest...)
			}
			if !read {
				size := int64(0)
				if IsRecordUpload(r) {
					size = r.ContentLength
				}
				body, err = httpx.ReadHeld(r.Body, size, limit+1)
			}
			if err != nil {
				// The body did not arrive: in time (the listener's read
				// deadline) it is 408, else the connection broke or the
				// framing was wrong and it is 400; the connection closes
				w.Header().Set("Connection", "close")
				status := http.StatusBadRequest
				var timeout interface{ Timeout() bool }
				if errors.As(err, &timeout) && timeout.Timeout() {
					status = http.StatusRequestTimeout
				}
				w.WriteHeader(status)
				return
			}
			if int64(len(body)) > limit {
				w.Header().Set("Connection", "close")
				message := "Request too large"
				if p == "/api/devices/register" {
					message = fmt.Sprintf("This computer's registration is too large, the server takes at most %d bytes", limit)
				}
				httpx.WriteJSON(w, r, http.StatusRequestEntityTooLarge, wanMessage{message})
				return
			}
			if tw, ok := w.(*timeoutWriter); ok {
				tw.arrived()
			}
			r.Body = httpx.Held(body)
			next.ServeHTTP(w, r)
		})
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Del("X-Powered-By")
			h.Set("Cache-Control", "no-store, no-cache, must-revalidate, private")
			h.Set("Pragma", "no-cache")
			h.Set("Expires", "0")
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("X-XSS-Protection", "0")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Permissions-Policy", "accelerometer=(), camera=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), usb=()")
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
			h.Set("Access-Control-Allow-Methods", "GET, POST")
			h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			h.Set("Access-Control-Max-Age", "86400")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}

			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			r = r.WithContext(ctx)
			tw := &timeoutWriter{ResponseWriter: w, header: h.Clone(), gateway: opts.GatewayTimeout}
			start := opts.Now()
			status := 0
			defer func() {
				line := "[API:" + r.Method + "] " + httpx.RawPath(r) + " " + strconv.Itoa(status) + " " +
					strconv.FormatInt(opts.Now().Sub(start).Milliseconds(), 10) + "ms IP:" + wanLogAddress(r)
				opts.Log(status >= 400, line)
			}()

			// The rest runs beside this function, so the timeout can answer
			// and end the request while a handler is stuck.
			done := make(chan struct{})
			panicked := make(chan any, 1)
			go func() {
				defer func() {
					if p := recover(); p != nil {
						panicked <- p
						return
					}
					close(done)
				}()
				inner.ServeHTTP(tw, r)
			}()
			timeout := opts.Timeout
			if IsRecordUpload(r) {
				// The listener's read deadline is its ten seconds; a part
				// of a recording takes longer. A writer that can't move it
				// (a test's) has none.
				timeout = wanRecordUploadTime
				_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(wanRecordUploadTime))
			}
			timer := time.NewTimer(timeout)
			defer timer.Stop()
			select {
			case <-done:
			case p := <-panicked:
				panic(p)
			case <-timer.C:
				switch what, code := tw.timeout(r); what {
				case timedOutAnswered:
					status = code
					return
				case timedOutDropped:
					// The request had arrived whole: the connection ends
					// without an answer
					panic(http.ErrAbortHandler)
				}
				// An answer is on its way out: let it finish
				select {
				case <-done:
				case p := <-panicked:
					panic(p)
				}
			}
			status = tw.finish()
		})
	}
}

// isJSON reports a Content-Type whose media type is application/json, in
// any letter case and with any parameters.
func isJSON(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return (err == nil || errors.Is(err, mime.ErrInvalidMediaParameter)) && mediaType == "application/json"
}

// WANListed reports whether the client API port's path list has path, with
// whatever methods.
func WANListed(path string) bool { return wanPathStatus(path, http.MethodOptions) == 0 }

// wanPathStatus is 0 for a path and method the client API port takes,
// else 404 or 405.
func wanPathStatus(p, method string) int {
	methods, listed := wanMethods[p]
	if !listed {
		if want, book := wanAddressBookPath(p); book {
			if method != want && method != http.MethodOptions {
				return http.StatusMethodNotAllowed
			}
			return 0
		}
		for _, write := range wanWritePatterns {
			if write.pattern.MatchString(p) {
				if !slices.Contains(write.methods, method) && method != http.MethodOptions {
					return http.StatusMethodNotAllowed
				}
				return 0
			}
		}
		if PeerPath(p) || slices.ContainsFunc(wanPatterns, func(pattern *regexp.Regexp) bool { return pattern.MatchString(p) }) {
			if method != http.MethodGet && method != http.MethodOptions {
				return http.StatusMethodNotAllowed
			}
			return 0
		}
		return http.StatusNotFound
	}
	for _, m := range methods {
		if m == "*" || m == method {
			return 0
		}
	}
	if method == http.MethodOptions {
		return 0
	}
	return http.StatusMethodNotAllowed
}

// wanLogAddress is the address in the request log: the first
// X-Forwarded-For entry, else X-Real-IP, else the socket. It is for the
// log only and trusts whatever the client sent.
func wanLogAddress(r *http.Request) string {
	if forwarded := strings.Join(r.Header.Values("X-Forwarded-For"), ", "); forwarded != "" {
		first, _, _ := strings.Cut(forwarded, ",")
		if first = strings.TrimSpace(first); first != "" {
			return first
		}
	}
	if real := r.Header.Get("X-Real-IP"); real != "" {
		return real
	}
	if socket := httpx.SocketIP(r); socket != "" {
		return socket
	}
	return "unknown"
}

// timeoutWriter lets the timeout end a request from its timer while the
// handler is still at work: whoever writes the status first wins, and
// after the timeout the handler's writes go nowhere. The handler sets
// its headers on a map of its own, so the timer never reads a map the
// handler is writing.
type timeoutWriter struct {
	http.ResponseWriter
	header http.Header

	mu       sync.Mutex
	code     int
	timedOut bool
	finished bool
	// whole says the request, body included, has arrived
	whole bool
	// gateway answers a whole request 504 at the timeout
	gateway bool
}

// What the timeout did.
const (
	// timedOutLate: the handler had started its answer
	timedOutLate = iota
	// timedOutAnswered: 408 or 504 went out
	timedOutAnswered
	// timedOutDropped: nothing went out, the connection is to be closed
	timedOutDropped
)

// arrived records that the request has arrived whole.
func (t *timeoutWriter) arrived() {
	t.mu.Lock()
	t.whole = true
	t.mu.Unlock()
}

func (t *timeoutWriter) Header() http.Header { return t.header }

// commit copies the handler's headers to the connection and writes the
// status. The caller holds the lock.
func (t *timeoutWriter) commit(code int) {
	t.code = code
	dst := t.ResponseWriter.Header()
	for name := range dst {
		delete(dst, name)
	}
	for name, values := range t.header {
		dst[name] = values
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *timeoutWriter) WriteHeader(code int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timedOut || t.code != 0 {
		return
	}
	t.commit(code)
}

func (t *timeoutWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timedOut {
		return 0, http.ErrHandlerTimeout
	}
	if t.code == 0 {
		t.commit(http.StatusOK)
	}
	return t.ResponseWriter.Write(p)
}

// timeout ends the request unless the handler has started its answer, and
// says what it did and with which status: a request still arriving gets
// 408, as Node's request timeout answered; one that arrived whole gets 504
// on a port that waits for another server, else nothing, as Node destroyed
// the socket of a complete request that timed out.
func (t *timeoutWriter) timeout(r *http.Request) (int, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished || t.code != 0 {
		return timedOutLate, 0
	}
	t.timedOut = true
	switch {
	case t.whole && t.gateway:
		t.code = http.StatusGatewayTimeout
		httpx.WriteJSON(t.ResponseWriter, r, http.StatusGatewayTimeout, wanMessage{"Gateway Timeout"})
		return timedOutAnswered, t.code
	case t.whole:
		return timedOutDropped, 0
	}
	t.code = http.StatusRequestTimeout
	// The rest of the body is not waited for
	t.ResponseWriter.Header().Set("Connection", "close")
	t.ResponseWriter.WriteHeader(http.StatusRequestTimeout)
	return timedOutAnswered, t.code
}

// finish ends the handler's turn and returns the status that went out. A
// handler that wrote nothing answered 200.
func (t *timeoutWriter) finish() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.code == 0 {
		t.commit(http.StatusOK)
	}
	t.finished = true
	return t.code
}
