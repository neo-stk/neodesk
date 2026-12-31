package settings_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// part is one part of a multipart body: a text field when name is empty.
type part struct {
	field, name, contentType string
	content                  []byte
}

// form builds a multipart/form-data body. File names go out as bytes,
// each letter below 256 as one byte, the way a browser sends a name that
// the reader then takes as Latin-1.
func form(t *testing.T, parts ...part) (body, contentType string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, p := range parts {
		header := textproto.MIMEHeader{}
		disposition := `form-data; name="` + p.field + `"`
		if p.name != "" {
			raw := make([]byte, 0, len(p.name))
			for _, r := range p.name {
				if r > 0xff {
					t.Fatalf("file name %q has a letter beyond Latin-1", p.name)
				}
				raw = append(raw, byte(r))
			}
			escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(string(raw))
			disposition += `; filename="` + escaped + `"`
		}
		header.Set("Content-Disposition", disposition)
		if p.contentType != "" {
			header.Set("Content-Type", p.contentType)
		}
		pw, err := w.CreatePart(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pw.Write(p.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String(), w.FormDataContentType()
}

func upload(t *testing.T, a *routetest.Agent, path string, parts ...part) routetest.Answer {
	t.Helper()
	body, contentType := form(t, parts...)
	return a.Do("POST", path, body, "Content-Type", contentType)
}

var pngBytes, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==")

func files(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

var reLogoName = regexp.MustCompile(`^/uploads/(logo-[0-9a-f]{16}\.png)$`)

func TestUploadLogo(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin := w.As("admin")
		uploads := filepath.Join(w.DataDir, "uploads")
		res := upload(t, admin, "/api/settings/branding/upload-logo", part{field: "logo", name: "Logo.PNG", contentType: "image/png", content: pngBytes})
		m := reLogoName.FindStringSubmatch(decode(t, res.Body)["url"].(string))
		if res.Status != http.StatusOK || m == nil || keyOrder(t, res.Body) != "success,url" {
			t.Fatalf("upload: %d %s", res.Status, res.Body)
		}
		first := m[1]
		if stored, err := os.ReadFile(filepath.Join(uploads, first)); err != nil || !bytes.Equal(stored, pngBytes) {
			t.Errorf("stored file: %v", err)
		}
		if got := lastAudit(t, w); got != "branding_logo_upload|Uploaded logo: "+first+"|127.0.0.1|1" {
			t.Errorf("audit: %s", got)
		}
		// the settings are not changed by the upload; once they point to
		// the logo, the next upload removes it
		if got := w.Server.Deps().Branding.GetBranding().Text("logo_url"); got != "" {
			t.Errorf("logo_url after the upload: %q", got)
		}
		admin.Do("POST", "/api/settings/branding", `{"logo_url":"/uploads/`+first+`"}`)
		res = upload(t, admin, "/api/settings/branding/upload-logo", part{field: "logo", name: "second.gif", contentType: "image/gif", content: pictures["image/gif"]})
		if res.Status != http.StatusOK || !strings.HasSuffix(decode(t, res.Body)["url"].(string), ".gif") {
			t.Fatalf("second upload: %d %s", res.Status, res.Body)
		}
		if _, err := os.Stat(filepath.Join(uploads, first)); !os.IsNotExist(err) {
			t.Errorf("the logo before is still there: %v", err)
		}
		before := files(t, uploads)
		auditBefore := len(w.AuditRows())
		refusals := []struct {
			name  string
			parts []part
			want  string
		}{
			{"wrong type", []part{{field: "logo", name: "page.png", contentType: "text/html", content: pngBytes}}, "Invalid file type"},
			{"too large", []part{{field: "logo", name: "big.png", contentType: "image/png", content: bytes.Repeat([]byte("a"), branding.LogoMaxBytes+1)}}, "File too large (max 2 MB)"},
			{"no file", []part{{field: "note", content: []byte("x")}}, "No file provided"},
			{"other field", []part{{field: "picture", name: "a.png", contentType: "image/png", content: pngBytes}}, "Unexpected file field"},
			{"two files", []part{{field: "logo", name: "a.png", contentType: "image/png", content: pngBytes}, {field: "logo", name: "b.png", contentType: "image/png", content: pngBytes}}, "Unexpected file field"},
			{"dots", []part{{field: "logo", name: "..", contentType: "image/png", content: pngBytes}}, "No file provided"},
		}
		for _, c := range refusals {
			res := upload(t, admin, "/api/settings/branding/upload-logo", c.parts...)
			if res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"`+c.want+`"}` {
				t.Errorf("%s: %d %s", c.name, res.Status, res.Body)
			}
		}
		if res := admin.Do("POST", "/api/settings/branding/upload-logo", "{}"); res.Body != `{"success":false,"error":"No file provided"}` {
			t.Errorf("JSON: %s", res.Body)
		}
		if res := admin.Do("POST", "/api/settings/branding/upload-logo", "x", "Content-Type", "multipart/form-data"); res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"Multipart: Boundary not found"}` {
			t.Errorf("no boundary: %d %s", res.Status, res.Body)
		}
		if got := files(t, uploads); strings.Join(got, ",") != strings.Join(before, ",") {
			t.Errorf("refused uploads left files: %v, before %v", got, before)
		}
		if rows := w.AuditRows(); len(rows) != auditBefore {
			t.Errorf("refused uploads were audited: %v", rows[auditBefore:])
		}
		// exactly the limit is taken
		exact, _ := asPicture("image/webp", bytes.Repeat([]byte("a"), branding.LogoMaxBytes))
		res = upload(t, admin, "/api/settings/branding/upload-logo", part{field: "logo", name: "noext", contentType: "image/webp", content: exact})
		if res.Status != http.StatusOK || !strings.HasSuffix(decode(t, res.Body)["url"].(string), ".webp") {
			t.Errorf("exact size: %d %s", res.Status, res.Body)
		}
	})
}

// TestUploadsTakeTheExtensionOfTheirType: a logo or background is stored
// with the extension of the picture type it was accepted as, never with
// the one of the client's file name, so a page or a script sent as a
// picture is not served as one from /uploads/ (BUGS I9).
func TestUploadsTakeTheExtensionOfTheirType(t *testing.T) {
	db := storetest.Migrated(t)
	w := world(t, db)
	admin := w.As("admin")
	uploads := filepath.Join(w.DataDir, "uploads")
	for _, c := range []struct {
		path, field, name, contentType, ext string
	}{
		{"upload-logo", "logo", "x.html", "image/png", ".png"},
		{"upload-logo", "logo", "x.js", "image/svg+xml", ".svg"},
		{"upload-logo", "logo", "photo.JPEG", "image/jpeg", ".jpg"},
		{"upload-logo", "logo", "noext", "image/gif", ".gif"},
		{"upload-background", "background", "x.html", "image/jpeg", ".jpg"},
		{"upload-background", "background", "wall.php", "image/webp", ".webp"},
		{"upload-background", "background", "wall", "image/png", ".png"},
	} {
		res := upload(t, admin, "/api/settings/branding/"+c.path, part{field: c.field, name: c.name, contentType: c.contentType, content: pictures[c.contentType]})
		url, _ := decode(t, res.Body)["url"].(string)
		stored := strings.TrimPrefix(url, "/uploads/")
		if res.Status != http.StatusOK || !regexp.MustCompile(`^(logo|bg)-[0-9a-f]{16}\`+c.ext+`$`).MatchString(stored) {
			t.Errorf("%s %q as %s: %d %s, want a name ending in %s", c.path, c.name, c.contentType, res.Status, res.Body, c.ext)
			continue
		}
		if data, err := os.ReadFile(filepath.Join(uploads, stored)); err != nil || !bytes.Equal(data, pictures[c.contentType]) {
			t.Errorf("%s %q: the stored file %s: %v", c.path, c.name, stored, err)
		}
	}
	for _, name := range files(t, uploads) {
		if ext := filepath.Ext(name); ext == ".html" || ext == ".js" || ext == ".php" || ext == "" {
			t.Errorf("an upload is stored as %s", name)
		}
	}
}

func TestUploadBackground(t *testing.T) {
	db := storetest.Migrated(t)
	w := world(t, db)
	admin := w.As("admin")
	res := upload(t, admin, "/api/settings/branding/upload-background",
		part{field: "background", name: "wall.JPEG", contentType: "image/jpeg", content: pictures["image/jpeg"]}, part{field: "target", content: []byte(" login_bg_image_url ")})
	answer := decode(t, res.Body)
	url, _ := answer["url"].(string)
	if res.Status != http.StatusOK || keyOrder(t, res.Body) != "success,url,applied,data,revision" || answer["applied"] != true ||
		!regexp.MustCompile(`^/uploads/bg-[0-9a-f]{16}\.jpg$`).MatchString(url) {
		t.Fatalf("applied: %d %s", res.Status, res.Body)
	}
	data := answer["data"].(map[string]any)
	if data["login_bg_image_url"] != url || data["login_bg_type"] != "image" || answer["revision"] != w.Server.Deps().Branding.Revision() {
		t.Errorf("settings after the upload: %v %v", data["login_bg_image_url"], data["login_bg_type"])
	}
	name := strings.TrimPrefix(url, "/uploads/")
	if got := lastAudit(t, w); got != "branding_bg_upload|Uploaded and applied background: "+name+" (login_bg_image_url)|127.0.0.1|1" {
		t.Errorf("audit: %s", got)
	}
	// without a target the picture is only stored, for a Save after it
	for _, target := range []string{"", "  "} {
		parts := []part{{field: "background", name: "wall", contentType: "image/png", content: pngBytes}}
		if target != "" {
			parts = append(parts, part{field: "target", content: []byte(target)})
		}
		res := upload(t, admin, "/api/settings/branding/upload-background", parts...)
		answer := decode(t, res.Body)
		if res.Status != http.StatusOK || keyOrder(t, res.Body) != "success,url,applied,data" || answer["applied"] != false || answer["data"] != nil ||
			!strings.HasSuffix(answer["url"].(string), ".png") {
			t.Errorf("target %q: %d %s", target, res.Status, res.Body)
		}
		if got := lastAudit(t, w); !strings.HasPrefix(got, "branding_bg_upload|Uploaded background: bg-") {
			t.Errorf("target %q: audit %s", target, got)
		}
	}
	// any other target is refused before the picture is stored (#409),
	// also a name every object has (BUGS BR10)
	uploads := filepath.Join(w.DataDir, "uploads")
	before := files(t, uploads)
	auditBefore := len(w.AuditRows())
	for _, target := range []string{"logo_url", "bg_type", "nope", "constructor", "__proto__", "toString", "hasOwnProperty"} {
		res = upload(t, admin, "/api/settings/branding/upload-background",
			part{field: "target", content: []byte(target)}, part{field: "background", name: "w.png", contentType: "image/png", content: pngBytes})
		if res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"Invalid upload target"}` {
			t.Errorf("target %s: %d %s", target, res.Status, res.Body)
		}
	}
	if got := files(t, uploads); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Errorf("uploads with an unknown target left files: %v, before %v", got, before)
	}
	if rows := w.AuditRows(); len(rows) != auditBefore {
		t.Errorf("uploads with an unknown target were audited: %v", rows[auditBefore:])
	}
	if res := upload(t, admin, "/api/settings/branding/upload-background", part{field: "background", name: "big.jpg", contentType: "image/jpeg", content: bytes.Repeat([]byte("a"), branding.BackgroundMaxBytes+1)}); res.Body != `{"success":false,"error":"File too large (max 8 MB)"}` {
		t.Errorf("too large: %d %s", res.Status, res.Body)
	}
	if res := upload(t, admin, "/api/settings/branding/upload-background", part{field: "background", name: "a.bmp", contentType: "image/bmp", content: pngBytes}); res.Body != `{"success":false,"error":"Invalid file type"}` {
		t.Errorf("bmp: %d %s", res.Status, res.Body)
	}
}

// A target that cannot be made text leaves the old console's request
// without an answer (BUGS BR15). Go answers 500 before the picture is
// stored.
func TestUploadBackgroundTargetWithoutText(t *testing.T) {
	db := storetest.Migrated(t)
	w := world(t, db)
	admin := w.As("admin")
	res := upload(t, admin, "/api/settings/branding/upload-background",
		part{field: "target[toString]", content: []byte("x")}, part{field: "background", name: "w.png", contentType: "image/png", content: pngBytes})
	if res.Status != http.StatusInternalServerError {
		t.Errorf("target without text: %d %s", res.Status, res.Body)
	}
	if got := files(t, filepath.Join(w.DataDir, "uploads")); len(got) != 0 {
		t.Errorf("uploads: %v", got)
	}
	// a list is its items joined by commas, which is no target
	res = upload(t, admin, "/api/settings/branding/upload-background",
		part{field: "target", content: []byte("bg_image_url")}, part{field: "target", content: []byte("x")}, part{field: "background", name: "w.png", contentType: "image/png", content: pngBytes})
	if res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"Invalid upload target"}` {
		t.Errorf("a list: %d %s", res.Status, res.Body)
	}
}

func TestUploadFont(t *testing.T) {
	db := storetest.Migrated(t)
	w := world(t, db)
	admin := w.As("admin")
	fonts, tmp := w.Server.Deps().Config.FontsDir, w.Server.Deps().Config.TempDir
	// a font is stored by what its first bytes are (BUGS BR4)
	font, woff2 := []byte("\x00\x01\x00\x00 a TrueType font"), []byte("wOF2 a WOFF2 font")
	res := upload(t, admin, "/api/settings/fonts/upload", part{field: "family", content: []byte("  My Font  ")}, part{field: "font", name: "file.TTF", contentType: "application/octet-stream", content: font})
	if res.Body != `{"success":true,"data":{"family":"My Font","safe_name":"my-font","css_path":"/fonts/my-font/font.css","downloaded":true}}` {
		t.Fatalf("upload: %d %s", res.Status, res.Body)
	}
	if got := strings.Join(files(t, filepath.Join(fonts, "my-font")), ","); got != "font.css,meta.json,my-font.ttf" {
		t.Errorf("font folder: %s", got)
	}
	if stored, _ := os.ReadFile(filepath.Join(fonts, "my-font", "my-font.ttf")); !bytes.Equal(stored, font) {
		t.Errorf("stored font: %q", stored)
	}
	if got := lastAudit(t, w); got != "font_upload|Uploaded font: My Font|127.0.0.1|1" {
		t.Errorf("audit: %s", got)
	}
	if left := files(t, tmp); len(left) != 0 {
		t.Errorf("temporary files: %v", left)
	}
	// without a family the file name names the font; a woff2 by type
	res = upload(t, admin, "/api/settings/fonts/upload", part{field: "font", name: "Other Face.bin", contentType: "font/woff2", content: woff2})
	if !strings.Contains(res.Body, `"family":"Other Face","safe_name":"other-face"`) {
		t.Errorf("by type: %d %s", res.Status, res.Body)
	}
	if got := lastAudit(t, w); got != "font_upload|Uploaded font: Other Face|127.0.0.1|1" {
		t.Errorf("audit: %s", got)
	}
	if got := strings.Join(files(t, filepath.Join(fonts, "other-face")), ","); got != "font.css,meta.json,other-face-400.woff2" {
		t.Errorf("woff2 folder: %s", got)
	}
	auditBefore := len(w.AuditRows())
	for _, c := range []struct {
		name  string
		parts []part
		want  string
	}{
		{"wrong type", []part{{field: "font", name: "x.png", contentType: "image/png", content: font}}, "Invalid font file type"},
		{"text named like a font", []part{{field: "family", content: []byte("Text")}, {field: "font", name: "x.ttf", contentType: "font/ttf", content: []byte("not a font at all")}}, "Invalid font file type"},
		{"a page named like a font", []part{{field: "font", name: "page.woff2", contentType: "font/woff2", content: []byte("<!doctype html><script>alert(1)</script>")}}, "Invalid font file type"},
		{"too large", []part{{field: "font", name: "x.ttf", contentType: "font/ttf", content: bytes.Repeat([]byte("a"), branding.FontMaxBytes+1)}}, "File too large (max 5 MB)"},
		{"no file", []part{{field: "family", content: []byte("x")}}, "No file provided"},
		{"family without text", []part{{field: "family[toString]", content: []byte("x")}, {field: "font", name: "x.ttf", contentType: "font/ttf", content: font}}, "Cannot convert object to primitive value"},
		{"family without letters", []part{{field: "family", content: []byte("你好")}, {field: "font", name: "x.ttf", contentType: "font/ttf", content: font}}, "Invalid font family name"},
	} {
		res := upload(t, admin, "/api/settings/fonts/upload", c.parts...)
		if res.Status != http.StatusBadRequest || res.Body != `{"success":false,"error":"`+c.want+`"}` {
			t.Errorf("%s: %d %s", c.name, res.Status, res.Body)
		}
	}
	if rows := w.AuditRows(); len(rows) != auditBefore {
		t.Errorf("refused uploads were audited: %v", rows[auditBefore:])
	}
	// a refused name leaves no temporary file (BUGS BR3), and a file
	// that is no font no folder
	if left := files(t, tmp); len(left) != 0 {
		t.Errorf("temporary files after a refused name: %v", left)
	}
	if got := strings.Join(files(t, fonts), ","); got != "my-font,other-face" {
		t.Errorf("font folders after the refused uploads: %s", got)
	}
}

// The recorder of console/branding (its testdata/README.md) sent uploads
// through the Node routes and recorded multer's view of each request (the
// file name and type it handed the route), the answers, the audit entries
// and the uploads folder after each step. Here the same requests go through
// the Go routes, with the file name and type multer saw.
func TestUploadsLikeNode(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		// about 180 requests: more than the API limit of a window
		w := worldWith(t, db, map[string]string{"RATE_LIMIT_MAX": "100000"})
		admin := w.As("admin")
		ctx := context.Background()
		uploads := filepath.Join(w.DataDir, "uploads")
		fontsDir := w.Server.Deps().Config.FontsDir
		recorded := loadFiles(t)
		steps, _ := branding.Field(recorded, "uploads").([]any)
		if len(steps) < 150 {
			t.Fatalf("%d upload steps recorded", len(steps))
		}
		// the fonts the font steps of the recording left behind, which this
		// console does not have
		fontSteps, _ := branding.Field(recorded, "fonts").([]any)
		earlier := map[string]bool{}
		if len(fontSteps) > 0 {
			for _, line := range lines(branding.Field(fontSteps[len(fontSteps)-1], "fonts")) {
				folder, _, _ := strings.Cut(line, "/")
				earlier[folder] = true
			}
		}
		last := ""
		renames, inheritedTargets, fontsByBytes, fontsByUTF8Name := 0, 0, 0, 0
		// Node stored any bytes as a logo or background; the console only a
		// picture of the type named (#397). An upload whose bytes are none
		// goes out as a picture of that type of the same length, and the
		// folder shows the file with the bytes Node stored (standIns, by
		// the file's name). One that cannot become one (an empty file) is
		// refused, and its file is left out of the folders Node recorded
		// after it (phantoms).
		standIns := map[string]string{}
		var phantoms []string
		// the bytes of the last upload step
		var lastContent []byte
		refusedPictures := 0
		defer func() {
			if len(standIns) < 20 || refusedPictures < 1 {
				t.Errorf("%d uploads replayed as the picture they claim and %d refused as none, the recording has more (#397)", len(standIns), refusedPictures)
			}
			if fontsByUTF8Name < len(utf8NamedFonts) {
				t.Errorf("%d font uploads named outside ASCII, the recording has %d (BUGS M5)", fontsByUTF8Name, len(utf8NamedFonts))
			}
			if renames < 10 {
				t.Errorf("%d uploads stored under another name than Node's, the recording has more (BUGS I9)", renames)
			}
			if inheritedTargets < 3 {
				t.Errorf("%d background uploads name a target that is none, the recording has more (BUGS BR10, #409)", inheritedTargets)
			}
			if fontsByBytes < 10 {
				t.Errorf("%d font uploads are no font or named as another kind, the recording has more (BUGS BR4)", fontsByBytes)
			}
		}()
		for i, entry := range steps {
			step := branding.Field(entry, "step")
			get := func(key string) string { s, _ := branding.ToString(branding.Field(step, key)); return s }
			what := "step " + strconv.Itoa(i) + " " + clipText(branding.Stringify(step))
			auditBefore := len(w.AuditRows())
			status, body := 0, ""
			var renamed []string
			var byBytes *fontByBytes
			notAPicture := false
			utf8Named := ""
			switch get("op") {
			case "upload":
				var content []byte
				described := branding.Field(step, "content")
				if text, ok := branding.Field(described, "base64").(string); ok {
					content, _ = base64.StdEncoding.DecodeString(text)
				} else {
					size, _ := branding.Field(described, "size").(float64)
					fill, _ := branding.Field(described, "fill").(float64)
					content = bytes.Repeat([]byte{byte(fill)}, atDecimalLimit(get("kind"), int(size)))
				}
				route, field := map[string][2]string{
					"logo":       {"/api/settings/branding/upload-logo", "logo"},
					"background": {"/api/settings/branding/upload-background", "background"},
					"font":       {"/api/settings/fonts/upload", "font"},
				}[get("kind")][0], get("kind")
				var parts []part
				if fieldsObj, ok := branding.Field(step, "fields").(*branding.Object); ok {
					for _, key := range fieldsObj.Keys() {
						value, _ := fieldsObj.Get(key)
						text, _ := branding.ToString(value)
						parts = append(parts, part{field: key, content: []byte(text)})
					}
				}
				probe := branding.Field(entry, "probe")
				name, mimeType := "..", "image/png"
				if probe != branding.Undefined {
					name, _ = branding.ToString(branding.Field(probe, "originalname"))
					mimeType, _ = branding.ToString(branding.Field(probe, "mimetype"))
				}
				original := content
				lastContent = content
				if field != "font" && !branding.PictureMatches(mimeType, content) {
					if picture, ok := asPicture(mimeType, content); ok {
						content = picture
					} else if recordedStatus, _ := branding.Field(entry, "status").(float64); recordedStatus == 200 {
						notAPicture = true
						recordedBody, _ := branding.Field(entry, "body").(string)
						if url := reRecordedURL.FindStringSubmatch(recordedBody); url != nil {
							phantoms = append(phantoms, uploadPrefix[field]+"<HEX>"+url[1]+" = "+fileText(original))
						}
					}
				}
				parts = append(parts, part{field: field, name: name, contentType: mimeType, content: content})
				res := upload(t, admin, route, parts...)
				status, body = res.Status, res.Body
				if field == "font" {
					if byBytes = fixedFontUpload(entry, content); byBytes != nil {
						fontsByBytes++
					}
					if _, ok := utf8NamedFonts[get("filename")]; ok {
						utf8Named = get("filename")
					}
				}
				if from, to := nodeUploadName(t, body, branding.Field(entry, "body"), mimeType); from != to {
					// stored under the extension of its type, where Node took
					// the one of the file name (BUGS I9): the file gets Node's
					// name, so the later steps see the folder Node saw
					renamed = append(renamed, from, to)
					renames++
					if err := os.Rename(filepath.Join(uploads, from), filepath.Join(uploads, to)); err != nil {
						t.Fatal(err)
					}
					body = strings.ReplaceAll(body, from, to)
				}
				if stored := reStoredURL.FindStringSubmatch(body); stored != nil && !bytes.Equal(content, original) {
					standIns[stored[1]+stored[2]] = fileText(original)
				}
				if url := regexp.MustCompile(`"url":"([^"]*)"`).FindStringSubmatch(body); url != nil {
					last = url[1]
				}
			case "save":
				updates, err := branding.ParseJSON([]byte(strings.Replace(branding.Stringify(branding.Field(step, "updates")), "$last", last, 1)))
				if err != nil {
					t.Fatal(err)
				}
				if err := w.Server.Deps().Branding.SaveBranding(ctx, updates); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			case "file":
				if err := os.WriteFile(filepath.Join(uploads, get("name")), []byte(get("text")), 0o644); err != nil {
					t.Fatal(err)
				}
			case "dir":
				if err := os.Mkdir(filepath.Join(uploads, get("name")), 0o755); err != nil {
					t.Fatal(err)
				}
			case "link":
				if err := os.Symlink(filepath.Join(uploads, get("target")), filepath.Join(uploads, get("name"))); err != nil {
					t.Fatal(err)
				}
			case "mtime":
				seconds, _ := branding.Field(step, "seconds").(float64)
				whole := math.Floor(seconds)
				when := time.Unix(int64(whole), int64((seconds-whole)*1e9)/1000*1000)
				if err := os.Chtimes(filepath.Join(uploads, get("name")), when, when); err != nil {
					t.Fatal(err)
				}
			case "backgrounds":
				res := admin.Do("GET", "/api/settings/branding/backgrounds", "")
				status, body = res.Status, backgroundList(t, res.Body)
			default:
				t.Fatalf("%s: unknown op", what)
			}
			wantStatus, ok := branding.Field(entry, "status").(float64)
			wantBody, wantAudit, fixed := fixedUploadAnswer(entry)
			if fixed {
				inheritedTargets++
				wantStatus = 400
				recordedBody, _ := branding.Field(entry, "body").(string)
				if url := reRecordedURL.FindStringSubmatch(recordedBody); url != nil {
					phantoms = append(phantoms, "bg-<HEX>"+url[1]+" = "+fileText(lastContent))
				}
			}
			if get("op") == "backgrounds" {
				wantBody = withoutBackgrounds(wantBody, phantoms)
			}
			if byBytes != nil && byBytes.refused {
				wantStatus, wantBody, wantAudit = 400, `{"success":false,"error":"Invalid font file type"}`, nil
			}
			if utf8Named != "" {
				wantStatus, wantBody, wantAudit = 400, utf8NamedFonts[utf8Named], nil
				fontsByUTF8Name++
			}
			if notAPicture {
				wantStatus, wantBody, wantAudit = 400, `{"success":false,"error":"Invalid file type"}`, nil
				refusedPictures++
			}
			if ok && int(wantStatus) != status {
				t.Errorf("%s: status %d, want %d (%s)", what, status, int(wantStatus), clipText(body))
			}
			if wantBody != "" {
				// the settings newer than the recording are left out (recordedOnly)
				// a font's members are named in snake_case since 4.0.0
				wantBody = strings.NewReplacer(`"safeName":`, `"safe_name":`, `"cssPath":`, `"css_path":`, `"fileCount":`, `"file_count":`).Replace(wantBody)
				if got := maskUploadNames(reRevisionField.ReplaceAllLiteralString(recordedOnly(body), `"revision":"<REV>"`)); got != decimalListing(wantBody) {
					t.Errorf("%s: body\n got  %s\n want %s", what, clipText(got), clipText(wantBody))
				}
			}
			var audit []string
			for _, row := range w.AuditRows()[auditBefore:] {
				parts := strings.SplitN(row, "|", 3)
				audit = append(audit, branding.Stringify([]any{parts[0], maskUploadNames(strings.NewReplacer(renamed...).Replace(parts[1]))}))
			}
			if strings.Join(audit, ",") != strings.Join(wantAudit, ",") {
				t.Errorf("%s: audit %v, want %v", what, audit, wantAudit)
			}
			if got, want := strings.Join(treeWith(t, uploads, standIns), "\n"), decimalListing(strings.Join(without(lines(branding.Field(entry, "uploads")), phantoms), "\n")); got != want {
				t.Errorf("%s: uploads folder\n got  %s\n want %s", what, clipText(got), clipText(want))
			}
			if got, want := maskUploadNames(w.Server.Deps().Branding.GetBranding().Text("logo_url")), branding.Field(entry, "logo_url"); got != want {
				t.Errorf("%s: logo_url %q, want %v", what, got, want)
			}
			// the font folder the upload wrote, when the recording's font
			// steps had not made one of that name before
			if safe := regexp.MustCompile(`"safe_name":"([^"]+)"`).FindStringSubmatch(body); safe != nil && !earlier[safe[1]] {
				var want []string
				for _, line := range lines(branding.Field(entry, "fonts")) {
					if strings.HasPrefix(line, safe[1]+"/") {
						want = append(want, line)
					}
				}
				if byBytes != nil {
					want = byBytes.folder(want)
				}
				var got []string
				for _, line := range tree(t, fontsDir) {
					if strings.HasPrefix(line, safe[1]+"/") {
						got = append(got, line)
					}
				}
				if strings.Join(got, "\n") != strings.Join(want, "\n") {
					t.Errorf("%s: font folder\n got  %v\n want %v", what, got, want)
				}
			}
		}
	})
}

