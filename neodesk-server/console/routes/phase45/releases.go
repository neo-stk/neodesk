package phase45

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionupdates"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
)

type releaseList struct {
	Success  bool                        `json:"success"`
	Releases []companionreleases.Release `json:"releases"`
}

// listReleases answers GET /api/companion-releases: the releases in the
// local cache, highest version first.
func (h *handlers) listReleases(w http.ResponseWriter, r *http.Request) {
	kit.JSON(w, r, http.StatusOK, releaseList{Success: true, Releases: h.releases.ListCached()})
}

type availableList struct {
	Success  bool                          `json:"success"`
	Releases []companionreleases.Available `json:"releases"`
}

// availableReleases answers GET /api/companion-releases/available: the
// releases the configured source offers (GitHub, a folder or an HTTPS
// mirror), newest first, each marked whether it is imported already. A
// source that cannot be reached is 502 with its code.
func (h *handlers) availableReleases(w http.ResponseWriter, r *http.Request) {
	list, err := h.releases.Available(r.Context())
	if err != nil {
		fail(w, r, http.StatusBadGateway, err.Error())
		return
	}
	if list == nil {
		list = []companionreleases.Available{}
	}
	kit.JSON(w, r, http.StatusOK, availableList{Success: true, Releases: list})
}

type importSourceAnswer struct {
	Success bool   `json:"success"`
	Source  string `json:"source"`
	// Path is the folder import's effective absolute path (set by
	// NEODESK_COMPANION_RELEASE_DIR, else the data folder), for an admin to
	// drop releases into.
	Path string `json:"path"`
	// URLSet and URLHost describe an HTTPS mirror without ever returning the
	// raw URL or its query.
	URLSet  bool   `json:"url_set"`
	URLHost string `json:"url_host"`
	// OwnKey is a server that signs with its own key. Its generic Companions
	// still update from the official GitHub releases; this source is only for
	// the server's own-key releases, so the page can say so.
	OwnKey bool `json:"own_key"`
	// RequireApproval and ApprovedTag are the rollout approval state, read from
	// the two settings rows only (no device walk), so the page can show the
	// "waits for approval" line without fetching the full rollout.
	RequireApproval bool   `json:"require_approval"`
	ApprovedTag     string `json:"approved_tag"`
}

// importSource answers GET /api/companion-releases/source: where releases
// are imported from. The raw mirror URL is never returned, only whether one
// is set and its host.
func (h *handlers) importSource(w http.ResponseWriter, r *http.Request) {
	if h.d.Store == nil {
		fail(w, r, http.StatusServiceUnavailable, "The import source is unavailable.")
		return
	}
	src, err := companionreleases.LoadImportSource(r.Context(), h.d.Store)
	if err != nil {
		h.d.WebUI.ServerError(w, r, err, http.StatusInternalServerError)
		return
	}
	answer := importSourceAnswer{Success: true, Source: src.Source,
		Path: h.releases.FolderPath(), URLSet: src.URL != "", URLHost: companionreleases.MirrorURLHost(src.URL),
		OwnKey: h.releases.KeyFromEnvironment()}
	if h.d.CompanionUpdates != nil {
		if requireApproval, approvedTag, err := h.d.CompanionUpdates.ApprovalState(r.Context()); err == nil {
			answer.RequireApproval, answer.ApprovedTag = requireApproval, approvedTag
		}
	}
	kit.JSON(w, r, http.StatusOK, answer)
}

// setImportSource answers PUT /api/companion-releases/source {source, url}:
// it changes where releases are imported from. The mirror URL must be https
// and pass the outgoing-address guard. The folder import's path is set by
// NEODESK_COMPANION_RELEASE_DIR, not here. Requires an admin.
func (h *handlers) setImportSource(w http.ResponseWriter, r *http.Request) {
	if h.d.Store == nil {
		fail(w, r, http.StatusServiceUnavailable, "The import source is unavailable.")
		return
	}
	source, _ := field(r, "source").(string)
	rawURL, _ := field(r, "url").(string)
	switch source {
	case companionreleases.SourceGithub, companionreleases.SourceFolder, companionreleases.SourceHTTPS:
	default:
		fail(w, r, http.StatusBadRequest, "Choose github, folder, or https.")
		return
	}
	if source == companionreleases.SourceHTTPS {
		if err := companionreleases.CheckMirrorURL(rawURL); err != nil {
			fail(w, r, http.StatusBadRequest, err.Error())
			return
		}
	}
	src := companionreleases.ImportSource{Source: source, URL: rawURL}
	if err := companionreleases.SaveImportSource(r.Context(), h.d.Store, src); err != nil {
		h.d.WebUI.ServerError(w, r, err, http.StatusInternalServerError)
		return
	}
	// The audit names who and the new source, never the raw URL.
	_ = h.d.LogAction(r, "settings_update", "Set the NeoDesk Companion import source to "+source)
	h.importSource(w, r)
}

