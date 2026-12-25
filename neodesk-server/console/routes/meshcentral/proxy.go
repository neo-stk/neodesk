package meshcentral

import (
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/onboard"
)

// apiFailure is the answer when the API server gave none to pass on.
type apiFailure struct {
	Error string `json:"error"`
}

const unreachable = "Go server unreachable"

// pass sends one call to the API server and hands its answer to the
// client: the same status and the same JSON. Without an answer the client
// gets 500 "Go server unreachable"; a call refused before it was sent with
// a message that starts with "Invalid " gets 400 with that message.
func (h *handlers) pass(w http.ResponseWriter, r *http.Request, method, path string, opts ...goapi.CallOption) {
	h.passKept(w, r, nil, method, path, opts...)
}

// passKept is pass with keep applied to an answer before it goes out; an
// error of keep is a failed scope check.
func (h *handlers) passKept(w http.ResponseWriter, r *http.Request, keep func(*http.Request, any) error, method, path string, opts ...goapi.CallOption) {
	resp, err := h.api.Request(r.Context(), method, path, opts...)
	if err == nil {
		data := resp.Data()
		if keep != nil {
			if err := keep(r, data); err != nil {
				h.scopeFailed(w, r, err)
				return
			}
		}
		kit.JSON(w, r, resp.Status, data)
		return
	}
	failed := goapi.AsError(err)
	if failed == nil {
		kit.JSON(w, r, http.StatusInternalServerError, apiFailure{Error: unreachable})
		return
	}
	if strings.HasPrefix(failed.Message, "Invalid ") {
		kit.JSON(w, r, http.StatusBadRequest, apiFailure{Error: failed.Message})
		return
	}
	status := failed.Status()
	if status == 0 {
		status = http.StatusInternalServerError
	}
	if data := failed.Data(); goapi.Truthy(data) {
		kit.JSON(w, r, status, data)
		return
	}
	kit.JSON(w, r, status, apiFailure{Error: unreachable})
}

// requestBody is the request's JSON body as the call option that sends it
// on: the parsed value written out again, so the API server gets what
// JSON.stringify(req.body) gave it. The members the account's features are
// checked by go on under their own names only.
func requestBody(r *http.Request) goapi.CallOption {
	raw := middleware.BodyValue(r).Raw()
	value, err := goapi.Parse(raw)
	if err != nil {
		return goapi.RawBody(raw)
	}
	return goapi.Body(goapipath.ExactNames(value, checkedMembers...))
}

// get answers a GET route that stands for one path of the API server.
func (h *handlers) get(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.pass(w, r, http.MethodGet, path)
	}
}

// devicePath is the API server's path for an action on a device. The id is
// escaped as one path segment.
func devicePath(id, action string) string {
	return "/mesh/devices/" + goapi.EncodeURIComponent(id) + "/" + action
}

// isDotSegment reports whether an id is "." or "..", which no device or
// recording has and which would name another path of the API server.
func isDotSegment(id string) bool { return id == "." || id == ".." }

// validDevice answers 400 for a device id that is "." or "..", and
// reports whether the id can go on.
func validDevice(w http.ResponseWriter, r *http.Request) bool {
	if isDotSegment(r.PathValue("id")) {
		kit.JSON(w, r, http.StatusBadRequest, apiFailure{Error: "Invalid device id"})
		return false
	}
	return true
}

// device answers POST /api/mesh/devices/{id}/<action>. withBody sends the
// request's JSON body along.
func (h *handlers) device(action string, withBody bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !validDevice(w, r) {
			return
		}
		var opts []goapi.CallOption
		if withBody {
			opts = append(opts, requestBody(r))
		}
		h.pass(w, r, http.MethodPost, devicePath(r.PathValue("id"), action), opts...)
	}
}

// meshOff is the answer of GET /api/mesh/status when the API server gave
// no status.
type meshOff struct {
	Enabled bool `json:"enabled"`
	Error   any  `json:"error"`
}

