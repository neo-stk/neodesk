package branding

import (
	"context"
	"regexp"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

var reThemeID = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// ListThemes lists the built-in theme presets: every *.json file of
// ThemesDir, or of themes in Files, that is a theme (type "neodesk-theme" with a branding
// part), as {id, name, description, colors}. Files that cannot be read as
// such are left out. The order is by file name.
func (s *Service) ListThemes() ([]any, error) {
	themes, folder := []any{}, s.themeFolder()
	if !folder.exists(folder.dir) {
		return themes, nil
	}
	list, err := folder.list()
	if err != nil {
		return nil, fsError(err, "scandir", folder.dir)
	}
	for _, entry := range list {
		file := httpx.DecodeUTF8([]byte(entry.Name()))
		if !strings.HasSuffix(file, ".json") {
			continue
		}
		_ = try(func() {
			raw, err := folder.read(folder.join(entry.Name()))
			if err != nil {
				return
			}
			data, err := parseJSON(httpx.DecodeUTF8(raw))
			if err != nil {
				return
			}
			if property(data, "type") != "neodesk-theme" {
				return
			}
			branding := property(data, "branding")
			if !Truthy(branding) {
				return
			}
			id := strings.Replace(file, ".json", "", 1)
			themes = append(themes, object(
				"id", id,
				"name", Or(Or(property(data, "displayName"), property(branding, "app_name")), id),
				"description", Or(property(branding, "app_description"), ""),
				"colors", Or(property(branding, "colors"), NewObject()),
			))
		})
	}
	return themes, nil
}

// ThemeResult says how ApplyTheme went.
type ThemeResult int

// The outcomes of ApplyTheme, with the answer the route gave for each.
const (
	// ThemeApplied: the preset is now the current settings.
	ThemeApplied ThemeResult = iota
	// ThemeInvalidID: the id has characters other than letters, digits,
	// "_" and "-" (400 "Invalid theme id").
	ThemeInvalidID
	// ThemeNotFound: there is no such preset (404 "Theme not found").
	ThemeNotFound
	// ThemeInvalidFormat: the file is JSON but no theme (400 "Invalid
	// theme format").
	ThemeInvalidFormat
)

// ApplyTheme makes a built-in preset the current settings. An error means
// the file could not be read or holds no JSON, or the settings could not
// be saved (500 "Failed to apply theme").
func (s *Service) ApplyTheme(ctx context.Context, id string) (result ThemeResult, err error) {
	defer catch(&err)
	if !reThemeID.MatchString(id) {
		return ThemeInvalidID, nil
	}
	folder := s.themeFolder()
	file := folder.file(id + ".json")
	if !folder.exists(file) {
		return ThemeNotFound, nil
	}
	raw, err := folder.read(file)
	if err != nil {
		return ThemeInvalidFormat, fsError(err, "open", file)
	}
	preset, err := parseJSON(httpx.DecodeUTF8(raw))
	if err != nil {
		return ThemeInvalidFormat, err
	}
	ok, err := s.ImportPreset(ctx, preset)
	if err != nil || !ok {
		return ThemeInvalidFormat, err
	}
	return ThemeApplied, nil
}