type signingStatus struct {
	Success     bool   `json:"success"`
	Fingerprint string `json:"fingerprint"`
	Source      string `json:"source"`
}

// signingStatus answers GET /api/companion-releases/signing-status: which key
// release manifests must be signed with, and where it comes from.
func (h *handlers) signingStatus(w http.ResponseWriter, r *http.Request) {
	source := "bundled"
	if h.releases.KeyFromEnvironment() {
		source = "environment"
	}
	kit.JSON(w, r, http.StatusOK, signingStatus{Success: true, Fingerprint: h.releases.SigningKeyFingerprint(), Source: source})
}

type syncAnswer struct {
	Success bool   `json:"success"`
	Tag     string `json:"tag"`
	// Running is true: the import downloads the release's files after the
	// answer; GET auto-import says when it ended and what came of it.
	Running bool `json:"running"`
}

// importTimeout is how long a release import may take. It runs on its own
// deadline, not the request's, so a browser or a proxy that gives up on
// the request does not stop it.
const importTimeout = 30 * time.Minute

// syncRelease answers POST /api/companion-releases/sync: it imports the
// newest release from GitHub. What is quick happens before the answer:
// asking GitHub for the newest release and checking its tag. A release the
// cache holds already, or one whose tag is not newer than the cache's, is
// 409 with the error's code and tag; another import that runs (by hand or
// the automatic one) is 409 import_running; an unreachable GitHub is 502.
// Otherwise the answer is 202 with the tag, and the download of the
// release's files, which takes minutes on a slow line, goes on after it:
// a request held open that long is cut off by the server's write deadline
// or a proxy. GET auto-import says importing while it runs and its result
// after (last_result, last_import, last_error). A tag in the body names the
// release to import; one older than a release of the cache, which the
// embedded profiles then go back to, asks for an admin role, as the rollout
// does.
func (h *handlers) syncRelease(w http.ResponseWriter, r *http.Request) {
	tag, _ := field(r, "tag").(string)
	if user := kit.User(r); h.releases.OlderThanCached(tag) && (user == nil || !access.IsAdminRole(user.Role) || !kit.RoleTrusted(r)) {
		fail(w, r, http.StatusForbidden, access.MsgAdminRequired)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), importTimeout)
	// The audit entries and the rebuild come after the answer
	logged := r.WithContext(context.WithoutCancel(r.Context()))
	pending, err := h.releases.Begin(ctx, tag)
	if err != nil {
		go func() {
			defer cancel()
			h.importOfficial(ctx, logged)
		}()
		switch {
		case errors.Is(err, companionreleases.ErrImportRunning):
			kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.companion_import_running", nil), "import_running")
		case errors.Is(err, companionreleases.ErrAlreadyImported) || errors.Is(err, companionreleases.ErrNotNewer):
			fail(w, r, http.StatusConflict, err.Error())
		default:
			fail(w, r, http.StatusBadGateway, err.Error())
		}
		return
	}
	go func() {
		defer cancel()
		imported, err := pending.Finish(ctx)
		h.releases.RecordLook(imported, err)
		if err == nil {
			_ = h.d.LogAction(logged, "generic_agent_release_imported", "Imported NeoDesk Companion release "+imported.Tag)
		}
		// The page reads importing until the result and its entry are in
		pending.Done()
		if err == nil && h.d.CompanionUpdates != nil {
			// Embedded profiles get their builds at the new tag, as after an
			// automatic import
			h.d.CompanionUpdates.Rebuild(ctx, imported.Tag)
		}
		h.importOfficial(ctx, logged)
	}()
	kit.JSON(w, r, http.StatusAccepted, syncAnswer{Success: true, Tag: pending.Tag(), Running: true})
}

