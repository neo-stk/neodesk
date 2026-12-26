package branding

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/avatars"
)

// The size limits of uploads. A file may be exactly this long.
const (
	LogoMaxBytes       = 2_000_000
	BackgroundMaxBytes = 8_000_000
	FontMaxBytes       = 5_000_000
)

// ErrFileTooLarge is returned for an upload that is longer than its limit.
var ErrFileTooLarge = errors.New("file too large")

// ErrInvalidImageType is returned for a logo or background whose content
// type AcceptImageUpload refuses.
var ErrInvalidImageType = errors.New("Invalid file type")

var (
	reManagedLogo       = regexp.MustCompile(`^` + ci("logo-") + `[0-9a-fA-F]{16}\.` + ciAny("png", "jpg", "jpeg", "gif", "webp", "svg") + `$`)
	reManagedBackground = regexp.MustCompile(`^` + ci("bg-") + `[0-9a-fA-F]{16}\.` + ciAny("png", "jpg", "jpeg", "gif", "webp") + `$`)
	reFontFileName      = regexp.MustCompile(`\.` + ciAny("woff2", "ttf") + `$`)
)

// imageExtensions are the content types a logo or background may have,
// each with the extension its file gets.
var imageExtensions = map[string]string{
	"image/png":     ".png",
	"image/jpeg":    ".jpg",
	"image/gif":     ".gif",
	"image/webp":    ".webp",
	"image/svg+xml": ".svg",
}

// AcceptImageUpload reports whether a logo or background upload has an
// accepted content type: png, jpeg, gif, webp or svg+xml, as the client
// named it. The content is looked at by PictureMatches.
func AcceptImageUpload(mimeType string) bool {
	_, ok := imageExtensions[mimeType]
	return ok
}

// PictureMatches reports whether content is a picture of the type
// mimeType: a PNG, JPEG, GIF or WebP by its first bytes
// (avatars.SniffImageType), an SVG by being one SVG document
// (SVGRemovals). The upload routes check it before StoreLogo or
// StoreBackground, so a file is stored only as the picture it is.
func PictureMatches(mimeType string, content []byte) bool {
	if mimeType == "image/svg+xml" {
		_, ok := SVGRemovals(string(content))
		return ok
	}
	return mimeType != "" && avatars.SniffImageType(content) == mimeType
}

// AcceptFontUpload reports whether a font upload is accepted: a file name
// that ends in .woff2 or .ttf, or one of the font content types. The
// content is looked at by UploadFont.
func AcceptFontUpload(originalName, mimeType string) bool {
	if reFontFileName.MatchString(originalName) {
		return true
	}
	switch mimeType {
	case "font/woff2", "font/ttf", "application/font-woff2", "application/x-font-ttf":
		return true
	}
	return false
}

// StoreLogo writes an uploaded logo of the content type mimeType into
// UploadsDir and returns its file name, logo-<16 hex digits><extension>.
// The extension is the one of the type (.png, .jpg, .gif, .webp, .svg),
// whatever the client named the file, so an upload is never served as a
// page or a script. It fails with ErrInvalidImageType for any other type,
// and with ErrFileTooLarge, leaving no file, when content is longer than
// LogoMaxBytes. The picture is served as /uploads/<name>.
func (s *Service) StoreLogo(mimeType string, content io.Reader) (string, error) {
	return s.storeUpload("logo-", LogoMaxBytes, mimeType, content)
}

// StoreBackground writes an uploaded background picture into UploadsDir
// as StoreLogo does and returns its file name, bg-<16 hex
// digits><extension>. The limit is BackgroundMaxBytes.
func (s *Service) StoreBackground(mimeType string, content io.Reader) (string, error) {
	return s.storeUpload("bg-", BackgroundMaxBytes, mimeType, content)
}