// fileText is how tree shows a file's bytes: short text as a JSON
// string, anything else as its length and SHA-256.
func fileText(data []byte) string {
	if len(data) <= 300 && !bytes.Contains(data, []byte{0}) {
		return branding.Stringify(string(data))
	}
	sum := sha256.Sum256(data)
	return strconv.Itoa(len(data)) + " bytes " + hex.EncodeToString(sum[:])
}

// without is list without one occurrence of each line of drop.
func without(list, drop []string) []string {
	out := slices.Clone(list)
	for _, line := range drop {
		if i := slices.Index(out, line); i >= 0 {
			out = slices.Delete(out, i, i+1)
		}
	}
	return out
}

// uploadPrefix is the start of a stored logo's or background's name.
var uploadPrefix = map[string]string{"logo": "logo-", "background": "bg-"}

// pictureHeads are the first bytes of a picture of each type that
// branding.PictureMatches checks by its first bytes.
var pictureHeads = map[string]string{
	"image/png":  "\x89PNG\r\n\x1a\n",
	"image/jpeg": "\xff\xd8\xff",
	"image/gif":  "GIF89a",
	"image/webp": "RIFF\x00\x00\x00\x00WEBP",
}

// asPicture is content made a picture of the type mimeType without
// changing its length: the first bytes of that type over its start, or
// for SVG an empty <svg/> filled up with spaces. ok is false for another
// type and for content too short to hold the start.
func asPicture(mimeType string, content []byte) (picture []byte, ok bool) {
	if mimeType == "image/svg+xml" {
		if len(content) < len("<svg/>") {
			return nil, false
		}
		picture = []byte("<svg/>" + strings.Repeat(" ", len(content)-len("<svg/>")))
	} else {
		head, known := pictureHeads[mimeType]
		if !known || len(content) < len(head) {
			return nil, false
		}
		picture = bytes.Clone(content)
		copy(picture, head)
	}
	return picture, branding.PictureMatches(mimeType, picture)
}

