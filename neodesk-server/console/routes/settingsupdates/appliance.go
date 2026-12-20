package settingsupdates

import (
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/stepup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
)

type applianceDiskView struct {
	FreeBytes  int64  `json:"free_bytes"`
	TotalBytes int64  `json:"total_bytes"`
	Status     string `json:"status"`
}

type applianceSSHView struct {
	Available bool             `json:"available"`
	Enabled   bool             `json:"enabled"`
	User      string           `json:"user"`
	Keys      []updater.SSHKey `json:"keys"`
	Waiting   bool             `json:"waiting"`
	ChangedAt *time.Time       `json:"changed_at"`
	ChangedBy string           `json:"changed_by"`
	Error     string           `json:"error"`
}

type applianceOSView struct {
	Available      bool               `json:"available"`
	Settings       updater.OSSettings `json:"settings"`
	Waiting        bool               `json:"waiting"`
	RestartWaiting bool               `json:"restart_waiting"`
	Status         *updater.OSStatus  `json:"status"`
}

type applianceView struct {
	Appliance       bool                       `json:"appliance"`
	DockerHelper    bool                       `json:"docker_helper"`
	Version         string                     `json:"version"`
	RequestWaiting  bool                       `json:"request_waiting"`
	Progress        *updater.ApplianceProgress `json:"progress"`
	LastResult      *updater.ApplianceResult   `json:"last_result"`
	PreviousVersion string                     `json:"previous_version"`
	CanUpload       bool                       `json:"can_upload"`
	Disk            *applianceDiskView         `json:"disk,omitempty"`
	SSH             applianceSSHView           `json:"ssh"`
	OS              applianceOSView            `json:"os"`
	StepUp          *stepup.Needs              `json:"step_up,omitempty"`
}

func (h *handlers) isAppliance() bool {
	return (h.d.Config != nil && h.d.Config.Appliance) || (h.d.Updater != nil && h.d.Updater.Appliance())
}

func (h *handlers) dataDir() string {
	if h.d.Updater != nil && h.d.Updater.DataDir() != "" {
		return h.d.Updater.DataDir()
	}
	if h.d.Config != nil {
		return h.d.Config.DataDir
	}
	return ""
}

func (h *handlers) currentVersion() string {
	if h.d.Updater != nil && h.d.Updater.Version() != "" {
		return h.d.Updater.Version()
	}
	if h.d.Config != nil {
		return h.d.Config.Version
	}
	return ""
}

func (h *handlers) buildApplianceView(r *http.Request) applianceView {
	appliance := h.isAppliance()
	dockerHelper := !appliance && h.d.Updater != nil && h.d.Updater.DockerHelperReady()
	dir := h.dataDir()
	out := applianceView{
		Appliance:    appliance,
		DockerHelper: dockerHelper,
		Version:      h.currentVersion(),
		CanUpload:    appliance,
		SSH:          applianceSSHView{Keys: []updater.SSHKey{}},
		OS:           applianceOSView{Settings: updater.DefaultOSSettings},
	}

	if h.d.Authn != nil {
		if user := kit.User(r); user != nil {
			if acct, err := h.d.Authn.UserByID(r.Context(), user.ID); err == nil && acct != nil {
				if needs, err := stepup.NeedsOf(r.Context(), h.d.Authn, acct); err == nil {
					out.StepUp = &needs
				}
			}
		}
	}

	if appliance && dir != "" {
		out.RequestWaiting = updater.ApplianceRequestWaits(dir)
		out.Progress = updater.ReadApplianceProgress(dir)
		out.LastResult = updater.ReadApplianceResult(dir)
		if rb := updater.ReadApplianceRollback(dir); rb != nil {
			out.PreviousVersion = rb.PreviousVersion
		}
		if free, total, _, err := updater.StatFree(dir); err == nil {
			out.Disk = &applianceDiskView{
				FreeBytes:  free,
				TotalBytes: total,
				Status:     diskHealthStatus(free, total),
			}
		}
		out.SSH = h.buildSSHView(dir)
		out.OS = h.buildOSView(dir)
	} else if dockerHelper {
		if st := h.d.Updater.DockerHelperStatus(); st != nil {
			out.RequestWaiting = st.RequestWaiting
			out.PreviousVersion = st.PreviousVersion
			if st.Progress != nil {
				out.Progress = &updater.ApplianceProgress{
					Action:    st.Progress.Action,
					Version:   st.Progress.Version,
					Step:      st.Progress.Step,
					StartedAt: st.Progress.StartedAt,
					At:        st.Progress.At,
				}
			}
			if st.LastResult != nil {
				out.LastResult = &updater.ApplianceResult{
					From:    st.LastResult.From,
					To:      st.LastResult.To,
					Outcome: st.LastResult.Outcome,
					At:      st.LastResult.At,
					Error:   st.LastResult.Error,
				}
			}
		}
	}

	return out
}