func (s *Service) storeUpload(prefix string, limit int64, mimeType string, content io.Reader) (string, error) {
	ext, ok := imageExtensions[mimeType]
	if !ok {
		return "", ErrInvalidImageType
	}
	random := make([]byte, 8)
	if _, err := io.ReadFull(s.opts.Rand, random); err != nil {
		return "", wrap("make a file name", err)
	}
	name := prefix + hex.EncodeToString(random) + ext
	path := filepath.Join(s.opts.UploadsDir, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return "", fsError(err, "open", path)
	}
	written, err := io.Copy(file, io.LimitReader(content, limit+1))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil && written > limit {
		err = ErrFileTooLarge
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return name, nil
}

// pictureTypes are the settings that hold an uploaded picture of the
// branding, each with the content types it takes. All of them are stored
// as the logo is (StoreLogo, at most LogoMaxBytes):
//
//   - logo_url, the logo, and logo_dark_url, the logo for dark backgrounds:
//     every picture type AcceptImageUpload takes;
//   - icon_url, the square icon (favicon): PNG or SVG;
//   - mail_logo_url, the logo for mails: PNG, JPEG or GIF, the types mail
//     clients show (MailLogo).
var pictureTypes = map[string][]string{
	"logo_url":      {"image/png", "image/jpeg", "image/gif", "image/webp", "image/svg+xml"},
	"logo_dark_url": {"image/png", "image/jpeg", "image/gif", "image/webp", "image/svg+xml"},
	"icon_url":      {"image/png", "image/svg+xml"},
	"mail_logo_url": {"image/png", "image/jpeg", "image/gif"},
}

// PictureSetting reports whether target is a setting that holds an
// uploaded picture: logo_url, logo_dark_url, icon_url or mail_logo_url.
func PictureSetting(target string) bool {
	_, ok := pictureTypes[target]
	return ok
}

// typeNames are the picture types by the names people know them by, in
// the order a refusal lists them.
var typeNames = []struct{ mime, name string }{
	{"image/png", "PNG"}, {"image/jpeg", "JPEG"}, {"image/gif", "GIF"}, {"image/webp", "WebP"}, {"image/svg+xml", "SVG"},
}

// namesOf are the names of the content types accepted, in the order of
// typeNames.
func namesOf(accepted func(mimeType string) bool) []string {
	var names []string
	for _, t := range typeNames {
		if accepted(t.mime) {
			names = append(names, t.name)
		}
	}
	return names
}

// PictureTypeNames are the names of the picture types the picture
// setting target takes ("PNG", "SVG" for icon_url), for a refusal.
func PictureTypeNames(target string) []string {
	return namesOf(func(mimeType string) bool { return AcceptPicture(target, mimeType) })
}

// ImageUploadTypeNames are the names of the picture types
// AcceptImageUpload takes, for a refusal of a background.
func ImageUploadTypeNames() []string {
	return namesOf(AcceptImageUpload)
}

// AcceptPicture reports whether an upload of the content type mimeType,
// as the client named it, may become the picture setting target.
func AcceptPicture(target, mimeType string) bool {
	for _, t := range pictureTypes[target] {
		if t == mimeType {
			return true
		}
	}
	return false
}

// RemovePreviousLogo deletes the logo file the current settings point to
// when it is one this service stored (logo-<16 hex>.<picture type> under
// /uploads/), is a regular file, and is not newFileName. Failures are
// ignored. The logo upload calls it after StoreLogo.
func (s *Service) RemovePreviousLogo(ctx context.Context, newFileName string) {
	s.RemovePreviousPicture(ctx, "logo_url", newFileName)
}

// RemovePreviousPicture is RemovePreviousLogo for any picture setting
// (PictureSetting). A file that another setting or a saved profile names
// too stays, and so does every file while they can't be read.
func (s *Service) RemovePreviousPicture(ctx context.Context, target, newFileName string) {
	logoURL := s.StoredBranding().Text(target)
	if !PictureSetting(target) || !strings.HasPrefix(logoURL, "/uploads/") {
		return
	}
	base := posixBasename(logoURL)
	if !reManagedLogo.MatchString(base) || base == newFileName {
		return
	}
	if used, err := s.picturesNamed(ctx, target); err != nil || used[base] {
		return
	}
	previous := filepath.Join(s.opts.UploadsDir, base)
	if !exists(previous) {
		return
	}
	if info, err := os.Lstat(previous); err == nil && info.Mode().IsRegular() {
		_ = os.Remove(previous)
	}
}

// ListBackgrounds lists the background pictures this service stored
// (bg-<16 hex>.png, jpg, jpeg, gif or webp; regular files only), newest
// first, each as {name, url, size, updated_at}.
func (s *Service) ListBackgrounds() ([]any, error) {
	list, err := os.ReadDir(s.opts.UploadsDir)
	if err != nil {
		return nil, fsError(err, "scandir", s.opts.UploadsDir)
	}
	type background struct {
		object   *Object
		modified int64
	}
	var found []background
	for _, entry := range list {
		name := decodeUTF8([]byte(entry.Name()))
		if !reManagedBackground.MatchString(name) {
			continue
		}
		path := filepath.Join(s.opts.UploadsDir, entry.Name())
		info, err := os.Lstat(path)
		if err != nil {
			return nil, fsError(err, "lstat", path)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		modified := jsFileTime(info)
		found = append(found, background{
			object: object(
				"name", name,
				"url", "/uploads/"+name,
				"size_bytes", float64(info.Size()),
				"updated_at", time.UnixMilli(modified).UTC().Format("2006-01-02T15:04:05.000Z"),
			),
			modified: modified,
		})
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].modified > found[j].modified })
	out := make([]any, len(found))
	for i, b := range found {
		out[i] = b.object
	}
	return out, nil
}