// importOfficial takes the newest official release too on a server with a
// release key of its own, which generic Companions update to.
func (h *handlers) importOfficial(ctx context.Context, r *http.Request) {
	if official, err := h.releases.ImportOfficial(ctx, false); err == nil && official != nil {
		_ = h.d.LogAction(r, "generic_agent_release_imported", "Imported official NeoDesk Companion release "+official.Tag+", for the updates of generic Companions")
	}
}

type autoImportAnswer struct {
	Success bool `json:"success"`
	companionreleases.AutoImportState
	// KeepReleases is how many of the newest releases stay, 0 for all.
	KeepReleases int `json:"keep_releases"`
	// IntervalHours is how often the automatic import looks.
	IntervalHours int `json:"interval_hours"`
	// Off is true when NEODESK_COMPANION_AUTO_IMPORT=off keeps the
	// automatic import from running on this server, paused or not.
	Off bool `json:"off"`
	// Importing is true while an import runs, by hand or the automatic
	// one; the last_* members say what the last one found once it ended.
	Importing bool `json:"importing"`
	// Offered is the release installed generic Companions update to: the
	// newest one imported with its signed manifest, an official one on a
	// server with a release key of its own; null for none.
	Offered any `json:"offered"`
	// Versions counts the Companions seen in the last 90 days by kind and
	// version.
	Versions []companionupdates.VersionCount `json:"versions"`
}

func (h *handlers) autoImportAnswer(state companionreleases.AutoImportState) autoImportAnswer {
	answer := autoImportAnswer{Success: true, AutoImportState: state, KeepReleases: state.KeepReleases(),
		IntervalHours: int(companionreleases.AutoImportInterval.Hours()), Versions: []companionupdates.VersionCount{},
		Off: h.autoImportOff(), Importing: h.releases.Importing()}
	if signed, ok := h.releases.Updates().LatestSigned(); ok {
		answer.Offered = signed.Tag
	}
	if h.d.CompanionUpdates != nil {
		answer.Versions = h.d.CompanionUpdates.Versions()
	}
	return answer
}

// autoImportOff is NEODESK_COMPANION_AUTO_IMPORT=off, which keeps the
// console from running the automatic import (console_start).
func (h *handlers) autoImportOff() bool {
	if h.d.Config == nil || h.d.Config.Getenv == nil {
		return false
	}
	return !envvar.SwitchOr(h.d.Config.Getenv("NEODESK_COMPANION_AUTO_IMPORT"), true)
}

// autoImport answers GET /api/companion-releases/auto-import: whether the
// automatic import runs, what it did last, the release Companions update
// to and how many Companions run which version.
func (h *handlers) autoImport(w http.ResponseWriter, r *http.Request) {
	kit.JSON(w, r, http.StatusOK, h.autoImportAnswer(h.releases.AutoImport()))
}

// setAutoImport answers PUT /api/companion-releases/auto-import {paused?,
// keep_releases?}: it pauses or resumes the automatic import, and says how
// many of the newest releases stay (0: all), at least one of the two.
// Importing by hand works either way.
func (h *handlers) setAutoImport(w http.ResponseWriter, r *http.Request) {
	paused, ok := field(r, "paused").(bool)
	number, chosen := field(r, "keep_releases").(float64)
	if !ok && !chosen || !ok && field(r, "paused") != branding.Undefined {
		fail(w, r, http.StatusBadRequest, "paused must be true or false")
		return
	}
	keep := int(number)
	if !chosen && field(r, "keep_releases") != branding.Undefined || float64(keep) != number || keep < 0 || keep > companionreleases.MaxKeepReleases {
		fail(w, r, http.StatusBadRequest, fmt.Sprintf("keep_releases must be a whole number from 1 to %d, or 0 for all", companionreleases.MaxKeepReleases))
		return
	}
	if chosen {
		state, err := h.releases.SetKeepReleases(keep)
		if err != nil {
			h.d.WebUI.ServerError(w, r, err, http.StatusInternalServerError)
			return
		}
		what := "the newest " + strconv.Itoa(keep)
		if keep == companionreleases.KeepAll {
			what = "all"
		}
		_ = h.d.LogAction(r, "settings_update", "Set how many imported NeoDesk Companion releases stay: "+what)
		if !ok {
			kit.JSON(w, r, http.StatusOK, h.autoImportAnswer(state))
			return
		}
	}
	user := kit.UserName(r)
	state, err := h.releases.SetPaused(paused, user)
	if err != nil {
		h.d.WebUI.ServerError(w, r, err, http.StatusInternalServerError)
		return
	}
	if paused {
		_ = h.d.LogAction(r, "companion_auto_import_paused", "Paused the automatic import of NeoDesk Companion releases")
	} else {
		_ = h.d.LogAction(r, "companion_auto_import_resumed", "Resumed the automatic import of NeoDesk Companion releases")
	}
	kit.JSON(w, r, http.StatusOK, h.autoImportAnswer(state))
}