func (h *handlers) buildSSHView(dir string) applianceSSHView {
	s := updater.ReadSSHStatus(dir)
	view := applianceSSHView{
		Available: true,
		Enabled:   s.Enabled,
		User:      s.User,
		Keys:      s.Keys,
		Waiting:   updater.SSHRequestWaits(dir),
		ChangedBy: s.By,
		Error:     s.Error,
	}
	if view.Keys == nil {
		view.Keys = []updater.SSHKey{}
	}
	if !s.At.IsZero() {
		at := s.At
		view.ChangedAt = &at
	}
	return view
}

func (h *handlers) buildOSView(dir string) applianceOSView {
	view := applianceOSView{
		Available:      true,
		Settings:       updater.DefaultOSSettings,
		Waiting:        updater.OSRequestWaits(dir),
		RestartWaiting: updater.OSRestartRequestWaits(dir),
	}
	st := updater.ReadOSStatus(dir)
	if st != nil {
		if !st.At.IsZero() {
			view.Settings = st.Settings
			if view.Settings.WindowHours == 0 {
				view.Settings.WindowHours = updater.DefaultOSSettings.WindowHours
			}
		}
		view.Status = st
	}
	return view
}

// diskHealthStatus classifies free disk space for the VM appliance.
func diskHealthStatus(free, total int64) string {
	const (
		criticalBytes int64 = 512 << 20
		lowBytes      int64 = 2 << 30
	)
	if free < criticalBytes || (total > 0 && free*100/total < 5) {
		return "critical"
	}
	if free < lowBytes || (total > 0 && free*100/total < 15) {
		return "low"
	}
	return "ok"
}