var (
	reRevisionField = regexp.MustCompile(`"revision":"[^"]*"`)
	reRandomUpload  = regexp.MustCompile(`\b(logo|bg)-[0-9a-f]{16}`)
	reTempUpload    = regexp.MustCompile(`font-upload-\d+`)
	reStoredURL     = regexp.MustCompile(`"url":"/uploads/((?:logo|bg)-[0-9a-f]{16})([^"]*)"`)
	reRecordedURL   = regexp.MustCompile(`"url":"/uploads/(?:logo|bg)-<HEX>([^"]*)"`)
)

// ownTargets are the settings a background upload may name as its target.
var ownTargets = map[string]bool{"bg_image_url": true, "login_bg_image_url": true, "agent_bg_image_url": true, "rdclient_bg_image_url": true}

// fixedUploadAnswer is the answer and the audit entries Node recorded for
// an upload step, as JSON texts, with the fixes applied. fixed says that a
// fix changed them: a background whose target names no background
// setting, also one named like something every object has ("constructor",
// BUGS BR10), is refused and not stored (#409). Node stored it, and
// applied it for an inherited name.
func fixedUploadAnswer(entry any) (body string, audit []string, fixed bool) {
	body, _ = branding.Field(entry, "body").(string)
	audit = lines2(branding.Field(entry, "audit"))
	step := branding.Field(entry, "step")
	target, isText := branding.Field(branding.Field(step, "fields"), "target").(string)
	if !isText || reRecordedURL.FindStringSubmatch(body) == nil || branding.Trim(target) == "" || ownTargets[branding.Trim(target)] {
		return body, audit, false
	}
	return `{"success":false,"error":"Invalid upload target"}`, nil, true
}