var reDeviceID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{3,128}$`)

type activated struct {
	Success  bool   `json:"success"`
	DeviceID string `json:"device_id"`
}

// activate answers POST /api/companion-pairing/activate {device_id,
// display_name, folder_id}: a generic Companion that waits for approval is
// approved under the name, one that is known already gets the name, and
// the device goes into the folder when one is named. A known device must
// be in the account's device scope and the folder open to it. A failure
// of the API server is answered with its own answer, any other with 502.
func (h *handlers) activate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	deviceID, err1 := textOr(field(r, "device_id"), "")
	displayName, err2 := textOr(field(r, "display_name"), "")
	if err := errors.Join(err1, err2); err != nil {
		// Node threw here outside its try and never answered
		h.d.WebUI.ServerError(w, r, err, http.StatusInternalServerError)
		return
	}
	deviceID = httpx.JSFirst(branding.Trim(deviceID), 128)
	displayName = httpx.JSFirst(branding.Trim(displayName), 120)
	folder := field(r, "folder_id")
	if folder == branding.Undefined {
		folder = nil
	}
	folderID, ok := jsreq.ParseInt(folder)
	if !ok {
		folderID = 0
	}
	if !reDeviceID.MatchString(deviceID) {
		fail(w, r, http.StatusBadRequest, "invalid_device_id")
		return
	}
	pending := h.d.GoAPI.GetEnrollmentPending(ctx)
	waiting := false
	data, _ := pending.Get("data").([]any)
	for _, item := range data {
		if jsreq.StringOr(goapi.Dig(item, "device_id"), "") == deviceID {
			waiting = true
			break
		}
	}
	if !waiting && !h.mayRename(w, r, deviceID) || folderID > 0 && !h.mayMove(w, r, deviceID, folderID) {
		return
	}
	var result *goapi.Object
	if waiting {
		// Handing on an ID another device had is only for an unlimited account,
		// and only on a deliberate confirm, as change-id and the approve route do
		// it (the console decides on the signed-in account, the API is called as
		// the bridge). Without allow_former_id the activate of a former ID comes
		// back former_id: a limited account is told an administrator must approve
		// it, an unlimited one is shown the date and re-activates with the flag.
		allowFormer := branding.Truthy(field(r, "allow_former_id"))
		unlimited := access.UnlimitedFormerID(kit.Access(r).Role)
		result = h.d.GoAPI.ApproveEnrollmentWith(ctx, deviceID, displayName, "standard", "", "", allowFormer && unlimited)
		if code, _ := result.Get("code").(string); code == "former_id" {
			if !unlimited {
				fail(w, r, http.StatusForbidden, kit.T(r, "registrations.former_needs_admin", nil))
				return
			}
			givenUp, _ := result.Get("given_up_at").(string)
			kit.JSON(w, r, http.StatusConflict, goapi.NewObject(
				"success", false, "code", "former_id",
				"given_up_at", givenUp,
				"error", kit.T(r, "devices.id_former", nil)))
			return
		}
	} else {
		result = h.d.GoAPI.UpdatePeer(ctx, deviceID, goapi.NewObject("display_name", displayName, "note", displayName))
	}
	if !goapi.Truthy(result.Get("success")) {
		kit.JSON(w, r, http.StatusBadGateway, result)
		return
	}
	if folderID > 0 {
		if err := h.d.DeviceGroups.AssignDeviceToFolder(ctx, jsbind.String(deviceID), jsbind.Number(folderID)); err != nil {
			fail(w, r, http.StatusBadGateway, jsbind.Message(errors.Unwrap(err)))
			return
		}
	}
	if err := h.d.LogAction(kit.ForDevice(r, deviceID), "generic_agent_activated", "Activated NeoDesk Companion "+deviceID); err != nil {
		fail(w, r, http.StatusBadGateway, jsbind.Message(errors.Unwrap(err)))
		return
	}
	kit.JSON(w, r, http.StatusOK, activated{Success: true, DeviceID: deviceID})
}

// mayRename reports whether the account may change a known device: one
// its device scope lets it see. An id no device has passes; the API
// server refuses it. A refusal is answered here.
func (h *handlers) mayRename(w http.ResponseWriter, r *http.Request, deviceID string) bool {
	allowed, err := h.d.MayReachDevice(r, deviceID)
	if err != nil {
		kit.ServerError(w, r, h.d.Log, "Agent activation scope error:", err)
		return false
	}
	if !allowed {
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "errors.forbidden", nil))
	}
	return allowed
}

// mayMove reports whether the account may put the device into the folder:
// one that is open to it (access.GroupRightsForUser), as the one the device
// is in now. A refusal is answered here.
func (h *handlers) mayMove(w http.ResponseWriter, r *http.Request, deviceID string, folderID float64) bool {
	ctx := r.Context()
	group, err := h.d.Access.DeviceGroupByGUID(ctx, access.FolderGroupGUID(int64(folderID)))
	var rights access.GroupRights
	if err == nil {
		rights, err = h.d.Access.GroupRightsForUser(ctx, devicegroups.ScopeUser(kit.User(r)), group)
	}
	may := rights.Change
	if err == nil && may {
		may, err = h.d.DeviceGroups.MayTakeFromFolder(ctx, kit.User(r), deviceID)
	}
	if err != nil {
		kit.ServerError(w, r, h.d.Log, "Agent activation scope error:", err)
		return false
	}
	if !may {
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "errors.no_permission", nil))
	}
	return may
}

// download answers GET /downloads/companion/{tag}/{name}, and the same
// under /downloads/generic-agent/, with a file of a cached release, as an
// attachment. Anyone may load it.
func (h *handlers) download(w http.ResponseWriter, r *http.Request) {
	file := h.releases.ResolveAsset(r.PathValue("tag"), r.PathValue("name"))
	if file == "" {
		httpx.WriteBody(w, r, http.StatusNotFound, "text/html; charset=utf-8", []byte("Agent release asset not found"))
		return
	}
	failed := func(w http.ResponseWriter, r *http.Request, status int, err error) {
		h.d.WebUI.ServerError(w, r, err, status)
	}
	files := httpx.NewStatic(filepath.Dir(file), httpx.StaticOptions{
		NoFallthrough: true, NoIndex: true, NoRedirect: true, OnError: failed,
	})
	w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(file)+`"`)
	files.ServeName(w, r, filepath.Base(file), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failed(w, r, http.StatusNotFound, errors.New("Not Found"))
	}))
}

