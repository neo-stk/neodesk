package settingsbackup

import (
	"context"
	"errors"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"net/http"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/renamed"
)

// stats answers GET /api/settings/backup/stats: what a full backup would
// hold.
func (h *handlers) stats(w http.ResponseWriter, r *http.Request) {
	kit.OK(w, r, h.backups.FullBackupStats(r.Context()))
}

// download answers GET /api/settings/backup with the full backup as a
// .tar.gz file, or with ?format=json the settings snapshot.
func (h *handlers) download(w http.ResponseWriter, r *http.Request) {
	format, _ := jsreq.Query(r, "format").(string)
	if r.Method == http.MethodHead {
		contentType := "application/gzip"
		if format == "json" {
			contentType = "application/json; charset=utf-8"
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		return
	}
	ctx := r.Context()
	if format == "json" {
		snapshot, err := h.backups.CreateBackup(ctx)
		if err != nil {
			h.log.Error("Backup download error:", err)
			h.serverError(w, r)
			return
		}
		text, err := backup.SnapshotJSON(snapshot)
		if err != nil {
			h.log.Error("Backup download error:", err)
			h.serverError(w, r)
			return
		}
		filename := "neodesk-config-" + store10(snapshot) + ".json"
		size := humanize.System(time.UTC).Bytes(int64(len(text)))
		if err := h.d.LogAction(r, "backup_downloaded", "Config snapshot downloaded ("+size+")"); err != nil {
			h.log.Error("Backup download error:", err)
			h.serverError(w, r)
			return
		}
		// res.send, not res.json: the old console did not compress it.
		w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
		httpx.WriteBody(w, r, http.StatusOK, "application/json; charset=utf-8", text)
		return
	}

	archive, filename, err := h.backups.CreateFullBackup(ctx)
	if err != nil {
		h.log.Error("Backup download error:", err)
		var incomplete *backup.IncompleteError
		if errors.As(err, &incomplete) {
			kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "backups_page.incomplete_download",
				kit.Vars("missing", MissingText(r, incomplete.Missing), "button", kit.T(r, "settings.backup_tab.run_now", nil))))
			return
		}
		kit.Fail(w, r, http.StatusInternalServerError, errText(err))
		return
	}
	size := humanize.System(time.UTC).Bytes(int64(len(archive)))
	if err := h.d.LogAction(r, "backup_downloaded", "Full backup downloaded ("+size+")"); err != nil {
		h.log.Error("Backup download error:", err)
		h.serverError(w, r)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	httpx.WriteBody(w, r, http.StatusOK, "application/gzip", archive)
}

// tableTexts are the words the console has for the tables that matter most.
var tableTexts = map[string]string{"users": "backup.stat_users", "peers": "nav.devices", "audit_log": "auditforward.group_audit", "chat_messages": "backups_page.table_chat",
	"tickets": "nav.tickets", "ticket_comments": "backups_page.table_ticket_comments", "ticket_attachments": "backups_page.table_ticket_files",
	"panel_sessions": "backups_page.table_sign_ins", "client_sessions": "backups_page.table_app_sign_ins", "address_books": "nav.address_books",
	"alert_history": "reports.alerts", "help_requests": "nav.help_requests", "saved_reports": "reports.saved",
}

// TableLabel is the console's word for a table in the language of r, "" for
// a table without one.
func TableLabel(r *http.Request, table string) string {
	if key := tableTexts[table]; key != "" {
		return kit.T(r, key, nil)
	}
	return ""
}

// MissingText lists what a backup could not read, and why, in the
// language of r.
func MissingText(r *http.Request, missing []backup.Missing) string {
	items := make([]string, len(missing))
	for i, m := range missing {
		items[i] = m.Name() + ": " + m.Reason
		if label := TableLabel(r, m.Table); label != "" {
			items[i] = label + " (" + m.Table + "): " + m.Reason
		}
	}
	return strings.Join(items, "; ")
}

// store10 is the date of the snapshot: new Date().toISOString().slice(0, 10).
func store10(snapshot *goapi.Object) string {
	created := snapshot.Str("_created")
	if len(created) < 10 {
		return created
	}
	return created[:10]
}

// restoreTimeout bounds a restore once its upload is in.
const restoreTimeout = 30 * time.Minute