// withoutBackgrounds is a recorded background list without one picture
// for each background of phantoms that the console refused: the first
// item with its name (masked) and size.
func withoutBackgrounds(list string, phantoms []string) string {
	parsed, err := branding.ParseJSON([]byte(list))
	items, ok := parsed.([]any)
	if err != nil || !ok {
		return list
	}
	for _, phantom := range phantoms {
		name, text, _ := strings.Cut(phantom, " = ")
		if !strings.HasPrefix(name, "bg-") {
			continue
		}
		size := strings.Fields(text)[0]
		if strings.HasPrefix(text, `"`) {
			unquoted, _ := strconv.Unquote(text)
			size = strconv.Itoa(len(unquoted))
		}
		for i, item := range items {
			o, _ := item.(*branding.Object)
			if o != nil && o.Text("name") == name && branding.Stringify(branding.Field(o, "size")) == size {
				items = append(items[:i:i], items[i+1:]...)
				break
			}
		}
	}
	return branding.Stringify(items)
}

// utf8NamedFonts are the font uploads of the recording whose file name is
// not ASCII, with the console's answer. Node read the name as Latin-1 and
// took the family from that; the console reads it as UTF-8 (BUGS M5), and
// a family of CJK letters leaves no folder name.
var utf8NamedFonts = map[string]string{
	"你好.ttf": `{"success":false,"error":"Invalid font family name"}`,
}

