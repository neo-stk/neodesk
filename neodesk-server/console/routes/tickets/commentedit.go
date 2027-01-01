package tickets

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// The actions on a comment in the integrations' events and their audit
// entries.
const (
	commentEdited  = "edited"
	commentDeleted = "deleted"
)

// ownComment reads the comment the address names, of the ticket it names,
// for a change by its author. It answers 404 for a ticket the account may
// not read and for a comment that is not there or belongs to another
// ticket, 403 for a comment the signed-in account did not write (a
// computer's comment, another staff member's, also for an admin), and
// reports nil then.
func (h *handlers) ownComment(w http.ResponseWriter, r *http.Request, doing string) (*ticket, *storedComment) {
	t, err := h.ticketOf(r)
	if err != nil {
		kit.InternalError(w, r, h.log, doing, err)
		return nil, nil
	}
	if t == nil {
		kit.FailText(w, r, http.StatusNotFound, "Ticket not found")
		return nil, nil
	}
	var c *storedComment
	if cid, ok := ticketID(r, "cid"); ok {
		if c, err = commentByID(r.Context(), h.db, cid); err != nil {
			kit.InternalError(w, r, h.log, doing, err)
			return nil, nil
		}
	}
	if c == nil || number(c.TicketID) != number(t.ID) {
		kit.FailText(w, r, http.StatusNotFound, "Comment not found")
		return nil, nil
	}
	if c.From != sourceStaff || c.Author != kit.User(r).Username {
		kit.FailText(w, r, http.StatusForbidden, "Only the author can change a comment")
		return nil, nil
	}
	return t, c
}

// editComment answers PATCH /api/tickets/{id}/comments/{cid} with the body
// {body}: the author's new text, trimmed and not empty, as for a new
// comment. Whether the comment is internal stays as it is. The old text
// is not kept.
func (h *handlers) editComment(w http.ResponseWriter, r *http.Request) {
	t, c := h.ownComment(w, r, "Comment edit error")
	if c == nil {
		return
	}
	content, ok := text(jsbind.Of(kit.Body(r).Get("body")))
	if !ok {
		kit.FailText(w, r, http.StatusBadRequest, "Comment body is required")
		return
	}
	if err := editComment(r.Context(), h.db, c.ID.Value(), t.id(), content); err != nil {
		kit.InternalError(w, r, h.log, "Comment edit error", err)
		return
	}
	h.commentChanged(r, t, c, commentEdited, map[string]any{"author": c.Author, "body": content})
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}

// deleteComment answers DELETE /api/tickets/{id}/comments/{cid}: the
// author's comment goes, without a copy of its text. Staff comments have
// no files (only a computer's comments do), so nothing else goes.
func (h *handlers) deleteComment(w http.ResponseWriter, r *http.Request) {
	t, c := h.ownComment(w, r, "Comment delete error")
	if c == nil {
		return
	}
	if err := deleteComment(r.Context(), h.db, c.ID.Value(), t.id()); err != nil {
		kit.InternalError(w, r, h.log, "Comment delete error", err)
		return
	}
	h.commentChanged(r, t, c, commentDeleted, nil)
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}

// commentChanged tells everyone else of an edited or deleted comment: the
// computer of a computer's ticket when the comment was public, the audit
// log (who, which comment, which ticket; never the text) and the
// integrations (ticket.changed with the comment's id, the action and
// whether it is internal; an edit also its author and new text).
func (h *handlers) commentChanged(r *http.Request, t *ticket, c *storedComment, action string, extra map[string]any) {
	internal := c.IsInternal.True()
	if !internal && t.fromDevice() {
		h.tellDevice(r, t, t.Status.String)
	}
	details := "Ticket #" + number(t.ID) + ": comment #" + number(c.ID)
	if action == commentDeleted {
		h.audit(kit.ForDevice(r, t.DeviceID.String), "ticket_comment_deleted", details)
	} else {
		h.audit(kit.ForDevice(r, t.DeviceID.String), "ticket_comment_edited", details)
	}
	comment := map[string]any{"id": number(c.ID), "action": action, "internal": internal}
	for k, v := range extra {
		comment[k] = v
	}
	h.emit(r, integrations.TicketChanged, t.id(), originConsole, map[string]any{"changed": []string{"comments"}, "comment": comment})
	h.log.Info("#" + number(t.ID) + " comment #" + number(c.ID) + " " + action + " by " + kit.User(r).Username)
}