// upload reads the backup file of a multipart request, in the field
// "backup"; ok is false when it answered the request. archive says that the
// file is gzip, a full backup.
func (h *handlers) upload(w http.ResponseWriter, r *http.Request) (upload *middleware.Upload, archive, ok bool) {
	upload, err := middleware.ParseUpload(r, middleware.UploadOptions{Field: "backup", MaxFileSize: maxUpload})
	if err != nil {
		// A file over the limit or in another field is the browser's
		// mistake, not the server's: 400 with what to change
		switch middleware.UploadErrorCode(err) {
		case "":
			h.d.WebUI.ServerError(w, r, err, 0)
		case middleware.UploadFileTooLarge:
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "customfields.err_import_too_large", kit.Vars("size", humanize.System(time.UTC).Bytes(maxUpload))))
		case middleware.UploadUnexpectedFile:
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "backup.no_file", nil))
		default:
			kit.Fail(w, r, http.StatusBadRequest, err.Error())
		}
		return nil, false, false
	}
	if upload.File == nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "backup.no_file", nil))
		return nil, false, false
	}
	if refused := renamed.Refusal(renamed.Backup, func(name string) bool {
		return upload.Fields.Get(name).Kind() != middleware.KindUndefined
	}); refused != "" {
		kit.Fail(w, r, http.StatusBadRequest, refused)
		return nil, false, false
	}
	buf := upload.File.Buffer
	archive = len(buf) > 2 && buf[0] == 0x1f && buf[1] == 0x8b
	if name := strings.ToLower(upload.File.OriginalName); !archive && (strings.HasSuffix(name, ".gz") || strings.HasSuffix(name, ".tgz")) {
		// named as an archive, but no gzip file: reading it as a settings
		// file would answer "not valid JSON" (BUGS L408)
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "settings.backup_tab.not_archive", nil))
		return nil, false, false
	}
	return upload, archive, true
}

// checkRestore answers POST /api/settings/restore/check: what a full backup
// lacks. It takes the file as the restore does and changes nothing.
func (h *handlers) checkRestore(w http.ResponseWriter, r *http.Request) {
	upload, archive, ok := h.upload(w, r)
	if !ok {
		return
	}
	if !archive {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "settings.backup_tab.not_archive", nil))
		return
	}
	gaps, err := h.backups.ArchiveGaps(r.Context(), upload.File.Buffer)
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, errText(err))
		return
	}
	data := branding.NewObject()
	setGaps(data, gaps)
	writeData(w, r, branding.Stringify(data))
}

// restore answers POST /api/settings/restore: a multipart upload with the
// file in "backup" and the parts to restore as text fields. A gzip file
// is a full backup (restore_database and restore_uploads default to on,
// restore_secrets, restore_env and restore_go_db to off); anything else is
// read as a settings snapshot (restore_users defaults to off, the other
// parts to on). A full backup without the accounts needs
// allow_missing_accounts=true to restore the database.
func (h *handlers) restore(w http.ResponseWriter, r *http.Request) {
	upload, archive, ok := h.upload(w, r)
	if !ok {
		return
	}
	buf := upload.File.Buffer
	notFalse := func(name string) bool {
		s, ok := upload.Fields.Get(name).Str()
		return !ok || s != "false"
	}
	isTrue := func(name string) bool {
		s, ok := upload.Fields.Get(name).Str()
		return ok && s == "true"
	}
	// The restore runs to its end when the browser goes away (a closed
	// tab, a proxy's read timeout), with a deadline of its own: cut between
	// two parts, or between two tables on SQLite, it would leave a mix of
	// the archive and the old data. The audit entry is written on the same
	// context.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), restoreTimeout)
	defer cancel()
	r = r.WithContext(ctx)

	if archive {
		opts := backup.RestoreOptions{
			Database: notFalse("restore_database"),
			Uploads:  notFalse("restore_uploads"),
			Secrets:  isTrue("restore_secrets"),
			Env:      isTrue("restore_env"),
			GoDB:     isTrue("restore_go_db"),
			Account:  kit.ActorID(r),

			WithoutAccounts: isTrue("allow_missing_accounts"),
		}
		// Only the tables a repair emptied: the rest of the database stays,
		// and of the other parts comes back what is asked for
		var filled []string
		var tables []filledView
		var warnings []string
		if isTrue("restore_emptied") {
			res, ok := h.fillEmptied(w, r, buf)
			if !ok {
				return
			}
			filled, tables = filledTables(r, res)
			warnings = append([]string{}, res.Warnings...)
			opts.Database, opts.GoDB, opts.Uploads = false, false, isTrue("restore_uploads")
			if !opts.Uploads && !opts.Secrets && !opts.Env {
				kit.OK(w, r, filledAnswer{Type: "emptied", Restored: filled, Skipped: []string{}, Warnings: warnings, Filled: tables})
				return
			}
		}
		result, err := h.backups.RestoreFullBackup(ctx, buf, opts)
		if errors.Is(err, backup.ErrNoAccounts) {
			kit.FailCode(w, r, http.StatusConflict, kit.T(r, "backups_page.restore_no_accounts", nil), "accounts_missing")
			return
		}
		if err != nil {
			kit.Fail(w, r, http.StatusBadRequest, errText(err))
			return
		}
		details := "Full restore | Restored: " + strings.Join(result.Restored, ", ") + " | Skipped: " + strings.Join(result.Skipped, ", ")
		if len(result.Missing) > 0 {
			details += " | Not in the backup: " + strings.Join(result.Missing, ", ")
		}
		h.audit(r, details+accessNote(result.Access))
		data := branding.NewObject()
		data.Set("type", "full")
		data.Set("restored", strings2any(append(filled, result.Restored...)))
		data.Set("skipped", strings2any(result.Skipped))
		data.Set("warnings", strings2any(append(warnings, result.Warnings...)))
		if tables != nil {
			data.Set("filled", filledList(tables))
		}
		data.Set("requires_restart", result.RequiresRestart)
		setAccess(data, result.Access)
		if len(result.Missing) > 0 {
			setGaps(data, result.Gaps)
		}
		writeData(w, r, branding.Stringify(data))
		return
	}

	parsed, err := branding.ParseJSON(buf)
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "backup.invalid_json", nil))
		return
	}
	valid, errs := backup.ValidateBackup(parsed)
	if !valid {
		kit.Fail(w, r, http.StatusBadRequest, strings.Join(errs, "; "))
		return
	}
	result := h.backups.RestoreBackup(ctx, parsed, backup.SnapshotOptions{
		Settings:     notFalse("restore_settings"),
		Branding:     notFalse("restore_branding"),
		Users:        isTrue("restore_users"),
		Folders:      notFalse("restore_folders"),
		Groups:       notFalse("restore_groups"),
		AddressBooks: notFalse("restore_address_books"),
		Account:      kit.ActorID(r),
	})
	h.audit(r, "Config restore | Restored: "+strings.Join(result.Restored, ", ")+" | Skipped: "+strings.Join(result.Skipped, ", ")+accessNote(result.Access))
	data := branding.NewObject()
	data.Set("type", "config")
	data.Set("restored", strings2any(result.Restored))
	data.Set("skipped", strings2any(result.Skipped))
	data.Set("warnings", strings2any(result.Warnings))
	data.Set("backed_up_at", backupTime(member(parsed, "_created")))
	data.Set("backup_version", member(parsed, "_console_version"))
	setAccess(data, result.Access)
	writeData(w, r, branding.Stringify(data))
}