// fontByBytes is BR4 in the replay of a font upload that Node stored
// under the name the file came with: the console refuses a file that is
// no font, and stores a font by what its first bytes are.
type fontByBytes struct {
	refused bool
	// the file Node stored and the one the console stores, below the
	// fonts folder, each with its format in font.css
	nodeFile, nodeFormat, file, format string
}

// fixedFontUpload is the fix of a font upload step Node answered with
// success, or nil where the console stores the font as Node did.
func fixedFontUpload(entry any, content []byte) *fontByBytes {
	body, _ := branding.Field(entry, "body").(string)
	safe := regexp.MustCompile(`"safeName":"([^"]+)"`).FindStringSubmatch(body)
	if status, _ := branding.Field(entry, "status").(float64); status != 200 || safe == nil {
		return nil
	}
	kinds := map[string][2]string{
		"\x00\x01\x00\x00": {".ttf", "truetype"},
		"true":             {".ttf", "truetype"},
		"OTTO":             {".otf", "opentype"},
		"wOFF":             {".woff", "woff"},
		"wOF2":             {"-400.woff2", "woff2"},
	}
	head := string(content[:min(4, len(content))])
	kind, isFont := kinds[head]
	if !isFont {
		return &fontByBytes{refused: true}
	}
	fix := &fontByBytes{file: safe[1] + "/" + safe[1] + kind[0], format: kind[1]}
	for _, line := range lines(branding.Field(entry, "fonts")) {
		name, _, _ := strings.Cut(line, " = ")
		if strings.HasPrefix(name, safe[1]+"/"+safe[1]) {
			fix.nodeFile, fix.nodeFormat = name, "woff2"
			if strings.HasSuffix(name, ".ttf") {
				fix.nodeFormat = "truetype"
			}
		}
	}
	if fix.nodeFile == fix.file {
		return nil
	}
	return fix
}

