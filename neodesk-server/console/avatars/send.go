package avatars

import (
	"net/http"
	"strconv"
)

// Servable reports the picture types the console sends.
func Servable(mimeType string) bool {
	_, ok := Extensions[mimeType]
	return ok
}

// Send answers with a stored picture: its ETag, headers that keep a
// browser from reading the bytes as anything but a picture, 304 when the
// browser has it (cached), and no body for HEAD. The caller sets
// Cache-Control.
func Send(w http.ResponseWriter, r *http.Request, etag, mimeType string, data []byte, cached bool) {
	header := w.Header()
	header.Set("ETag", etag)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "default-src 'none'")
	header.Set("Content-Disposition", "inline")
	if cached {
		// No Content-Type: the HTTP server takes it off every 304
		w.WriteHeader(http.StatusNotModified)
		return
	}
	header.Set("Content-Type", mimeType)
	header.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
