package clientrelease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// NeoDesk Headless comes with the client's releases, in packages the server
// hands to nobody by code (Packages has none of them). A server without
// access to GitHub gets its update from this one instead (#1340,
// companionupdates.ServeHeadless). What is served is made ready beforehand
// (PrepareHeadless), never by a request: the release's SHA256SUMS after its
// signature verified, the manifest of NeoDesk Headless after its hash was
// the one in there, and the packages after theirs was.

// HeadlessManifestFile lists the packages of NeoDesk Headless in a release.
// NeoDesk Desktop reads another file, so it never picks one of them up.
const HeadlessManifestFile = "neodesk-headless-manifest.json"

const (
	headlessSKU = "neodesk-headless"
	// headlessTagPrefix is how the updater names a release by its version.
	headlessTagPrefix = "desktop-v"
	// headlessMaxPackages is more than a release has: Windows and Linux,
	// each for two processors.
	headlessMaxPackages = 8

	headlessFirst = time.Minute
	headlessEvery = 10 * time.Minute
	headlessRetry = time.Hour

	// headlessManifestTimeout bounds the download of the manifest.
	headlessManifestTimeout = 30 * time.Second
)

// ErrNoHeadless means the release has no NeoDesk Headless that updates itself.
var ErrNoHeadless = errors.New("the release has no manifest of NeoDesk Headless")

// headlessPackage is a file the updater of NeoDesk Headless installs. deb and
// rpm are not among them: apt and dnf update those.
var headlessPackage = regexp.MustCompile(`^neodesk-headless-([0-9A-Za-z.-]{1,64})-(?:linux|windows)-(?:x86_64|aarch64)\.(?:tar\.gz|zip)$`)

// HeadlessRelease is a release whose files are at hand and checked.
type HeadlessRelease struct {
	Tag     string
	Version string
	// Sums, Signature and Manifest are the release's own files, byte by byte.
	Sums, Signature, Manifest []byte

	service  *Service
	packages map[string]string // name to path
	sums     map[string]string
	// absent are the paths of packages a folder doesn't have
	absent []string
}

// Package opens a package, false for a name that isn't one of the release's
// or a file that isn't the signed one any more. The caller closes it.
func (h *HeadlessRelease) Package(name string) (*os.File, bool) {
	path, ok := h.packages[name]
	if !ok {
		return nil, false
	}
	f, err := h.service.openChecked(path, h.sums[name])
	return f, err == nil
}

// complete reports whether every package is still the signed one, and the
// folder has got none that it didn't have.
func (h *HeadlessRelease) complete() bool {
	for _, path := range h.absent {
		if _, err := os.Lstat(path); err == nil {
			return false
		}
	}
	for name, path := range h.packages {
		if h.service.checkHash(path, h.sums[name]) != nil {
			return false
		}
	}
	return true
}

// Headless is the release PrepareHeadless made ready last, nil for none. It
// reads nothing.
func (s *Service) Headless() *HeadlessRelease {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.headless
}

// headlessSource is where the files of the release in use are.
type headlessSource struct {
	tag       string
	sums, sig []byte
	read      func(ctx context.Context, name string) ([]byte, error)
	asset     func(name string) (asset, error)
}

// headlessFiles opens the release in use, without asking GitHub for a newer
// one: Run does that.
func (s *Service) headlessFiles() (*headlessSource, error) {
	dir := s.localDir()
	src := &headlessSource{}
	urls := map[string]string{}
	if dir == "" {
		s.mu.Lock()
		rel := s.current
		s.mu.Unlock()
		if rel == nil {
			return nil, ErrUnavailable
		}
		src.tag, dir = rel.tag, filepath.Join(s.cacheDir(), rel.tag)
		raw, err := os.ReadFile(filepath.Join(dir, "release.json"))
		if err != nil {
			return nil, err
		}
		var stored storedRelease
		if err := json.Unmarshal(raw, &stored); err != nil {
			return nil, err
		}
		for _, a := range stored.Assets {
			urls[a.Name] = a.URL
		}
		src.read = func(ctx context.Context, name string) ([]byte, error) {
			if urls[name] == "" {
				return nil, os.ErrNotExist
			}
			return s.get(ctx, urls[name], maxMetadata, false)
		}
		src.asset = func(name string) (asset, error) {
			if urls[name] == "" {
				return asset{}, fmt.Errorf("the release has no %s", name)
			}
			return asset{name: name, url: urls[name]}, nil
		}
	} else {
		src.read = func(_ context.Context, name string) ([]byte, error) { return readSmall(filepath.Join(dir, name)) }
		src.asset = func(name string) (asset, error) { return asset{name: name, path: filepath.Join(dir, name)}, nil }
	}
	var err error
	if src.sums, err = readSmall(filepath.Join(dir, SumsFile)); err != nil {
		return nil, err
	}
	src.sig, err = readSmall(filepath.Join(dir, SignatureFile))
	return src, err
}