// folder is the font's folder as the console leaves it, from the one
// Node left: the file under the console's name and font.css with its
// format.
func (f *fontByBytes) folder(node []string) []string {
	nodeFace := "/fonts/" + f.nodeFile + "') format('" + f.nodeFormat + "')"
	face := "/fonts/" + f.file + "') format('" + f.format + "')"
	var out []string
	for _, line := range node {
		if name, rest, _ := strings.Cut(line, " = "); name == f.nodeFile {
			line = f.file + " = " + rest
		}
		out = append(out, strings.Replace(line, nodeFace, face, 1))
	}
	sort.Slice(out, func(i, j int) bool { return lessUTF16(out[i], out[j]) })
	return out
}

// uploadExtensions are the extensions a logo or background gets by its
// content type (BUGS I9).
var uploadExtensions = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp", "image/svg+xml": ".svg"}

// nodeUploadName takes the name of a stored logo or background from the
// console's answer and the extension Node gave it from its recorded
// answer, and checks that the console's extension is the one of the
// type. It returns the console's name and the name Node gave the same
// file, both empty when nothing was stored.
func nodeUploadName(t *testing.T, body string, recorded any, mimeType string) (string, string) {
	t.Helper()
	got := reStoredURL.FindStringSubmatch(body)
	text, _ := recorded.(string)
	want := reRecordedURL.FindStringSubmatch(text)
	if got == nil || want == nil {
		return "", ""
	}
	if got[2] != uploadExtensions[mimeType] {
		t.Errorf("stored as %s%s, want the extension %s of the type %s", got[1], got[2], uploadExtensions[mimeType], mimeType)
	}
	return got[1] + got[2], got[1] + want[1]
}

