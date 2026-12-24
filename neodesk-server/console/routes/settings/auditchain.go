package settings

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// retentionAnswer is the retention of the audit log and the server events.
type retentionAnswer struct {
	// Days is how long entries are kept; 0 keeps them until someone
	// deletes them.
	Days        int `json:"days"`
	DefaultDays int `json:"default_days"`
	MaxDays     int `json:"max_days"`
}

func retentionOf(days int) retentionAnswer {
	return retentionAnswer{Days: days, DefaultDays: auditlog.DefaultRetentionDays, MaxDays: auditlog.MaxRetentionDays}
}

// getAuditRetention answers GET /api/settings/audit/retention: the days
// the audit log and the server events are kept.
func (g *general) getAuditRetention(w http.ResponseWriter, r *http.Request) {
	kit.OK(w, r, retentionOf(auditlog.RetentionDays(r.Context(), g.d.Store)))
}

// setAuditRetention answers PUT /api/settings/audit/retention with
// {days}: a whole number from 0 (keep until deleted) to 3650. The hourly
// clean-up deletes what is older; the audit log's hash chain stays
// checkable.
func (g *general) setAuditRetention(w http.ResponseWriter, r *http.Request) {
	given := jsreq.Prop(jsreq.Body(r), "days")
	n, ok := wholeNumber(given)
	if given == nil || !ok || n < 0 || n > auditlog.MaxRetentionDays {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.enter_days_whole_number_from_0", nil), "invalid_days")
		return
	}
	days := int(n)
	before := auditlog.RetentionDays(r.Context(), g.d.Store)
	if err := auditlog.SetRetentionDays(r.Context(), g.d.Store, days); err != nil {
		g.serverError(w, r, "Set audit retention error", err)
		return
	}
	if before != days {
		if err := g.d.LogAction(r, "audit_retention_changed", "Audit log and server events kept for "+retentionText(before)+", now "+retentionText(days)); err != nil {
			g.serverError(w, r, "Set audit retention error", err)
			return
		}
	}
	kit.OK(w, r, retentionOf(days))
}

func retentionText(days int) string {
	if days == 0 {
		return "until deleted"
	}
	return strconv.Itoa(days) + " days"
}

// verifyAudit answers POST /api/settings/audit/verify: it seals what
// waits to be sealed and walks the audit log's hash chain. A whole chain
// answers 200 with the report; a broken one 409 with the report and the
// first entry that doesn't fit (code audit_chain_broken), so a script's
// exit status tells. Each check writes an audit entry with its result.
func (g *general) verifyAudit(w http.ResponseWriter, r *http.Request) {
	// The check counts every entry and names the one that is broken
	view, ok := g.auditView(w, r)
	if !ok {
		return
	}
	if view.Limited() {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "errors.audit_verify_limited", nil), "audit_verify_limited")
		return
	}
	rep, err := auditlog.Verify(r.Context(), g.d.Store)
	if errors.Is(err, auditlog.ErrNotChained) {
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "api_errors.audit_log_server_has_no_hash", nil))
		return
	}
	if err != nil {
		g.serverError(w, r, "Verify audit log error", err)
		return
	}
	details := "Hash chain checked: " + strconv.FormatInt(rep.Checked, 10) + " entries"
	if !rep.OK {
		details += ", broken at chain number " + strconv.FormatInt(rep.Problem.Seq, 10) + " (" + rep.Problem.Reason + ")"
		if err := g.d.LogAction(r, "audit_chain_broken", details); err != nil {
			g.log.Error("Write broken audit chain entry:", err)
		}
		kit.JSON(w, r, http.StatusConflict, map[string]any{"success": false, "error": rep.Problem.Message, "code": "audit_chain_broken", "data": rep})
		return
	}
	_ = g.d.LogAction(r, "audit_verified", details+", whole up to chain number "+strconv.FormatInt(rep.Head.Seq, 10))
	kit.OK(w, r, rep)
}
