package branding

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/brandmode"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The pictures of a custom branding: each setting takes its own picture
// types, all under the logo's limit, and nothing else is a picture
// setting.
func TestPictureSettingsTakeTheirTypes(t *testing.T) {
	all := []string{"image/png", "image/jpeg", "image/gif", "image/webp", "image/svg+xml"}
	want := map[string][]string{
		"logo_url":      all,
		"logo_dark_url": all,
		"icon_url":      {"image/png", "image/svg+xml"},
		"mail_logo_url": {"image/png", "image/jpeg", "image/gif"},
	}
	for target, taken := range want {
		if !PictureSetting(target) || !isSetting[target] || !urlSettings[target] {
			t.Errorf("%s: picture setting %v, setting %v, address %v", target, PictureSetting(target), isSetting[target], urlSettings[target])
		}
		for _, mimeType := range append(all, "image/bmp", "text/html", "image/PNG", "") {
			takes := false
			for _, m := range taken {
				takes = takes || m == mimeType
			}
			if AcceptPicture(target, mimeType) != takes {
				t.Errorf("%s takes %q: %v, want %v", target, mimeType, AcceptPicture(target, mimeType), takes)
			}
		}
	}
	for _, other := range []string{"bg_image_url", "favicon_svg", "constructor", ""} {
		if PictureSetting(other) || AcceptPicture(other, "image/png") {
			t.Errorf("%q is a picture setting", other)
		}
	}
}

// writeUpload puts a file into the service's uploads folder and returns
// its address.
func writeUpload(t *testing.T, s *Service, name string, content []byte) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.opts.UploadsDir, name), content, 0o644); err != nil {
		t.Fatal(err)
	}
	return "/uploads/" + name
}

// The mails take the logo for mails first, then an uploaded logo, each a
// PNG, JPEG or GIF of this service; in NeoDesk mode none.
func TestMailLogoPrefersTheLogoForMails(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db)
		logo := writeUpload(t, s, "logo-0000000000000001.png", []byte("logo"))
		mail := writeUpload(t, s, "logo-0000000000000002.gif", []byte("mail"))
		svg := writeUpload(t, s, "logo-0000000000000003.svg", []byte("<svg/>"))
		webp := writeUpload(t, s, "logo-0000000000000004.webp", []byte("webp"))
		big := writeUpload(t, s, "logo-0000000000000005.png", bytes.Repeat([]byte("a"), LogoMaxBytes+1))

		check := func(what, wantData, wantType string) {
			t.Helper()
			data, contentType, ok := s.MailLogo()
			if string(data) != wantData || contentType != wantType || ok != (wantData != "") {
				t.Errorf("%s: %q %q %v, want %q %q", what, data, contentType, ok, wantData, wantType)
			}
		}
		setRows(t, s, [2]string{"logo_type", "image"}, [2]string{"logo_url", logo})
		check("the logo alone", "logo", "image/png")
		setRows(t, s, [2]string{"logo_type", "image"}, [2]string{"logo_url", logo}, [2]string{"mail_logo_url", mail})
		check("with a logo for mails", "mail", "image/gif")
		setRows(t, s, [2]string{"logo_type", "text"}, [2]string{"logo_text", "Nordlicht"}, [2]string{"mail_logo_url", mail})
		check("a logo for mails with a text logo", "mail", "image/gif")
		for _, unfit := range []string{svg, webp, big, "/img/neodesk_icon.png", "https://example.com/logo-0000000000000001.png"} {
			setRows(t, s, [2]string{"logo_type", "image"}, [2]string{"logo_url", logo}, [2]string{"mail_logo_url", unfit})
			check("an unfit logo for mails "+unfit, "logo", "image/png")
		}
		setRows(t, s, [2]string{"logo_type", "image"}, [2]string{"logo_url", logo}, [2]string{"mail_logo_url", mail})
		s.pinned = brandmode.NeoDesk
		s.LoadBranding(t.Context())
		check("NeoDesk mode", "", "")
	})
}

// The square icon is a PNG or SVG of this service; anything else is none.
func TestIconIsAnUploadedPNGOrSVG(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newService(t, db)
		png := writeUpload(t, s, "logo-00000000000000a1.png", []byte("png"))
		svg := writeUpload(t, s, "logo-00000000000000a2.svg", []byte("<svg/>"))
		jpg := writeUpload(t, s, "logo-00000000000000a3.jpg", []byte("jpg"))
		for _, c := range []struct{ url, data, contentType string }{
			{png, "png", "image/png"},
			{svg, "<svg/>", "image/svg+xml"},
			{jpg, "", ""},
			{"/uploads/bg-00000000000000a1.png", "", ""},
			{"/uploads/../logo-00000000000000a1.png", "", ""},
			{"", "", ""},
		} {
			setRows(t, s, [2]string{"icon_url", c.url})
			data, contentType, ok := s.Icon()
			if string(data) != c.data || contentType != c.contentType || ok != (c.data != "") {
				t.Errorf("icon %q: %q %q %v", c.url, data, contentType, ok)
			}
		}
		if strings.Contains(s.GenerateFavicon(), "<svg/>") {
			t.Error("the favicon SVG setting took the icon")
		}
	})
}