type installerList struct {
	Success    bool  `json:"success"`
	Release    any   `json:"release"`
	Reason     any   `json:"reason"`
	Installers []any `json:"installers"`
}

// installers answers GET /api/portal/installers, for the public portal:
// the files of the newest cached release with their addresses on this
// server. An empty list says why: no release was ever imported (no
// cache folder), or the cache holds no usable release. It counts against
// the file limit (fileAccessLimiter), as the downloads do.
func (h *handlers) installers(w http.ResponseWriter, r *http.Request) {
	base := kit.Origin(r)
	cached := h.releases.ListCached()
	missing := !h.releases.CacheExists()
	answer := installerList{Success: true, Installers: []any{}}
	if len(cached) == 0 {
		answer.Reason = "release_cache_incomplete"
		if missing {
			answer.Reason = "no_release_imported"
		}
		kit.JSON(w, r, http.StatusOK, answer)
		return
	}
	latest := cached[0]
	// An import has checked its manifest; what a folder filled by hand has
	// beside that is no installer
	assets, _ := goapi.Dig(latest.Manifest, "assets").([]any)
	for _, asset := range assets {
		object, isObject := asset.(*goapi.Object)
		if !isObject {
			continue
		}
		item := goapi.NewObject()
		for _, key := range []string{"platform", "arch"} {
			if object.Has(key) {
				item.Set(key, object.Get(key))
			}
		}
		item.Set("url", base+DownloadPrefix+goapi.EncodeURIComponent(latest.Tag)+"/"+goapi.EncodeURIComponent(jsreq.String(object.Get("name"))))
		format := goapi.Dig(asset, "format")
		if !goapi.Truthy(format) {
			format = "portable"
		}
		item.Set("format", format)
		item.Set("release", latest.Tag)
		answer.Installers = append(answer.Installers, item)
	}
	answer.Release = latest.Tag
	if latest.Tag == "" {
		answer.Release = nil
	}
	kit.JSON(w, r, http.StatusOK, answer)
}