// requireApplianceStepUp enforces password/2FA confirmation for sensitive
// appliance actions (install, upload, go-back, SSH toggle, OS restart).
// JSON routes read password/code from body (with header fallback); binary
// upload reads X-Confirm-Password and X-Confirm-Code headers.
func (h *handlers) requireApplianceStepUp(w http.ResponseWriter, r *http.Request, allowHeaderOnly bool) (*authn.Account, bool) {
	if h.d.Authn == nil {
		return nil, true
	}
	user := kit.User(r)
	if user == nil {
		kit.FailCode(w, r, http.StatusUnauthorized, kit.T(r, "errors.unauthorized", nil), "unauthorized")
		return nil, false
	}
	acct, err := h.d.Authn.UserByID(r.Context(), user.ID)
	if err != nil || acct == nil {
		kit.FailCode(w, r, http.StatusUnauthorized, kit.T(r, "errors.unauthorized", nil), "unauthorized")
		return nil, false
	}
	var password, code string
	if !allowHeaderOnly {
		body := kit.Body(r)
		password, _ = body.Get("password").Str()
		code, _ = body.Get("code").Str()
	}
	if password == "" {
		password = r.Header.Get("X-Confirm-Password")
	}
	if code == "" {
		code = r.Header.Get("X-Confirm-Code")
	}
	res, err := stepup.Reconfirm(r.Context(), h.d.Authn, acct, kit.ClientIP(r), password, strings.TrimSpace(code))
	if err != nil {
		h.log.Error("Appliance step-up error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "errors.server_error", nil))
		return nil, false
	}
	if !res.OK {
		status, key := stepup.RefusalOf(res)
		if res.Reason == stepup.Locked {
			w.Header().Set("Retry-After", strconv.FormatInt(res.RetryAfter, 10))
		}
		kit.FailCode(w, r, status, kit.T(r, key, nil), res.Reason)
		return nil, false
	}
	return acct, true
}

func actorName(r *http.Request) string {
	if u := kit.User(r); u != nil && u.Username != "" {
		return u.Username
	}
	return "admin"
}

// getAppliance answers GET /api/settings/updates/appliance.
func (h *handlers) getAppliance(w http.ResponseWriter, r *http.Request) {
	kit.OK(w, r, h.buildApplianceView(r))
}

// installAppliance answers POST /api/settings/updates/appliance/install.
// Works on both the VM appliance and Docker Compose with the host updater.
func (h *handlers) installAppliance(w http.ResponseWriter, r *http.Request) {
	appliance := h.isAppliance()
	dockerHelper := !appliance && h.d.Updater != nil && h.d.Updater.DockerHelperReady()
	if !appliance && !dockerHelper {
		kit.FailCode(w, r, http.StatusConflict, "Appliance or Docker host updater is not active on this server", "appliance_not_active")
		return
	}
	if _, ok := h.requireApplianceStepUp(w, r, false); !ok {
		return
	}

	var in struct {
		Version string `json:"version"`
	}
	_ = kit.Bind(r, &in)
	target := strings.TrimSpace(in.Version)

	if dockerHelper {
		started, err := h.d.Updater.RequestDockerInstall(r.Context(), target, actorName(r))
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, updater.ErrBusy) {
				status = http.StatusConflict
			}
			kit.Fail(w, r, status, err.Error())
			return
		}
		_ = h.d.LogAction(r, "system_update", "Requested Docker host update to "+started.Version)
		kit.JSON(w, r, http.StatusAccepted, answer{Success: true, Data: h.buildApplianceView(r)})
		return
	}

	dir := h.dataDir()
	if updater.ApplianceRequestWaits(dir) || updater.ReadApplianceProgress(dir) != nil {
		kit.FailCode(w, r, http.StatusConflict, "An appliance update is already in progress", "update_in_progress")
		return
	}
	tag := ""
	if target == "" {
		rel, err := h.d.Updater.LookupApplianceRelease(r.Context(), true)
		if err != nil {
			h.githubFailure(w, r, "Failed to look up release: ", err)
			return
		}
		if !rel.Trust.OK {
			kit.FailCode(w, r, http.StatusBadRequest, rel.Trust.Reason, "bad_signature")
			return
		}
		target = rel.Manifest.Version
		tag = rel.Tag
	}
	if updater.CompareVersions(target, h.currentVersion()) <= 0 {
		kit.FailCode(w, r, http.StatusConflict, fmt.Sprintf("Version %s is not newer than %s", target, h.currentVersion()), "not_newer")
		return
	}
	req := updater.ApplianceRequest{
		Action:  updater.ActionInstall,
		Version: target,
		Tag:     tag,
		By:      actorName(r),
		At:      time.Now().UTC(),
	}
	if err := updater.WriteApplianceRequest(dir, req); err != nil {
		h.log.Error("Write appliance install request:", err)
		kit.Fail(w, r, http.StatusInternalServerError, "Failed to queue appliance update")
		return
	}
	_ = h.d.LogAction(r, "system_update", "Requested appliance update to "+target)
	kit.JSON(w, r, http.StatusAccepted, answer{Success: true, Data: h.buildApplianceView(r)})
}