// setAccess puts what a restore did with the access into its answer:
// signed_out, whether every sign-in ended; compared, whether the backup was
// made on this server, so that what was revoked, disabled or used since
// stays so; accounts_back, the accounts that had been deleted here and are
// back, disabled; accounts_back_enabled, the same when they can sign in, as
// no administrator is left who could enable them; org_accounts_back, those of
// organizations, which are back without a password.
func setAccess(data *branding.Object, access backup.AccessResult) {
	data.Set("signed_out", access.SignedOut)
	if access.SignedOut {
		data.Set("compared", access.Compared)
		data.Set("accounts_back", strings2any(access.Back))
		data.Set("accounts_back_enabled", strings2any(access.BackOn))
		data.Set("org_accounts_back", strings2any(access.OrgBack))
	}
}

// accessNote is setAccess for the audit entry.
func accessNote(access backup.AccessResult) string {
	note := ""
	if access.SignedOut {
		note = " | Everyone signed out"
	}
	if len(access.Back) > 0 {
		note += " | Accounts back, disabled: " + strings.Join(access.Back, ", ")
	}
	if len(access.BackOn) > 0 {
		note += " | Accounts back, enabled: " + strings.Join(access.BackOn, ", ")
	}
	if len(access.OrgBack) > 0 {
		note += " | Organization accounts back, without a password: " + strings.Join(access.OrgBack, ", ")
	}
	return note
}

// setGaps puts what a backup lacks into an answer.
func setGaps(data *branding.Object, g backup.Gaps) {
	data.Set("missing", strings2any(g.Missing))
	data.Set("incomplete", g.Incomplete)
}

// backupTime is the time a backup file says it was made as an API time,
// nil when it names none that reads as a time.
func backupTime(v any) any {
	if text, ok := v.(string); ok {
		if t, ok := httpx.ParseStoredTime(text); ok {
			return httpx.ISOTime(t)
		}
	}
	return nil
}

// audit writes the audit entry of a restore. The restore is done when it
// runs, so a failed entry is logged and the answer is still the result.
// A download is different: it is refused without its entry.
func (h *handlers) audit(r *http.Request, details string) {
	if err := h.d.LogAction(r, "backup_restored", details); err != nil {
		h.log.Error("Restore audit error:", err)
	}
}

// member is v[key], undefined when v has no such key.
func member(v any, key string) any {
	o, ok := v.(*branding.Object)
	if !ok {
		return branding.Undefined
	}
	value, has := o.Get(key)
	if !has {
		return branding.Undefined
	}
	return value
}

func strings2any(items []string) []any {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return out
}

// errText is err.message.
func errText(err error) string {
	var js *branding.Error
	if errors.As(err, &js) {
		return js.Message
	}
	return err.Error()
}