func maskUploadNames(text string) string {
	return reTempUpload.ReplaceAllLiteralString(reRandomUpload.ReplaceAllString(text, "$1-<HEX>"), "font-upload-<MS>")
}

func loadFiles(t *testing.T) any {
	t.Helper()
	file, err := os.Open(filepath.Join("..", "..", "branding", "testdata", "files.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(unzipped)
	if err != nil {
		t.Fatal(err)
	}
	data, err := branding.ParseJSON([]byte(withNewNames(string(raw))))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// withNewNames is a text the Node console recorded with the names the
// settings have since 4.0.0 (branding.RenamedKeys) in place of the old
// ones, word by word.
func withNewNames(text string) string {
	names := branding.RenamedKeys()
	word := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '$'
	}
	var out strings.Builder
	last := 0
	for i := 0; i < len(text); {
		if !word(text[i]) {
			i++
			continue
		}
		j := i
		for j < len(text) && word(text[j]) {
			j++
		}
		if to, ok := names[text[i:j]]; ok {
			out.WriteString(text[last:i])
			out.WriteString(to)
			last = j
		}
		i = j
	}
	out.WriteString(text[last:])
	return out.String()
}

// lines is a recorded list of texts.
func lines(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		text, _ := branding.ToString(item)
		out = append(out, text)
	}
	return out
}

// lines2 is a recorded list of lists, each written as JSON.
func lines2(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		out = append(out, branding.Stringify(item))
	}
	return out
}

func clipText(s string) string {
	if len(s) > 1200 {
		return s[:600] + " ... " + s[len(s)-500:]
	}
	return s
}

// tree lists every entry below dir as the recording did: "rel/path =
// content", content as JSON text for small text files, "<n> bytes
// <sha256>" otherwise, "<dir>" and "<link>", sorted by UTF-16 code units.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	return treeWith(t, dir, nil)
}

