package settings

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

// FuzzUploadForms reads arbitrary multipart bodies the way the three
// upload routes do (readUpload, then the text fields as JavaScript values,
// the background target and the font family): no panic, a refusal is 400
// with a reason, a file that passes is within the limit and of an accepted
// type, the fields always read as JSON, and the only error of the target
// and the family is JavaScript's for an object that cannot be made text.
func FuzzUploadForms(f *testing.F) {
	part := func(headers, content string) string { return "--B\r\n" + headers + "\r\n\r\n" + content + "\r\n" }
	file := func(field, name, contentType, content string) string {
		return part(`Content-Disposition: form-data; name="`+field+`"; filename="`+name+`"`+"\r\nContent-Type: "+contentType, content)
	}
	field := func(name, value string) string { return part(`Content-Disposition: form-data; name="`+name+`"`, value) }
	for i, s := range []string{
		file("logo", "a.png", "image/png", "x") + "--B--\r\n",
		field("target", " bg_image_url ") + file("background", "w.JPG", "image/jpeg", "x") + "--B--\r\n",
		field("target[toString]", "x") + file("background", "w.jpg", "image/jpeg", "x") + "--B--\r\n",
		field("family", "  A Font ") + field("family", "B") + file("font", "f.ttf", "font/ttf", "x") + "--B--\r\n",
		field("family[a][b]", "c") + file("font", "f.woff2", "application/octet-stream", "x") + "--B--\r\n",
		file("logo", "a.png", "image/png", strings.Repeat("x", 65)) + "--B--\r\n",
		file("logo", "..", "image/png", "x") + "--B--\r\n",
		file("font", "x.png", "image/png", "x") + "--B--\r\n",
		"--B\r\n", "", "--B--\r\n",
	} {
		f.Add([]byte(s), uint8(i))
	}
	const limit = 64
	f.Fuzz(func(t *testing.T, data []byte, which uint8) {
		route := []struct {
			field  string
			accept func(*middleware.UploadedFile) error
		}{{"logo", acceptImage}, {"background", acceptImage}, {"font", acceptFont}}[int(which)%3]
		req := httptest.NewRequest("POST", "/api/settings/branding/upload", bytes.NewReader(data))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=B")
		rec := httptest.NewRecorder()
		up, ok := readUpload(rec, req, route.field, limit, "too large", route.accept)
		if !ok {
			var answer struct {
				Success bool   `json:"success"`
				Error   string `json:"error"`
			}
			if rec.Code != http.StatusBadRequest || json.Unmarshal(rec.Body.Bytes(), &answer) != nil || answer.Success || answer.Error == "" {
				t.Fatalf("refusal: %d %s", rec.Code, rec.Body.String())
			}
			return
		}
		if rec.Body.Len() != 0 || up.File == nil || up.File.Size > limit || int64(len(up.File.Buffer)) != up.File.Size || up.File.FieldName != route.field {
			t.Fatalf("taken: %+v, answer %s", up.File, rec.Body.String())
		}
		if route.accept(up.File) != nil {
			t.Fatalf("a file of a refused type was taken: %q %q", up.File.OriginalName, up.File.MIMEType)
		}
		form, err := fields(up)
		if err != nil {
			t.Fatalf("fields: %v", err)
		}
		for _, value := range []any{branding.Field(form, "target"), branding.Field(form, "family")} {
			if _, err := jsText(value); err != nil && branding.Message(err) != "Cannot convert object to primitive value" {
				t.Fatalf("text of %s: %v", branding.Stringify(value), err)
			}
		}
		if _, err := branding.FontUploadFamily(branding.Field(form, "family"), up.File.OriginalName); err != nil && branding.Message(err) != "Cannot convert object to primitive value" {
			t.Fatalf("font family: %v", err)
		}
	})
}
