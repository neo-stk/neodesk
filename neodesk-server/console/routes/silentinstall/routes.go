// Package silentinstall holds the routes of Manage › Install › Silent
// install: what an admin needs to install NeoDesk Companion on a computer
// without anyone clicking through it, for this server.
//
//   - GET /api/panel/companion/setup: the values of the silent install
//     (ID server, key, API address) and the MSI of the newest imported
//     NeoDesk Companion release, if there is one.
//   - POST /api/panel/companion/installer {token, group?, arch?}: a zip of
//     that MSI as neodesk-companion.msi and an install.cmd that runs
//     msiexec with the MSI properties SERVER, KEY, API, TOKEN and GROUP.
//
// The MSI is the release's own, unchanged: the console can't write the
// signed custom.txt into the template MSI's cabinet (no MSI or cabinet
// writer, and the package would lose its signature), so the server
// settings travel as MSI properties. The property contract is in
// lead/receiver-app/MSI-CONTRACT.md and the PR that added this package.
// Both routes need enrollment.manage, as the device tokens do.
package silentinstall

import (
	"archive/zip"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/placement"
	"github.com/neodeskapp/neodesk/neodesk-server/console/safepath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
)

// MSIName is the name the MSI has in the zip and in the command.
const MSIName = "neodesk-companion.msi"

// Archs are the processors an MSI is offered for, as the release names
// them, the first the default.
var Archs = []string{"x86_64", "aarch64"}

type handlers struct {
	d        *kit.Deps
	releases *companionreleases.Service
	log      *kit.Logger
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	getenv := d.Config.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	h := &handlers{
		d:        d,
		releases: companionreleases.New(companionreleases.OptionsFrom(d.Config.DataDir, getenv)),
		log:      d.Log.Child("SilentInstall"),
	}
	manage := d.RequirePermission("enrollment.manage")
	d.Router.Get("/api/panel/companion/setup", h.setup, d.RequireAuth, manage)
	d.Router.Post("/api/panel/companion/installer", h.installer, d.RequireAuth, manage)
}

// Server is how the installed app reaches this server: the MSI
// properties SERVER, KEY and API.
type Server struct {
	IDServer  string `json:"id_server"`
	Key       string `json:"key"`
	APIServer string `json:"api_server"`
}

func (h *handlers) serverOf(r *http.Request) Server {
	if h.d.ServerInfo == nil {
		return Server{}
	}
	ep := h.d.ServerInfo.ResolveRustDeskEndpoints(serverinfo.RequestHostOf(r), "")
	return Server{IDServer: ep.Host, Key: string(h.d.ServerInfo.ResolvePublicKey(r.Context())), APIServer: ep.API}
}

// Package is an MSI of the release.
type Package struct {
	Arch        string `json:"arch"`
	Name        string `json:"name"`
	Size        int64  `json:"size_bytes"`
	DownloadURL string `json:"download_url"`
}

// Release is the release the MSI comes from.
type Release struct {
	Tag      string    `json:"tag"`
	Packages []Package `json:"packages"`
}

type setupAnswer struct {
	Success bool     `json:"success"`
	Server  Server   `json:"server"`
	Release *Release `json:"release"`
}

// msiOf returns the newest cached release with its Windows MSIs, nil when
// none is imported or it has no MSI.
func (h *handlers) msiOf() *Release {
	cached := h.releases.ListCached()
	if len(cached) == 0 {
		return nil
	}
	latest := cached[0]
	assets, _ := goapi.Dig(latest.Manifest, "assets").([]any)
	out := &Release{Tag: latest.Tag, Packages: []Package{}}
	for _, arch := range Archs {
		for _, asset := range assets {
			if jsreq.String(goapi.Dig(asset, "platform")) != "windows" || jsreq.String(goapi.Dig(asset, "format")) != "msi" ||
				jsreq.String(goapi.Dig(asset, "arch")) != arch {
				continue
			}
			name := jsreq.String(goapi.Dig(asset, "name"))
			path := h.releases.ResolveAsset(latest.Tag, name)
			if path == "" {
				continue
			}
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			out.Packages = append(out.Packages, Package{
				Arch:        arch,
				Name:        name,
				Size:        info.Size(),
				DownloadURL: "/downloads/companion/" + url.PathEscape(latest.Tag) + "/" + url.PathEscape(name),
			})
			break
		}
	}
	if len(out.Packages) == 0 {
		return nil
	}
	return out
}