// status answers GET /api/mesh/status with the API server's status
// object. When the API server cannot be reached, refuses the call or
// answers with an error, the answer is 502 {"enabled":false,"error":...}.
func (h *handlers) status(w http.ResponseWriter, r *http.Request) {
	result := h.api.GetMeshStatus(r.Context())
	if !goapi.Truthy(result.Get("success")) {
		kit.JSON(w, r, http.StatusBadGateway, meshOff{Error: result.Get("error")})
		return
	}
	if data := result.Get("data"); goapi.Truthy(data) {
		kit.JSON(w, r, http.StatusOK, data)
		return
	}
	kit.JSON(w, r, http.StatusOK, result)
}

// saveGroups answers POST /api/mesh/groups.
func (h *handlers) saveGroups(w http.ResponseWriter, r *http.Request) {
	h.pass(w, r, http.MethodPost, "/mesh/groups", requestBody(r))
}

// download answers GET /api/mesh/download.msh: the settings file a mesh
// agent is installed with. The parameters the API server reads (name,
// mesh_id) go on, each one text; others are left out. The server the file
// names is always the console's public address (agentServer): a
// mesh_server in the link is not taken, since a link an admin clicks
// carries the session cookie and could send agents elsewhere (L383).
// Whatever type the API server names, the file goes out as
// application/octet-stream under the name meshagents.msh.
func (h *handlers) download(w http.ResponseWriter, r *http.Request) {
	q := requestQuery(r)
	q.set("mesh_server", h.agentServer(r))
	search, bad := q.only("name", "mesh_id", "mesh_server")
	if bad != "" {
		badParameter(w, r, bad)
		return
	}
	resp, err := h.api.Get(r.Context(), withSearch("/mesh/download.msh", search))
	if err != nil {
		kit.JSON(w, r, http.StatusInternalServerError, apiFailure{Error: err.Error()})
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="meshagents.msh"`)
	httpx.WriteBody(w, r, resp.Status, "application/octet-stream", resp.Body)
}

// agentServer is the address a mesh agent reaches the console's
// /agent.ashx at: the console's public address of the settings
// (PANEL_PUBLIC_URL, PANEL_PUBLIC_HOST), else the address the request
// came to, as the onboarding downloads name the console. A console on
// plain HTTP is taken to be behind a proxy with HTTPS on 443; one that
// serves HTTPS itself keeps its port.
func (h *handlers) agentServer(r *http.Request) string {
	c, ok := onboard.Console{}, false
	if h.deps.Mail != nil {
		c, ok = onboard.ParseConsole(h.deps.Mail.GetPanelBaseURL())
	}
	if !ok {
		scheme := "http"
		if kit.Secure(r) {
			scheme = "https"
		}
		c, ok = onboard.ParseConsole(scheme + "://" + r.Host)
	}
	if !ok {
		c = onboard.Console{Host: "localhost"}
	}
	host := c.Host
	if c.HTTPS && c.Port != 0 {
		host = net.JoinHostPort(host, strconv.Itoa(c.Port))
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "wss://" + host + "/agent.ashx"
}

// validateShare answers GET /api/mesh/share/validate, which needs no
// session: the link's token is the credential. token and peer_id go on,
// each one text.
func (h *handlers) validateShare(w http.ResponseWriter, r *http.Request) {
	search, bad := requestQuery(r).only("token", "peer_id")
	if bad != "" {
		badParameter(w, r, bad)
		return
	}
	h.pass(w, r, http.MethodGet, withSearch("/mesh/share/validate", search))
}

// recordings answers a recording list of the API server with the
// recordings the account may see.
func (h *handlers) recordings(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.passKept(w, r, h.keepRecordings, http.MethodGet, path)
	}
}

// recording answers GET /api/mesh/recordings/{id}; "." and ".." are 400,
// and a recording the account may not see 403.
func (h *handlers) recording(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if isDotSegment(id) {
		kit.JSON(w, r, http.StatusBadRequest, apiFailure{Error: "Invalid recording id"})
		return
	}
	seen, err := h.maySeeRecording(r, id)
	if err != nil {
		h.scopeFailed(w, r, err)
		return
	}
	if !seen {
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "errors.forbidden", nil))
		return
	}
	h.pass(w, r, http.MethodGet, "/mesh/recordings/"+goapi.EncodeURIComponent(id))
}

// withSearch adds a query string to a path when there is one.
func withSearch(path, search string) string {
	if search == "" {
		return path
	}
	return path + "?" + search
}