// jsFileTime is a file's modification time in milliseconds as Node's
// stat reports it: seconds and nanoseconds added up as floating point,
// then rounded to the nearest millisecond.
func jsFileTime(info os.FileInfo) int64 {
	t := info.ModTime()
	return int64(math.Floor(float64(t.Unix())*1e3 + float64(t.Nanosecond())/1e6 + 0.5))
}

// backgroundTargets pairs each setting that holds a background picture
// with the setting that holds the kind of that background.
var backgroundTargets = map[string]string{
	"bg_image_url":          "bg_type",
	"login_bg_image_url":    "login_bg_type",
	"agent_bg_image_url":    "agent_bg_type",
	"rdclient_bg_image_url": "rdclient_bg_type",
}

// ApplyBackground stores an uploaded picture as the background named by
// target (bg_image_url, login_bg_image_url, agent_bg_image_url or
// rdclient_bg_image_url) and switches that background to "image". For any
// other target, also one named like something every JavaScript object has
// ("constructor", "toString" ...), it does nothing and answers applied
// false. With applied true, branding is the stored settings.
func (s *Service) ApplyBackground(ctx context.Context, target, url string) (branding *Object, applied bool, err error) {
	typeKey, known := backgroundTargets[target]
	if !known {
		return nil, false, nil
	}
	if err := s.SaveBranding(ctx, object(target, url, typeKey, "image")); err != nil {
		return nil, false, err
	}
	return s.StoredBranding(), true, nil
}

// UploadFont installs an uploaded font file. family is the name the form
// sent; nothing stands for the file name without its extension. A name
// that RegisterUploadedFont would refuse is refused before anything is
// written, and so is content whose first bytes are those of no font
// (NotAFont). The bytes go to a temporary file in TempDir with a random
// name (font-upload-<digits><extension of the kind>), from there into
// the font's folder (see RegisterUploadedFont), and the temporary file
// goes in every case. The file is stored by what its bytes are, whatever
// the client named it.
func (s *Service) UploadFont(family any, originalName string, content []byte) (font *Object, err error) {
	defer catch(&err)
	name := fontUploadFamily(family, originalName)
	uploadedFontName(name)
	kind, isFont := fontKindOf(content)
	if !isFont {
		throw(NotAFont)
	}
	ext := filepath.Ext(kind.suffix)
	if !exists(s.opts.TempDir) {
		if err := os.MkdirAll(s.opts.TempDir, 0o777); err != nil {
			return nil, fsError(err, "mkdir", s.opts.TempDir)
		}
	}
	tmp, err := os.CreateTemp(s.opts.TempDir, "font-upload-*"+ext)
	if err != nil {
		return nil, fsError(err, "open", filepath.Join(s.opts.TempDir, "font-upload-"+ext))
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(content)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, fsError(err, "write", tmp.Name())
	}
	return s.RegisterUploadedFont(name, tmp.Name(), posixBasename(filepath.ToSlash(tmp.Name())))
}

// NotAFont is the message of the refusal of a font file whose first
// bytes are those of no TrueType, OpenType, WOFF or WOFF2 font.
const NotAFont = "Invalid font file type"