// setup answers GET /api/panel/companion/setup.
func (h *handlers) setup(w http.ResponseWriter, r *http.Request) {
	kit.JSON(w, r, http.StatusOK, setupAnswer{Success: true, Server: h.serverOf(r), Release: h.msiOf()})
}

// refusal is {success:false, error, code}: error in the request's
// language (silent_install.errors.<code>), the code itself without one.
type refusal struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Code    string `json:"code"`
}

func fail(w http.ResponseWriter, r *http.Request, status int, code string) {
	key := "silent_install.errors." + code
	text := kit.T(r, key, nil)
	if text == "" || text == key {
		text = code
	}
	kit.JSON(w, r, status, refusal{Error: text, Code: code})
}

// tokenPattern is what an enrollment token looks like: the console makes
// 32 hex digits; older and scripted ones may use base64url.
var tokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

// errTokenUnknown, errTokenUsed, errTokenFull: a token no computer can
// join with. errTokenFull is a rollout token (A278) all of whose computers
// joined.
var (
	errTokenUnknown = errors.New("token_unknown")
	errTokenUsed    = errors.New("token_used")
	errTokenFull    = errors.New("token_full")
)

// tokenPast is 1 for a token whose expiry has passed, in each dialect: the
// signal server writes RFC 3339 text on SQLite and timestamptz on
// PostgreSQL.
var tokenPast = [2]string{
	`CASE WHEN expires_at IS NOT NULL AND datetime(expires_at) <= datetime('now') THEN 1 ELSE 0 END`,
	`CASE WHEN expires_at IS NOT NULL AND expires_at <= NOW() THEN 1 ELSE 0 END`,
}

// checkToken reports whether a new computer can join with the token: it
// exists, is not revoked or expired, and has uses left. A token of one
// computer must not have a computer yet; a rollout token admits computers
// until its limit.
func (h *handlers) checkToken(ctx context.Context, token string) error {
	var status, peer, kind string
	var maxUses, useCount sql.NullInt64
	var past int
	err := h.d.Store.QueryRow(ctx, `SELECT status, COALESCE(peer_id, ''), max_uses, use_count, COALESCE(kind, 'device'), `+
		h.d.Store.Pick(tokenPast[0], tokenPast[1])+` FROM device_tokens WHERE token_hash = ?`,
		HashToken(token)).Scan(&status, &peer, &maxUses, &useCount, &kind, &past)
	if errors.Is(err, sql.ErrNoRows) {
		return errTokenUnknown
	}
	if err != nil {
		return err
	}
	full := maxUses.Int64 > 0 && useCount.Int64 >= maxUses.Int64
	switch {
	case status == "revoked" || status == "expired" || past == 1:
		return errTokenUnknown
	case kind == "rollout" && full:
		return errTokenFull
	case kind != "rollout" && (peer != "" || full):
		return errTokenUsed
	}
	return nil
}

