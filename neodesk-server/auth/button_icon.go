package auth

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"image/png"
	"io"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

// MaxButtonIconBytes is the largest icon of a single sign-on button,
// decoded. The sign-in page loads it with every visit, inside the status
// answer, so it is far below the branding logo's limit.
const MaxButtonIconBytes = 64_000

// The image types a sign-in button's icon may have.
const (
	buttonIconSVG  = "image/svg+xml"
	buttonIconPNG  = "image/png"
	buttonIconWebP = "image/webp"
)

const svgNamespace = "http://www.w3.org/2000/svg"

// NormalizeButtonIcon checks the icon of a single sign-on button (field
// button_icon of the OIDC and SAML settings) and returns it as the
// console stores and serves it: a data URL with the type the bytes have,
// "data:image/png;base64,...". "" is no icon. The value is a data URL
// with base64 data; its declared type is ignored, the bytes decide: an
// SVG document (XML whose root is an svg element, without a document
// type, scripts, foreignObject or event handler attributes), a PNG or a
// WebP image, of at most MaxButtonIconBytes. The page draws the icon only
// through an img element, which runs nothing; the checks keep scripts out
// of the stored value as well.
func NormalizeButtonIcon(value string) (string, *SettingError) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	raw, ok := dataURLBytes(value)
	if !ok {
		return "", refused("button_icon", "icon_type")
	}
	if len(raw) > MaxButtonIconBytes {
		return "", &SettingError{Field: "button_icon", Code: "icon_size", Text: humanize.System(time.UTC).Bytes(MaxButtonIconBytes)}
	}
	mime, err := sniffButtonIcon(raw)
	if err != nil {
		return "", err
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw), nil
}

// dataURLBytes decodes the data of a base64 data URL.
func dataURLBytes(value string) ([]byte, bool) {
	if len(value) < 5 || !strings.EqualFold(value[:5], "data:") {
		return nil, false
	}
	header, data, found := strings.Cut(value[5:], ",")
	if !found || !strings.HasSuffix(strings.ToLower(header), ";base64") {
		return nil, false
	}
	// A size far above the limit is not decoded at all
	if len(data) > MaxButtonIconBytes*2 {
		return make([]byte, MaxButtonIconBytes+1), true
	}
	data = strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, data)
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(data, "="))
	if err != nil || len(raw) == 0 {
		return nil, false
	}
	return raw, true
}

// sniffButtonIcon names the type of an icon by its bytes.
func sniffButtonIcon(raw []byte) (string, *SettingError) {
	switch {
	case bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")):
		if _, err := png.DecodeConfig(bytes.NewReader(raw)); err != nil {
			return "", refused("button_icon", "icon_type")
		}
		return buttonIconPNG, nil
	case len(raw) >= 16 && string(raw[0:4]) == "RIFF" && string(raw[8:12]) == "WEBP":
		switch string(raw[12:16]) {
		case "VP8 ", "VP8L", "VP8X":
			return buttonIconWebP, nil
		}
		return "", refused("button_icon", "icon_type")
	}
	return buttonIconSVG, checkSVGIcon(raw)
}

// errNotSVG ends the walk of a document that is no SVG image.
var errNotSVG = errors.New("not an svg image")

// checkSVGIcon accepts an SVG document: UTF-8 XML whose root element is
// svg in the SVG namespace, with no document type, no processing
// instruction other than the XML declaration, and no script,
// foreignObject or on* attribute anywhere.
func checkSVGIcon(raw []byte) *SettingError {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	d := xml.NewDecoder(bytes.NewReader(raw))
	d.Strict = true
	d.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		if strings.EqualFold(charset, "utf-8") {
			return input, nil
		}
		return nil, errNotSVG
	}
	depth := 0
	root := false
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return refused("button_icon", "icon_type")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				if root || t.Name.Local != "svg" || t.Name.Space != svgNamespace {
					return refused("button_icon", "icon_type")
				}
				root = true
			}
			depth++
			if local := strings.ToLower(t.Name.Local); local == "script" || local == "foreignobject" {
				return refused("button_icon", "icon_script")
			}
			for _, a := range t.Attr {
				name := strings.ToLower(a.Name.Local)
				value := strings.ToLower(strings.TrimSpace(a.Value))
				if strings.HasPrefix(name, "on") || strings.HasPrefix(value, "javascript:") {
					return refused("button_icon", "icon_script")
				}
			}
		case xml.EndElement:
			depth--
		case xml.Directive:
			return refused("button_icon", "icon_type")
		case xml.ProcInst:
			if t.Target != "xml" {
				return refused("button_icon", "icon_type")
			}
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(t)) > 0 {
				return refused("button_icon", "icon_type")
			}
		}
	}
	if !root {
		return refused("button_icon", "icon_type")
	}
	return nil
}
