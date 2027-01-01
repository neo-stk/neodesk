package servermanagement

import (
	"errors"
	"math"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qs"
	"github.com/neodeskapp/neodesk/neodesk-server/console/servermgmt"
)

// infoAnswer is GET /api/server-management/info. node_version names the
// runtime of the console, Go's here, and pid this process (spec
// updater-installers 4.6).
type infoAnswer struct {
	Success     bool          `json:"success"`
	Platform    string        `json:"platform"`
	Arch        string        `json:"arch"`
	NodeVersion string        `json:"node_version"`
	PID         int           `json:"pid"`
	FileRoots   []string      `json:"file_roots"`
	Server      *serverStatus `json:"server"`
	Beta        bool          `json:"beta"`
}

// serverStatus is what the API server's health says of it.
type serverStatus struct {
	Running       bool `json:"running"`
	UptimeSeconds any  `json:"uptime_seconds"`
	Version       any  `json:"version"`
}

func (h *handlers) info(w http.ResponseWriter, r *http.Request) {
	kit.JSON(w, r, http.StatusOK, infoAnswer{
		Success: true, Platform: h.svc.Platform(), Arch: servermgmt.Arch(), NodeVersion: runtime.Version(),
		PID: os.Getpid(), FileRoots: h.svc.ReadRoots(),
		Server: serverFromHealth(h.d.Backend.GetHealth(r.Context())), Beta: true,
	})
}

// serverFromHealth reads the API server's health: running when its status
// is "running", its uptime_seconds in whole seconds, the version when it
// has a truthy one.
func serverFromHealth(health *goapi.Object) *serverStatus {
	s := &serverStatus{UptimeSeconds: nil, Version: nil}
	if health == nil {
		return s
	}
	status, _ := health.Get("status").(string)
	s.Running = status == "running"
	if seconds, ok := health.Get("uptime_seconds").(float64); ok {
		s.UptimeSeconds = servermgmt.Num(math.Floor(seconds))
	}
	if v := health.Get("version"); goapi.Truthy(v) {
		s.Version = v
	}
	return s
}

func (h *handlers) resources(w http.ResponseWriter, r *http.Request) {
	kit.JSON(w, r, http.StatusOK, struct {
		Success  bool                `json:"success"`
		Snapshot servermgmt.Snapshot `json:"snapshot"`
	}{true, h.svc.Snapshot()})
}

// queryText is a parameter of the query as text, the fallback for a missing
// one, an empty one and one without a text.
func queryText(r *http.Request, name, fallback string) string {
	text, err := qs.Of(r).Get(name).Or(jsjson.OfText(fallback)).Text()
	if err != nil {
		return fallback
	}
	return text
}

// listAnswer is a folder list with the old route's extra names for two of
// its fields (cwd, entries).
type listAnswer struct {
	Success bool               `json:"success"`
	Path    string             `json:"path"`
	Parent  string             `json:"parent"`
	Items   []servermgmt.Entry `json:"items"`
	Cwd     string             `json:"cwd"`
	Entries []servermgmt.Entry `json:"entries"`
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	listing, err := h.svc.ListDirectory(queryText(r, "path", "/"))
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	kit.JSON(w, r, http.StatusOK, listAnswer{
		Success: true, Path: listing.Path, Parent: listing.Parent, Items: listing.Items, Cwd: listing.Path, Entries: listing.Items,
	})
}

// ReadRefusal is the answer to an account that may not open files.
const ReadRefusal = "Only a super admin can open files here: the server's folders hold its keys and secrets"

// auditedPathBytes is how much of a refused path the audit entry keeps.
const auditedPathBytes = 512

// read answers GET /api/server-management/files/read. Only the roles that
// hold every permission open files, as only they download a full backup
// (settingsbackup.onlySuperAdmins): the folders the browser reads hold
// the server's private key, the API key, the vault keys, the session
// secret, the env files, the databases and the backups of all of them,
// and the account's home and the temp folder hold whatever else lies
// there. A server admin with server.config still lists the folders
// (names, sizes, times), but opening one of these files would lift it
// above its role (L387). The refusal comes before the path is looked at,
// so it says nothing of the file, and it goes into the audit log.
func (h *handlers) read(w http.ResponseWriter, r *http.Request) {
	path := queryText(r, "path", "")
	if !access.IsSuperAdminRole(kit.Access(r).Role) {
		h.audit(r, "server_file_read_refused", "path="+clip(path, auditedPathBytes))
		kit.Fail(w, r, http.StatusForbidden, ReadRefusal)
		return
	}
	preview, err := h.svc.ReadFilePreview(path)
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	kit.JSON(w, r, http.StatusOK, struct {
		Success bool `json:"success"`
		*servermgmt.Preview
	}{true, preview})
}

// clip is text cut to at most n bytes, at the start of a character.
func clip(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}

// service is one entry of the service list, with the state and status
// the old route added: the active state and the sub state, "unknown" when
// empty.
type service struct {
	Name        string  `json:"name"`
	Load        *string `json:"load,omitempty"`
	Active      string  `json:"active"`
	Sub         string  `json:"sub"`
	Description string  `json:"description"`
	State       string  `json:"state"`
	Status      string  `json:"status"`
}

func (h *handlers) services(w http.ResponseWriter, r *http.Request) {
	list := []service{}
	for _, u := range h.svc.ListServices(r.Context()) {
		state := u.Active
		if state == "" {
			state = "unknown"
		}
		status := u.Sub
		if status == "" {
			status = state
		}
		list = append(list, service{Name: u.Name, Load: u.Load, Active: u.Active, Sub: u.Sub, Description: u.Description, State: state, Status: status})
	}
	kit.JSON(w, r, http.StatusOK, struct {
		Success  bool      `json:"success"`
		Platform string    `json:"platform"`
		Services []service `json:"services"`
	}{true, h.svc.Platform(), list})
}

func (h *handlers) control(w http.ResponseWriter, r *http.Request) {
	name, action := r.PathValue("name"), r.PathValue("action")
	if !servermgmt.ServiceNamePattern.MatchString(name) {
		kit.Fail(w, r, http.StatusBadRequest, "invalid_service_name")
		return
	}
	result, err := h.svc.ControlService(r.Context(), name, action)
	var notStarted *servermgmt.StartError
	if errors.As(err, &notStarted) {
		h.log.Error("Service command could not be started:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.service_command_could_not_started", nil))
		return
	}
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	h.audit(r, "server_service_control", "name="+name+" action="+action+" exit="+strconv.Itoa(result.ExitCode))
	kit.JSON(w, r, http.StatusOK, struct {
		Success bool `json:"success"`
		*servermgmt.ControlResult
	}{true, result})
}
