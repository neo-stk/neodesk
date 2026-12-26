package branding

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
)

// The refusals of DeleteBackground.
var (
	ErrPictureNotFound = errors.New("Picture not found")
	ErrPictureInUse    = errors.New("Picture is in use")
)

// reUploadReference finds a picture this service stored, as the settings
// name it: /uploads/ and the file name.
var reUploadReference = regexp.MustCompile(`/uploads/((?:` + ci("logo-") + `|` + ci("bg-") + `)[0-9a-fA-F]{16}\.[A-Za-z]+)`)

// BackgroundTarget reports whether target is a setting that takes a
// background picture (ApplyBackground): bg_image_url, login_bg_image_url,
// agent_bg_image_url or rdclient_bg_image_url.
func BackgroundTarget(target string) bool {
	_, ok := backgroundTargets[target]
	return ok
}

// PicturesInUse are the file names of the uploaded pictures (logos and
// backgrounds) that the stored settings or a saved profile name anywhere
// in their values as /uploads/<name>: a logo, a background, a slide of
// the sign-in page, custom CSS. The stored settings count in either
// branding mode.
func (s *Service) PicturesInUse(ctx context.Context) (map[string]bool, error) {
	return s.picturesNamed(ctx, "")
}

// picturesNamed is PicturesInUse without what the setting except names.
func (s *Service) picturesNamed(ctx context.Context, except string) (map[string]bool, error) {
	rows, err := getBrandingConfig(ctx, s.opts.DB)
	if err != nil {
		return nil, wrap("read the branding settings", err)
	}
	profiles, err := listBrandingProfileData(ctx, s.opts.DB)
	if err != nil {
		return nil, wrap("read the branding profiles", err)
	}
	texts := profiles
	for _, row := range rows {
		if row.key != except {
			texts = append(texts, row.value)
		}
	}
	used := map[string]bool{}
	for _, text := range texts {
		for _, m := range reUploadReference.FindAllStringSubmatch(text, -1) {
			used[m[1]] = true
		}
	}
	return used, nil
}

// DeleteBackground deletes a background picture this service stored
// (one ListBackgrounds lists) that PicturesInUse does not name. It fails
// with ErrPictureNotFound for any other name and with ErrPictureInUse
// for a picture in use.
func (s *Service) DeleteBackground(ctx context.Context, name string) error {
	if !reManagedBackground.MatchString(name) {
		return ErrPictureNotFound
	}
	path := filepath.Join(s.opts.UploadsDir, name)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return ErrPictureNotFound
	}
	used, err := s.PicturesInUse(ctx)
	if err != nil {
		return err
	}
	if used[name] {
		return ErrPictureInUse
	}
	if err := os.Remove(path); err != nil {
		return fsError(err, "unlink", path)
	}
	return nil
}

// RemoveUnusedPictures deletes the logos and backgrounds this service
// stored (logo-<16 hex> and bg-<16 hex> files of a picture type, regular
// files only) that PicturesInUse does not name, and returns their names
// in order. Fonts and files of other names stay.
func (s *Service) RemoveUnusedPictures(ctx context.Context) ([]string, error) {
	used, err := s.PicturesInUse(ctx)
	if err != nil {
		return nil, err
	}
	list, err := os.ReadDir(s.opts.UploadsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fsError(err, "scandir", s.opts.UploadsDir)
	}
	var removed []string
	for _, entry := range list {
		name := entry.Name()
		if used[name] || !(reManagedLogo.MatchString(name) || reManagedBackground.MatchString(name)) {
			continue
		}
		path := filepath.Join(s.opts.UploadsDir, name)
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(path); err != nil {
			return removed, fsError(err, "unlink", path)
		}
		removed = append(removed, name)
	}
	sort.Strings(removed)
	return removed, nil
}