// fontKind is a kind of font file: the end of the name it is stored under
// after the font's folder name, and its format in font.css.
type fontKind struct {
	suffix string
	format string
}

// fontKindOf tells a font file by its first four bytes: TrueType
// (00 01 00 00, or "true" for Apple's), OpenType with CFF outlines
// ("OTTO"), WOFF ("wOFF") and WOFF2 ("wOF2"). Anything else is no font.
func fontKindOf(content []byte) (kind fontKind, isFont bool) {
	if len(content) < 4 {
		return fontKind{}, false
	}
	switch string(content[:4]) {
	case "\x00\x01\x00\x00", "true":
		return fontKind{".ttf", "truetype"}, true
	case "OTTO":
		return fontKind{".otf", "opentype"}, true
	case "wOFF":
		return fontKind{".woff", "woff"}, true
	case "wOF2":
		return fontKind{"-400.woff2", "woff2"}, true
	}
	return fontKind{}, false
}

// fontFileKind is fontKindOf for the file at path. readable is false
// when the file cannot be opened or read.
func fontFileKind(path string) (kind fontKind, isFont, readable bool) {
	f, err := os.Open(path)
	if err != nil {
		return fontKind{}, false, false
	}
	defer f.Close()
	head := make([]byte, 4)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fontKind{}, false, false
	}
	kind, isFont = fontKindOf(head[:n])
	return kind, isFont, true
}

// FontUploadFamily is the name UploadFont gives a font: the family the
// form sent, or the file name without its extension when that is empty
// in JavaScript's eyes, as text and trimmed. It fails where the family
// cannot be made text.
func FontUploadFamily(family any, originalName string) (name string, err error) {
	defer catch(&err)
	return fontUploadFamily(family, originalName), nil
}

func fontUploadFamily(family any, originalName string) string {
	return trim(toString(or(family, basenameWithout(originalName, posixExtname(originalName)))))
}

// MailLogo is the logo for a mail to carry as an inline image: its bytes
// and content type. The logo for mails (mail_logo_url) comes first; without
// one it is the logo itself, when the settings show an uploaded logo
// (logo_type image). Either must be a PNG, JPEG or GIF this service stored
// under /uploads/, at most LogoMaxBytes. A linked logo, an SVG or a WebP
// is no mail logo (mail clients don't show SVG or WebP, and a mail loads
// nothing from elsewhere), and the answer is ok false.
func (s *Service) MailLogo() (data []byte, contentType string, ok bool) {
	b := s.GetBranding()
	mailTypes := map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif"}
	if data, contentType, ok = s.uploadedPicture(b.Text("mail_logo_url"), mailTypes); ok {
		return data, contentType, true
	}
	if b.Text("logo_type") != "image" {
		return nil, "", false
	}
	return s.uploadedPicture(b.Text("logo_url"), mailTypes)
}

// Icon is the square icon (icon_url) for /branding/favicon.svg: its bytes
// and content type, when the settings in effect point to a PNG or SVG this
// service stored under /uploads/, at most LogoMaxBytes. ok is false
// otherwise.
func (s *Service) Icon() (data []byte, contentType string, ok bool) {
	return s.uploadedPicture(s.GetBranding().Text("icon_url"),
		map[string]string{".png": "image/png", ".svg": "image/svg+xml"})
}

// uploadedPicture reads a picture this service stored (logo-<16
// hex>.<type> under /uploads/) when url points to one whose extension is
// in types, a regular file of 1 to LogoMaxBytes bytes. The content type is
// the extension's in types.
func (s *Service) uploadedPicture(url string, types map[string]string) (data []byte, contentType string, ok bool) {
	if !strings.HasPrefix(url, "/uploads/") || s.opts.UploadsDir == "" {
		return nil, "", false
	}
	base := posixBasename(url)
	if !reManagedLogo.MatchString(base) || url != "/uploads/"+base {
		return nil, "", false
	}
	contentType, ok = types[strings.ToLower(filepath.Ext(base))]
	if !ok {
		return nil, "", false
	}
	path := filepath.Join(s.opts.UploadsDir, base)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > LogoMaxBytes {
		return nil, "", false
	}
	data, err = os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return nil, "", false
	}
	return data, contentType, true
}
