package settings_test

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// pictures are small files of each picture type the branding uploads
// take, as the routes check an upload by its bytes.
var pictures = map[string][]byte{
	"image/png":     pngBytes,
	"image/jpeg":    []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00\xff\xd9"),
	"image/gif":     []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\xff\xff\xff\x00\x00\x00!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"),
	"image/webp":    []byte("RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00\x2f\x00\x00\x00\x10\x07\x10\x11\x11\x88\x88\xfe\x07\x00"),
	"image/svg+xml": []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 4 4"><rect width="4" height="4"/></svg>`),
}

// TestUploadsMustBeTheirPicture: a logo or background is stored only when
// its bytes are a picture of the type the client named. A text file, a
// page or a picture of another type sent as image/png (or any other
// picture type) is refused with 400, leaves no file and is not audited.
func TestUploadsMustBeTheirPicture(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin := w.As("admin")
		uploads := filepath.Join(w.DataDir, "uploads")
		routes := []struct{ path, field string }{
			{"/api/settings/branding/upload-logo", "logo"},
			{"/api/settings/branding/upload-background", "background"},
		}
		for _, route := range routes {
			for mimeType, content := range pictures {
				if route.field == "background" && mimeType == "image/svg+xml" {
					continue
				}
				res := upload(t, admin, route.path, part{field: route.field, name: "picture", contentType: mimeType, content: content})
				if res.Status != http.StatusOK {
					t.Errorf("%s, a %s: %d %s", route.path, mimeType, res.Status, res.Body)
				}
			}
		}
		before := files(t, uploads)
		auditBefore := len(w.AuditRows())
		wrong := []struct {
			what, mimeType string
			content        []byte
		}{
			{"text as PNG", "image/png", []byte("only text, no picture at all")},
			{"a page as PNG", "image/png", []byte("<!doctype html><script>alert(1)</script>")},
			{"empty as PNG", "image/png", nil},
			{"PNG as JPEG", "image/jpeg", pngBytes},
			{"PNG as GIF", "image/gif", pngBytes},
			{"PNG as WebP", "image/webp", pngBytes},
			{"PNG as SVG", "image/svg+xml", pngBytes},
			{"a page as SVG", "image/svg+xml", []byte("<html><body>not svg</body></html>")},
		}
		for _, route := range routes {
			for _, c := range wrong {
				if route.field == "background" && c.mimeType == "image/svg+xml" {
					continue
				}
				res := upload(t, admin, route.path, part{field: route.field, name: "picture.png", contentType: c.mimeType, content: c.content})
				if res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"Invalid file type"}` {
					t.Errorf("%s, %s: %d %s", route.path, c.what, res.Status, res.Body)
				}
			}
		}
		if got := files(t, uploads); strings.Join(got, ",") != strings.Join(before, ",") {
			t.Errorf("refused uploads left files: %v, before %v", got, before)
		}
		if rows := w.AuditRows(); len(rows) != auditBefore {
			t.Errorf("refused uploads were audited: %v", rows[auditBefore:])
		}
	})
}