// treeWith is tree with the files named in standIns shown as the text
// given there instead of their bytes.
func treeWith(t *testing.T, dir string, standIns map[string]string) []string {
	t.Helper()
	var out []string
	var walk func(string)
	walk = func(current string) {
		list, err := os.ReadDir(current)
		if err != nil {
			return
		}
		for _, entry := range list {
			full := filepath.Join(current, entry.Name())
			rel, _ := filepath.Rel(dir, full)
			rel = maskUploadNames(filepath.ToSlash(rel))
			info, err := os.Lstat(full)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case info.Mode()&os.ModeSymlink != 0:
				out = append(out, rel+" = <link>")
			case info.IsDir():
				out = append(out, rel+"/ = <dir>")
				walk(full)
			case standIns[entry.Name()] != "":
				out = append(out, rel+" = "+standIns[entry.Name()])
			default:
				data, err := os.ReadFile(full)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, rel+" = "+fileText(data))
			}
		}
	}
	walk(dir)
	sort.Slice(out, func(i, j int) bool { return lessUTF16(out[i], out[j]) })
	return out
}

// lessUTF16 orders texts as JavaScript does, by UTF-16 code units.
func lessUTF16(x, y string) bool {
	a, b := utf16.Encode([]rune(x)), utf16.Encode([]rune(y))
	for k := 0; k < len(a) && k < len(b); k++ {
		if a[k] != b[k] {
			return a[k] < b[k]
		}
	}
	return len(a) < len(b)
}

// backgroundList is the background list as the recording wrote it: sorted
// by time, newest first, then by name, with the random names masked and
// their times left out.
func backgroundList(t *testing.T, body string) string {
	t.Helper()
	parsed, err := branding.ParseJSON([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	list, _ := branding.Field(parsed, "data").([]any)
	type item struct {
		o          *branding.Object
		name, time string
	}
	var items []item
	for _, v := range list {
		o := withoutKey(v.(*branding.Object), "in_use")
		name := maskUploadNames(o.Text("name"))
		o.Set("name", name)
		o.Set("url", maskUploadNames(o.Text("url")))
		items = append(items, item{o, name, o.Text("updated_at")})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].time != items[j].time {
			return items[i].time > items[j].time
		}
		return items[i].name < items[j].name
	})
	out := make([]any, len(items))
	for i, it := range items {
		if strings.Contains(it.name, "<HEX>") {
			it.o.Set("updated_at", "<T>")
		}
		out[i] = it.o
	}
	return branding.Stringify(out)
}

// withoutKey is o without key: the list of backgrounds without in_use,
// which Node did not answer.
func withoutKey(o *branding.Object, key string) *branding.Object {
	parsed, _ := branding.ParseJSON([]byte(branding.Stringify(o)))
	out := parsed.(*branding.Object)
	fresh, _ := branding.ParseJSON([]byte("{}"))
	clean := fresh.(*branding.Object)
	for _, k := range out.Keys() {
		if k != key {
			value, _ := out.Get(k)
			clean.Set(k, value)
		}
	}
	return clean
}

// newerSettings are the settings the Node console never had (the logo for
// dark backgrounds, the square icon and the logo for mails). The recorded
// answers cannot hold them, so the replay compares only the recorded keys.
var newerSettings = map[string]bool{"logo_dark_url": true, "icon_url": true, "mail_logo_url": true}

// recordedOnly is a JSON answer without the newer settings. An answer that
// names none of them is returned as it is.
func recordedOnly(body string) string {
	found := false
	for key := range newerSettings {
		found = found || strings.Contains(body, `"`+key+`"`)
	}
	if !found {
		return body
	}
	value, err := branding.ParseJSON([]byte(body))
	if err != nil {
		return body
	}
	return branding.Stringify(withoutNewer(value))
}

func withoutNewer(value any) any {
	switch v := value.(type) {
	case *branding.Object:
		out := branding.NewObject()
		for _, key := range v.Keys() {
			if newerSettings[key] {
				continue
			}
			item, _ := v.Get(key)
			out.Set(key, withoutNewer(item))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = withoutNewer(item)
		}
		return out
	}
	return value
}

// atDecimalLimit moves a recorded upload size next to Node's binary limit
// (2 MiB for a logo, 8 MiB for a background, 5 MiB for a font) to the
// same distance from the decimal limit of today (2 MB, 8 MB, 5 MB), so
// the steps at the limit and one byte over it keep testing the limit.
func atDecimalLimit(kind string, size int) int {
	limits := map[string][2]int{"logo": {2 << 20, branding.LogoMaxBytes}, "background": {8 << 20, branding.BackgroundMaxBytes}, "font": {5 << 20, branding.FontMaxBytes}}
	if l, ok := limits[kind]; ok && size >= l[0]-16 && size <= l[0]+16 {
		return size - l[0] + l[1]
	}
	return size
}

// decimalListing is a recorded listing of the uploads folder with a file
// of the letter a at Node's binary limit (the steps at the limit) written
// as the file the decimal limit makes: its size and its SHA-256.
func decimalListing(listing string) string {
	return nodeSize.ReplaceAllString(decimalSizes().Replace(listing), `"size_bytes":$1`)
}

// nodeSize is a picture's size as Node named it; the API names it with
// its unit (the formats standard).
var nodeSize = regexp.MustCompile(`"size":([0-9])`)

var decimalSizes = sync.OnceValue(func() *strings.Replacer {
	var pairs []string
	for _, l := range [][2]int{{2 << 20, branding.LogoMaxBytes}, {8 << 20, branding.BackgroundMaxBytes}, {5 << 20, branding.FontMaxBytes}} {
		for _, d := range []int{0, 1, -1} {
			oldSum, nowSum := sha256.Sum256(bytes.Repeat([]byte("a"), l[0]+d)), sha256.Sum256(bytes.Repeat([]byte("a"), l[1]+d))
			pairs = append(pairs, hex.EncodeToString(oldSum[:]), hex.EncodeToString(nowSum[:]), strconv.Itoa(l[0]+d), strconv.Itoa(l[1]+d))
		}
	}
	return strings.NewReplacer(pairs...)
})