// readSmall reads a file of at most maxMetadata bytes.
func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxMetadata+1))
	if err == nil && len(data) > maxMetadata {
		err = fmt.Errorf("%s is larger than %d bytes", filepath.Base(path), maxMetadata)
	}
	return data, err
}

// PrepareHeadless makes the NeoDesk Headless of the release in use ready to
// be served. After an error nothing of that release is.
func (s *Service) PrepareHeadless(ctx context.Context) error {
	src, err := s.headlessFiles()
	if errors.Is(err, ErrUnavailable) {
		return err // no release is known yet, so none was made ready
	}
	var next *HeadlessRelease
	if err == nil {
		if ready := s.Headless(); ready != nil && bytes.Equal(ready.Sums, src.sums) && bytes.Equal(ready.Signature, src.sig) && ready.complete() {
			return nil
		}
		next, err = s.readHeadless(ctx, src)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.headless = next
	return err
}

func (s *Service) readHeadless(ctx context.Context, src *headlessSource) (*HeadlessRelease, error) {
	// The bytes that are served are the ones checked here, not what was
	// checked when the release was taken
	rel, err := s.checkedRelease(src.tag, src.sums, src.sig, true)
	if err != nil {
		return nil, err
	}
	want := rel.sums[HeadlessManifestFile]
	if want == "" {
		return nil, ErrNoHeadless
	}
	readCtx, cancel := context.WithTimeout(ctx, headlessManifestTimeout)
	defer cancel()
	raw, err := src.read(readCtx, HeadlessManifestFile)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", HeadlessManifestFile, err)
	}
	if sha256Hex(raw) != want {
		return nil, fmt.Errorf("%s is not the one %s lists", HeadlessManifestFile, SumsFile)
	}
	var manifest struct {
		Schema  int    `json:"schema_version"`
		SKU     string `json:"sku"`
		Version string `json:"version"`
		Assets  []struct {
			Name   string `json:"name"`
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, fmt.Errorf("read %s: %w", HeadlessManifestFile, err)
	}
	if manifest.Schema != 1 || manifest.SKU != headlessSKU {
		return nil, fmt.Errorf("%s is not a manifest of NeoDesk Headless", HeadlessManifestFile)
	}
	tag := headlessTagPrefix + manifest.Version
	// GitHub's tag isn't signed: one release's files must not go out under
	// another's. A folder has no tag
	if manifest.Version == "" || !tagPattern.MatchString(tag) || src.tag != "" && src.tag != tag {
		return nil, fmt.Errorf("%s is for version %q, the release is %q", HeadlessManifestFile, manifest.Version, src.tag)
	}
	rel.tag = tag
	out := &HeadlessRelease{Tag: tag, Version: manifest.Version, Sums: src.sums, Signature: src.sig, Manifest: raw,
		service: s, packages: map[string]string{}, sums: rel.sums}
	for _, a := range manifest.Assets {
		m := headlessPackage.FindStringSubmatch(a.Name)
		if m == nil || m[1] != manifest.Version {
			continue
		}
		if len(out.packages) == headlessMaxPackages {
			return nil, fmt.Errorf("%s lists more than %d packages", HeadlessManifestFile, headlessMaxPackages)
		}
		if rel.sums[a.Name] == "" || !strings.EqualFold(a.SHA256, rel.sums[a.Name]) || a.Size <= 0 || a.Size > maxPackage {
			return nil, fmt.Errorf("%s and %s disagree on %s", HeadlessManifestFile, SumsFile, a.Name)
		}
		file, err := src.asset(a.Name)
		if err != nil {
			return nil, err
		}
		f, err := s.ensureFile(ctx, rel, file)
		if file.path != "" && errors.Is(err, os.ErrNotExist) {
			// A folder needs only the packages of the devices it is for
			out.absent = append(out.absent, file.path)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
		f.Close()
		if out.packages[a.Name] = file.path; file.path == "" {
			out.packages[a.Name] = s.cachedFile(rel, a.Name)
		}
	}
	if len(out.packages) == 0 {
		if len(out.absent) > 0 {
			return nil, fmt.Errorf("the folder has none of the packages %s lists", HeadlessManifestFile)
		}
		return nil, ErrNoHeadless
	}
	return out, nil
}

// RunHeadless keeps the update of NeoDesk Headless at hand while wanted says
// that a device could take it: without one nothing is downloaded.
func (s *Service) RunHeadless(ctx context.Context, wanted func(context.Context) bool) {
	wait, said := headlessFirst, ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = headlessEvery
		if !wanted(ctx) {
			continue
		}
		err := s.PrepareHeadless(ctx)
		if err == nil || errors.Is(err, ErrNoHeadless) || errors.Is(err, ErrUnavailable) && s.NewestVersion() == "" {
			said = ""
			continue
		}
		wait = headlessRetry
		if said != err.Error() {
			said = err.Error()
			s.opts.Logf("WARN: the update of NeoDesk Headless can't be served: %v", err)
		}
	}
}