// uploadAppliance answers POST /api/settings/updates/appliance/upload
// (Content-Type: application/x-tar or application/octet-stream).
func (h *handlers) uploadAppliance(w http.ResponseWriter, r *http.Request) {
	if !h.isAppliance() {
		kit.FailCode(w, r, http.StatusConflict, "Offline bundle upload is only available on the VM appliance", "appliance_not_active")
		return
	}
	if _, ok := h.requireApplianceStepUp(w, r, true); !ok {
		return
	}
	dir := h.dataDir()
	if updater.ApplianceRequestWaits(dir) || updater.ReadApplianceProgress(dir) != nil {
		kit.FailCode(w, r, http.StatusConflict, "An appliance update is already in progress", "update_in_progress")
		return
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	if ct != "" && ct != "application/x-tar" && ct != "application/octet-stream" {
		kit.FailCode(w, r, http.StatusUnsupportedMediaType, "Expected application/x-tar bundle upload", "unsupported_media_type")
		return
	}

	keys := updater.CompiledKeys()
	if h.d.Updater != nil {
		keys = h.d.Updater.TrustedKeys()
	}
	m, fileName, err := updater.WriteUpload(dir, r.Body, keys, runtime.GOARCH)
	if err != nil {
		status := http.StatusBadRequest
		code := "bad_bundle"
		if errors.Is(err, updater.ErrBadSignature) {
			code = "bad_signature"
		} else if errors.Is(err, updater.ErrNoKey) {
			status = http.StatusConflict
			code = "no_key"
		}
		kit.FailCode(w, r, status, err.Error(), code)
		return
	}
	if updater.CompareVersions(m.Version, h.currentVersion()) <= 0 {
		kit.FailCode(w, r, http.StatusConflict, fmt.Sprintf("Uploaded bundle %s is not newer than %s", m.Version, h.currentVersion()), "not_newer")
		return
	}
	req := updater.ApplianceRequest{
		Action:  updater.ActionInstall,
		Version: m.Version,
		File:    fileName,
		By:      actorName(r),
		At:      time.Now().UTC(),
	}
	if err := updater.WriteApplianceRequest(dir, req); err != nil {
		h.log.Error("Write appliance upload request:", err)
		kit.Fail(w, r, http.StatusInternalServerError, "Failed to queue uploaded update")
		return
	}
	_ = h.d.LogAction(r, "system_update", "Uploaded signed appliance bundle "+m.Version)
	kit.JSON(w, r, http.StatusAccepted, answer{Success: true, Data: h.buildApplianceView(r)})
}

// goBackAppliance answers POST /api/settings/updates/appliance/go-back.
// Works on both the VM appliance and Docker Compose with the host updater.
func (h *handlers) goBackAppliance(w http.ResponseWriter, r *http.Request) {
	appliance := h.isAppliance()
	dockerHelper := !appliance && h.d.Updater != nil && h.d.Updater.DockerHelperReady()
	if !appliance && !dockerHelper {
		kit.FailCode(w, r, http.StatusConflict, "Go back is only available on the VM appliance or Docker host updater", "appliance_not_active")
		return
	}
	if _, ok := h.requireApplianceStepUp(w, r, false); !ok {
		return
	}

	if dockerHelper {
		if err := h.d.Updater.RequestDockerGoBack(actorName(r)); err != nil {
			status := http.StatusConflict
			kit.Fail(w, r, status, err.Error())
			return
		}
		_ = h.d.LogAction(r, "system_restore", "Requested Docker host rollback to previous version")
		kit.JSON(w, r, http.StatusAccepted, answer{Success: true, Data: h.buildApplianceView(r)})
		return
	}

	dir := h.dataDir()
	if updater.ApplianceRequestWaits(dir) || updater.ReadApplianceProgress(dir) != nil {
		kit.FailCode(w, r, http.StatusConflict, "An appliance update is already in progress", "update_in_progress")
		return
	}
	rb := updater.ReadApplianceRollback(dir)
	if rb == nil || rb.PreviousVersion == "" {
		kit.FailCode(w, r, http.StatusConflict, "No previous version snapshot is available", "no_rollback")
		return
	}
	req := updater.ApplianceRequest{
		Action: updater.ActionGoBack,
		By:     actorName(r),
		At:     time.Now().UTC(),
	}
	if err := updater.WriteApplianceRequest(dir, req); err != nil {
		h.log.Error("Write appliance go-back request:", err)
		kit.Fail(w, r, http.StatusInternalServerError, "Failed to queue go-back request")
		return
	}
	_ = h.d.LogAction(r, "system_restore", "Requested appliance rollback to "+rb.PreviousVersion)
	kit.JSON(w, r, http.StatusAccepted, answer{Success: true, Data: h.buildApplianceView(r)})
}

// putApplianceSSH answers PUT /api/settings/updates/appliance/ssh.
func (h *handlers) putApplianceSSH(w http.ResponseWriter, r *http.Request) {
	if !h.isAppliance() {
		kit.FailCode(w, r, http.StatusConflict, "SSH management is only available on the VM appliance", "appliance_not_active")
		return
	}
	var in struct {
		Enabled bool   `json:"enabled"`
		Keys    string `json:"keys"`
	}
	if err := kit.Bind(r, &in); err != nil {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "errors.invalid_request", nil), "invalid_request")
		return
	}
	if in.Enabled && admintoken.FromRequest(r) != nil {
		kit.FailCode(w, r, http.StatusForbidden, "Enabling SSH requires a browser session", "ssh_needs_console")
		return
	}
	if _, ok := h.requireApplianceStepUp(w, r, false); !ok {
		return
	}

	req := updater.SSHRequest{
		Enabled: in.Enabled,
		By:      actorName(r),
		At:      time.Now().UTC(),
	}
	if in.Enabled {
		lines, _, err := updater.ParseSSHKeys(in.Keys)
		if errors.Is(err, updater.ErrSSHBadKey) {
			kit.FailCode(w, r, http.StatusUnprocessableEntity, err.Error(), "ssh_bad_key")
			return
		}
		if err != nil || len(lines) == 0 {
			kit.FailCode(w, r, http.StatusUnprocessableEntity, "At least one SSH public key is required", "ssh_key_needed")
			return
		}
		req.Keys = lines
	}
	dir := h.dataDir()
	if err := updater.WriteSSHRequest(dir, req); err != nil {
		h.log.Error("Write SSH request:", err)
		kit.Fail(w, r, http.StatusInternalServerError, "Failed to queue SSH configuration change")
		return
	}
	if in.Enabled {
		_ = h.d.LogAction(r, "appliance_ssh_on", fmt.Sprintf("Requested SSH enabled with %d key(s)", len(req.Keys)))
	} else {
		_ = h.d.LogAction(r, "appliance_ssh_off", "Requested SSH disabled")
	}
	kit.JSON(w, r, http.StatusAccepted, answer{Success: true, Data: h.buildSSHView(dir)})
}

