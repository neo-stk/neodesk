package settings

import (
	"errors"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"net/http"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/advancedconfig"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/restart"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// The configuration file editor (package console/advancedconfig). These
// files hold secrets: no log line here names their content.

// fileRefusals are the refusals of the editor with the text each answers
// with; an unknown file and a missing file are 404, the others 400.
var fileRefusals = []struct {
	err    error
	key    string
	status int
}{
	{advancedconfig.ErrUnknownFile, "settings.advanced_error_unknown", http.StatusNotFound},
	{advancedconfig.ErrNotFound, "settings.advanced_error_not_found", http.StatusNotFound},
	{advancedconfig.ErrNotAFile, "settings.advanced_error_not_file", http.StatusBadRequest},
	{advancedconfig.ErrTooLarge, "settings.advanced_error_too_large", http.StatusBadRequest},
	{advancedconfig.ErrBinary, "settings.advanced_error_binary", http.StatusBadRequest},
	{advancedconfig.ErrInvalidContent, "settings.advanced_error_invalid", http.StatusBadRequest},
	{advancedconfig.ErrNotWritable, "settings.advanced_error_not_writable", http.StatusBadRequest},
	{advancedconfig.ErrWeakSecret, "settings.advanced_error_weak_secret", http.StatusBadRequest},
	{advancedconfig.ErrHostOnlyKey, "settings.advanced_error_host_only_key", http.StatusBadRequest},
	{advancedconfig.ErrReadOnly, "settings.advanced_error_read_only", http.StatusBadRequest},
	{advancedconfig.ErrHostOnlyFile, "settings.advanced_tab.status_readonly", http.StatusBadRequest},
}

// refuseFile answers a refusal of the editor and reports whether err was
// one.
func refuseFile(w http.ResponseWriter, r *http.Request, err error) bool {
	for _, refusal := range fileRefusals {
		if errors.Is(err, refusal.err) {
			// the size limit as people read it, for the text that names it
			kit.Fail(w, r, refusal.status, kit.T(r, refusal.key, kit.Vars("size", humanize.System(time.UTC).Bytes(advancedconfig.MaxBytes))))
			return true
		}
	}
	return false
}

// listFiles answers GET /api/settings/advanced/files: the files of the
// catalog with what the file system says about each.
func (g *general) listFiles(w http.ResponseWriter, r *http.Request) {
	kit.OK(w, r, g.files.ListFiles())
}

// SecretFileRefusal is the answer to an account that may not read or
// write a file of the editor that holds the server's secrets.
const SecretFileRefusal = "Only a super admin can open or save this file: it holds the server's secrets"

// refuseSecretFile answers 403 and writes the refusal into the audit log
// when the file with id holds the server's secrets
// (advancedconfig.HoldsSecrets) and the account is no super admin, and
// reports whether it did. Only the roles that hold every permission see
// these files, as only they download a full backup, which holds them too
// (settingsbackup.onlySuperAdmins): the session secret and the keys in
// the env files would lift a server admin above its role (L387). A
// server admin still lists every file of the editor and opens the others.
func (g *general) refuseSecretFile(w http.ResponseWriter, r *http.Request, id, verb string) bool {
	if !g.files.HoldsSecrets(id) || access.IsSuperAdminRole(kit.Access(r).Role) {
		return false
	}
	_ = g.d.LogAction(r, "advanced_config_refused", "Refused to "+verb+" advanced config: "+id)
	kit.Fail(w, r, http.StatusForbidden, SecretFileRefusal)
	return true
}

// readFile answers GET /api/settings/advanced/files/{id}: one file with
// its content.
func (g *general) readFile(w http.ResponseWriter, r *http.Request) {
	if g.refuseSecretFile(w, r, r.PathValue("id"), "read") {
		return
	}
	content, err := g.files.ReadFile(r.PathValue("id"))
	if err != nil {
		if refuseFile(w, r, err) {
			return
		}
		g.serverError(w, r, "Read advanced config file error", err)
		return
	}
	kit.OK(w, r, content)
}

type writtenData struct {
	advancedconfig.Written
	RestartRequired *restart.Public `json:"restart_required"`
}

type writtenAnswer struct {
	Success         bool            `json:"success"`
	Data            writtenData     `json:"data"`
	Message         string          `json:"message"`
	RestartRequired *restart.Public `json:"restart_required"`
}

// writeFile answers PUT /api/settings/advanced/files/{id} with {content}.
// A file the server or the console reads at its start goes into the
// caller's restart transaction, with its backup as the way back; the
// file is written only once the transaction takes the change, so while
// another operator's change waits the answer is 409 and nothing is
// written.
func (g *general) writeFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if g.refuseSecretFile(w, r, id, "save") {
		return
	}
	content := jsreq.Prop(jsreq.Body(r), "content")
	var written *advancedconfig.Written
	var pending *restart.Public
	var err error
	if needs, known := g.files.RequiresRestart(id); known && needs != "none" {
		pending, err = g.d.Restart.RegisterChangeAfter(kit.UserID(r), "advanced:"+id, func() (restart.Change, error) {
			var writeErr error
			if written, writeErr = g.files.WriteFile(id, content); writeErr != nil {
				return restart.Change{}, writeErr
			}
			var backup any
			if written.BackupPath != nil {
				backup = *written.BackupPath
			}
			return restart.Change{
				Key:      "advanced:" + written.ID,
				Label:    kit.T(r, "settings.advanced_file_"+written.ID, nil),
				Rollback: goapi.NewObject("type", "advanced-file", "fileId", written.ID, "backupPath", backup, "created", written.Created),
			}, nil
		})
	} else {
		written, err = g.files.WriteFile(id, content)
	}
	if err == nil {
		details := "Saved advanced config: " + written.Path
		if written.BackupPath != nil && *written.BackupPath != "" {
			details += " (backup: " + *written.BackupPath + ")"
		}
		err = g.d.LogAction(r, "advanced_config_saved", details)
	}
	if err != nil {
		if !refuseFile(w, r, err) {
			status := statusOf(err)
			if status == http.StatusInternalServerError {
				g.log.Error("Write advanced config file error:", err)
			}
			kit.Fail(w, r, status, messageOr(err, kit.T(r, "errors.server_error", nil)))
		}
		return
	}
	kit.JSON(w, r, http.StatusOK, writtenAnswer{
		Success:         true,
		Data:            writtenData{Written: *written, RestartRequired: pending},
		Message:         kit.T(r, "settings.advanced_saved", nil),
		RestartRequired: pending,
	})
}
