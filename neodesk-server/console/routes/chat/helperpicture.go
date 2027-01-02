package chat

import (
	"net/http"
	"slices"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/avatars"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
)

// helperPicture answers GET /api/chat/device/helper/picture for a
// device's chat window: the profile picture of the account that took the
// device's conversation, which the helper frame names by its version.
// Without a helper, or when the helper has no picture, it is 404. The
// picture is the console's stored copy, served like
// GET /api/users/{id}/avatar: an ETag of its version, and headers that
// keep it a picture.
func (h *handlers) helperPicture(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Cache-Control", "private, no-cache")
	if h.helper == nil || h.avatarStore == nil {
		kit.Fail(w, r, http.StatusNotFound, "not_found")
		return
	}
	assignee, err := h.helper(r.Context(), kit.Device(r).DeviceID)
	if err != nil || assignee == 0 {
		kit.Fail(w, r, http.StatusNotFound, "not_found")
		return
	}
	pic, err := h.avatarStore.GetAvatar(r.Context(), assignee)
	if err != nil {
		h.errors.ServerError(w, r, err, http.StatusInternalServerError)
		return
	}
	if pic == nil || len(pic.Data) == 0 || !avatars.Servable(pic.MimeType) {
		kit.Fail(w, r, http.StatusNotFound, "not_found")
		return
	}
	etag := `"` + pic.Version + `"`
	cached := slices.ContainsFunc(strings.Split(r.Header.Get("If-None-Match"), ","), func(sent string) bool {
		return strings.TrimPrefix(strings.TrimSpace(sent), "W/") == etag
	})
	avatars.Send(w, r, etag, pic.MimeType, pic.Data, cached)
}