// putApplianceOS answers PUT /api/settings/updates/appliance/os.
func (h *handlers) putApplianceOS(w http.ResponseWriter, r *http.Request) {
	if !h.isAppliance() {
		kit.FailCode(w, r, http.StatusConflict, "OS update settings are only available on the VM appliance", "appliance_not_active")
		return
	}
	var in struct {
		WindowStart *int  `json:"window_start_hours"`
		WindowHours *int  `json:"window_hours"`
		Restart     *bool `json:"restart"`
	}
	if err := kit.Bind(r, &in); err != nil {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "errors.invalid_request", nil), "invalid_request")
		return
	}
	dir := h.dataDir()
	next := h.buildOSView(dir).Settings
	if in.WindowStart != nil {
		next.WindowStart = *in.WindowStart
	}
	if in.WindowHours != nil {
		next.WindowHours = *in.WindowHours
	}
	if in.Restart != nil {
		next.Restart = *in.Restart
	}
	if err := next.Check(); err != nil {
		kit.FailCode(w, r, http.StatusBadRequest, err.Error(), "os_window_invalid")
		return
	}
	req := updater.OSRequest{
		OSSettings: next,
		By:         actorName(r),
		At:         time.Now().UTC(),
	}
	if err := updater.WriteOSRequest(dir, req); err != nil {
		h.log.Error("Write OS settings request:", err)
		kit.Fail(w, r, http.StatusInternalServerError, "Failed to save OS update window")
		return
	}
	_ = h.d.LogAction(r, "appliance_os_window", fmt.Sprintf("Set OS update window to %02d:00 for %dh (auto-restart: %t)", next.WindowStart, next.WindowHours, next.Restart))
	kit.JSON(w, r, http.StatusAccepted, answer{Success: true, Data: h.buildOSView(dir)})
}

// restartApplianceOS answers POST /api/settings/updates/appliance/os/restart.
func (h *handlers) restartApplianceOS(w http.ResponseWriter, r *http.Request) {
	if !h.isAppliance() {
		kit.FailCode(w, r, http.StatusConflict, "OS restart is only available on the VM appliance", "appliance_not_active")
		return
	}
	if _, ok := h.requireApplianceStepUp(w, r, false); !ok {
		return
	}
	dir := h.dataDir()
	req := updater.OSRestartRequest{
		By: actorName(r),
		At: time.Now().UTC(),
	}
	if err := updater.WriteOSRestartRequest(dir, req); err != nil {
		h.log.Error("Write OS restart request:", err)
		kit.Fail(w, r, http.StatusInternalServerError, "Failed to request VM restart")
		return
	}
	_ = h.d.LogAction(r, "appliance_os_restart", "Requested VM restart for OS updates")
	kit.JSON(w, r, http.StatusAccepted, answer{Success: true, Data: h.buildOSView(dir)})
}