// installer answers POST /api/panel/companion/installer with the body
// {token, group?, arch?}: a zip with the MSI and install.cmd. group is a
// folder id (GROUP), arch one of Archs (x86_64 when left out).
//
//	token missing or of the wrong form         400 invalid_token
//	token no new computer can join with        400 token_unknown, token_used, token_full
//	group that names no folder                 400 invalid_group
//	group that is closed to the account        403 folder_forbidden
//	no imported release with an MSI for arch   409 no_release
func (h *handlers) installer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
		Group any    `json:"group"`
		Arch  string `json:"arch"`
	}
	if err := kit.Bind(r, &body); err != nil {
		fail(w, r, http.StatusBadRequest, "invalid_body")
		return
	}
	token := strings.TrimSpace(body.Token)
	if !tokenPattern.MatchString(token) {
		fail(w, r, http.StatusBadRequest, "invalid_token")
		return
	}
	group, ok := h.folderID(r.Context(), body.Group)
	if !ok {
		fail(w, r, http.StatusBadRequest, "invalid_group")
		return
	}
	if group > 0 && h.d.DeviceGroups != nil && h.d.Access != nil {
		if _, open, err := placement.Folder(r.Context(), h.d, kit.User(r), group); err != nil {
			h.log.Error("Read the folder of the installer:", err)
			fail(w, r, http.StatusInternalServerError, "server_error")
			return
		} else if !open {
			fail(w, r, http.StatusForbidden, "folder_forbidden")
			return
		}
	}
	arch := body.Arch
	if arch == "" {
		arch = Archs[0]
	}
	if err := h.checkToken(r.Context(), token); errors.Is(err, errTokenUnknown) || errors.Is(err, errTokenUsed) || errors.Is(err, errTokenFull) {
		fail(w, r, http.StatusBadRequest, err.Error())
		return
	} else if err != nil {
		h.log.Error("Check the enrollment token:", err)
		fail(w, r, http.StatusInternalServerError, "server_error")
		return
	}
	rel := h.msiOf()
	var pkg *Package
	if rel != nil {
		for i := range rel.Packages {
			if rel.Packages[i].Arch == arch {
				pkg = &rel.Packages[i]
			}
		}
	}
	if pkg == nil {
		fail(w, r, http.StatusConflict, "no_release")
		return
	}
	msi, err := safepath.OpenRegular(h.releases.ResolveAsset(rel.Tag, pkg.Name))
	if err != nil {
		h.log.Error("Open the Companion MSI:", err)
		fail(w, r, http.StatusInternalServerError, "server_error")
		return
	}
	defer msi.Close()

	props := Properties{Server: h.serverOf(r), Token: token, Group: group}
	host := strings.Split(props.Server.IDServer, ":")[0]
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="neodesk-companion-`+safeFileName(host)+`.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	zw := zip.NewWriter(w)
	cmd, err := zw.Create("install.cmd")
	if err == nil {
		_, err = io.WriteString(cmd, InstallCmd(props))
	}
	if err == nil {
		var part io.Writer
		part, err = zw.CreateHeader(&zip.FileHeader{Name: MSIName, Method: zip.Store})
		if err == nil {
			_, err = io.Copy(part, msi)
		}
	}
	if err == nil {
		err = zw.Close()
	}
	if err != nil {
		h.log.Warn("Send the Companion installer:", err)
		return
	}
	_ = h.d.LogAction(r, "receiver_installer_downloaded", "Downloaded the Companion installer "+rel.Tag+" "+arch)
}

// folderID reads the body's group: nothing, a folder id as a number or
// text. It reports false for anything else or a folder that does not
// exist.
func (h *handlers) folderID(ctx context.Context, v any) (int64, bool) {
	var id int64
	switch g := v.(type) {
	case nil:
		return 0, true
	case float64:
		id = int64(g)
		if float64(id) != g {
			return 0, false
		}
	case string:
		if strings.TrimSpace(g) == "" {
			return 0, true
		}
		n, err := strconv.ParseInt(strings.TrimSpace(g), 10, 64)
		if err != nil {
			return 0, false
		}
		id = n
	default:
		return 0, false
	}
	if id == 0 {
		return 0, true
	}
	if id < 0 {
		return 0, false
	}
	var found int64
	if err := h.d.Store.QueryRow(ctx, `SELECT id FROM folders WHERE id = ?`, id).Scan(&found); err != nil {
		return 0, false
	}
	return id, true
}

var reUnsafeFileName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func safeFileName(s string) string {
	s = reUnsafeFileName.ReplaceAllString(s, "-")
	if s == "" {
		return "server"
	}
	return s
}
