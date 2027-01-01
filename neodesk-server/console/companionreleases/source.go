package companionreleases

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
)

// The places a release can be imported from. GitHub keeps using the repo
// env (NEODESK_COMPANION_RELEASE_REPO); folder and https (a mirror) let a
// server with no internet, or one behind a mirror, take the same signed
// releases. Whatever the source, the checks are the same: the manifest's
// signature, the manifest itself, every file's size and SHA-256, no
// custom.txt, and the atomic stage-and-rename.
const (
	SourceGithub = "github"
	SourceFolder = "folder"
	SourceHTTPS  = "https"

	// ImportSourceKey is the settings row that names the import source.
	ImportSourceKey = "companion_import_source"
	// defaultImportDir is the folder, below the data dir, a folder import
	// reads from when no NEODESK_COMPANION_RELEASE_DIR is set. New makes it
	// so dropping a release in works with no setup, in Docker too.
	defaultImportDir = "companion-import"
	// EnvReleaseDir overrides the folder a folder import reads from.
	EnvReleaseDir = "NEODESK_COMPANION_RELEASE_DIR"

	sumsFileName = "SHA256SUMS"
	// mirrorTimeout bounds a single request to an HTTPS mirror; a large
	// package may take a while, so it is generous.
	mirrorTimeout = 30 * time.Minute
	// indexFile lists the releases an HTTPS mirror offers.
	indexFile = "index.json"
)

// ImportSource is the companion_import_source settings row. An absent row
// is {source: "github"}.
type ImportSource struct {
	Source string `json:"source"`
	URL    string `json:"url,omitempty"`
}

// SettingsStore reads and writes a settings row; *store.DB and *store.Tx
// both satisfy it, so the import source uses the same store the rollout row
// uses.
type SettingsStore interface {
	QueryRow(ctx context.Context, query string, args ...any) *sql.Row
	Exec(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// LoadImportSource reads the import source from the settings store the
// rollout row uses, defaulting to GitHub when the row is absent or empty.
func LoadImportSource(ctx context.Context, db SettingsStore) (ImportSource, error) {
	src := ImportSource{Source: SourceGithub}
	var raw string
	err := db.QueryRow(ctx, "SELECT value FROM settings WHERE key = ?", ImportSourceKey).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return src, nil
		}
		return src, err
	}
	if err := json.Unmarshal([]byte(raw), &src); err != nil {
		return ImportSource{Source: SourceGithub}, err
	}
	if src.Source == "" {
		src.Source = SourceGithub
	}
	return src, nil
}

// SaveImportSource writes the import source to the settings store.
func SaveImportSource(ctx context.Context, db SettingsStore, src ImportSource) error {
	raw, err := json.Marshal(src)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, "INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value", ImportSourceKey, string(raw))
	return err
}

// Available is a release a source offers.
type Available struct {
	Tag        string `json:"tag"`
	Version    string `json:"version"`
	Prerelease bool   `json:"prerelease"`
	// Imported is set by Available when the tag is in the local cache.
	Imported bool `json:"imported"`
}

// source is where releases are read from and fetched. The verification and
// storage are the same for every source (storeFrom).
type source interface {
	// list returns the releases the source offers, newest first.
	list(ctx context.Context) ([]Available, error)
	// open returns the files of the release with the tag.
	open(ctx context.Context, tag string) (releaseFiles, error)
	// requiresVersion is true when the manifest must carry a version equal to
	// the tag's, so a folder name or a mirror index cannot offer the signed
	// files of one release under the tag of another (neodeskapp/neodesk#1239).
	// GitHub, whose older manifests name no version, is false.
	requiresVersion() bool
}

// releaseFiles reads the named files of one release. A missing file is
// errFileMissing.
type releaseFiles interface {
	// file reads one of the small files that describe the release.
	file(ctx context.Context, name string) ([]byte, error)
	// copy writes a package into dst as it comes in.
	copy(ctx context.Context, name string, dst io.Writer) error
}

// errFileMissing says a release file is not there: for a manifest file it
// becomes generic_agent_release_manifest_missing, for a package
// generic_agent_release_asset_invalid.
var errFileMissing = errors.New("release file missing")

// errMirrorUnreachable is every HTTPS mirror failure, so the upstream body
// and headers never reach the console's answer.
var errMirrorUnreachable = errors.New("generic_agent_release_mirror_unreachable")

// errFolderUnreadable is a folder import whose directory can't be read for a
// reason other than being absent (a permission problem, say). It carries a
// code, not the OS error, so the folder's path never reaches the answer.
var errFolderUnreadable = errors.New("generic_agent_release_folder_unreadable")

// chooseSource builds the source the setting names; GitHub on nil or error
// is the default elsewhere, here an error is returned to the caller.
func (s *Service) chooseSource(ctx context.Context) (source, error) {
	cfg := ImportSource{Source: SourceGithub}
	if s.opts.ImportSourceFunc != nil {
		loaded, err := s.opts.ImportSourceFunc(ctx)
		if err != nil {
			return nil, err
		}
		cfg = loaded
	}
	switch cfg.Source {
	case SourceFolder:
		return &folderSource{base: s.folderBase()}, nil
	case SourceHTTPS:
		return newHTTPSSource(s, cfg.URL)
	default:
		return &githubSource{s: s}, nil
	}
}

// folderBase is the folder a folder import reads from: NEODESK_COMPANION_RELEASE_DIR,
// else <DataDir>/companion-import. The page offers no path of its own.
func (s *Service) folderBase() string {
	base := strings.TrimSpace(s.opts.FolderDir)
	if base == "" {
		base = filepath.Join(s.opts.DataDir, defaultImportDir)
	}
	return filepath.Clean(base)
}

// FolderPath is the absolute folder a folder import reads from, for the
// source page to tell an admin where to drop releases.
func (s *Service) FolderPath() string {
	base := s.folderBase()
	if abs, err := filepath.Abs(base); err == nil {
		return abs
	}
	return base
}

// makeImportDir makes the default folder-import directory at start, so a
// folder import works with no setup.
func (s *Service) makeImportDir() {
	if s.opts.DataDir == "" && strings.TrimSpace(s.opts.FolderDir) == "" {
		return
	}
	_ = os.MkdirAll(s.folderBase(), 0o750)
}

// Available lists the releases the configured source offers, newest first,
// each marked whether it is in the local cache.
func (s *Service) Available(ctx context.Context) ([]Available, error) {
	src, err := s.chooseSource(ctx)
	if err != nil {
		return nil, err
	}
	list, err := src.list(ctx)
	if err != nil {
		return nil, err
	}
	cached := map[string]bool{}
	for _, r := range s.ListCached() {
		cached[r.Tag] = true
	}
	for i := range list {
		list[i].Imported = cached[list[i].Tag]
	}
	return list, nil
}

func sortAvailable(list []Available) {
	sort.SliceStable(list, func(i, j int) bool {
		return CompareVersions(list[i].Version, list[j].Version) > 0
	})
}

// --- GitHub ---

type githubSource struct{ s *Service }

func (g *githubSource) requiresVersion() bool { return false }

func (g *githubSource) list(ctx context.Context) ([]Available, error) {
	res, body, err := g.s.getSmall(ctx, "https://api.github.com/repos/"+g.s.repo()+"/releases?per_page=30", "", maxListBytes)
	if err != nil {
		return nil, err
	}
	if res.status != http.StatusOK || res.tooLarge {
		return nil, listFailed(res.status)
	}
	releases, err := parseJSON(body)
	if err != nil {
		return nil, err
	}
	items, ok := releases.([]any)
	if !ok {
		return nil, errors.New("releases.find is not a function")
	}
	out := []Available{}
	for _, item := range items {
		if item == nil {
			return nil, errors.New("Cannot read properties of null (reading 'draft')")
		}
		if goapi.Truthy(goapi.Dig(item, "draft")) {
			continue
		}
		tag := jsString(goapi.Dig(item, "tag_name"), "")
		if !strings.HasPrefix(tag, releasePrefix) && !strings.HasPrefix(tag, oldReleasePrefix) {
			continue
		}
		out = append(out, Available{Tag: tag, Version: tagVersion(tag), Prerelease: goapi.Truthy(goapi.Dig(item, "prerelease"))})
	}
	return out, nil
}

func (g *githubSource) open(ctx context.Context, tag string) (releaseFiles, error) {
	// The tag passed checkReleaseTag, so it is a plain file name and needs
	// no URL escaping.
	res, body, err := g.s.getSmall(ctx, "https://api.github.com/repos/"+g.s.repo()+"/releases/tags/"+tag, "", maxListBytes)
	if err != nil {
		return nil, err
	}
	if res.status != http.StatusOK || res.tooLarge {
		return nil, listFailed(res.status)
	}
	release, err := parseJSON(body)
	if err != nil {
		return nil, err
	}
	assets, _ := goapi.Dig(release, "assets").([]any)
	urls := map[string]string{}
	for _, asset := range assets {
		if asset == nil {
			continue
		}
		name := jsString(goapi.Dig(asset, "name"), "")
		if name == "" {
			continue
		}
		urls[name] = jsString(goapi.Dig(asset, "browser_download_url"), "")
	}
	return &githubFiles{s: g.s, urls: urls}, nil
}

type githubFiles struct {
	s    *Service
	urls map[string]string
}

func (f *githubFiles) file(ctx context.Context, name string) ([]byte, error) {
	var body bytes.Buffer
	err := f.download(ctx, name, &body, maxMetaBytes)
	return body.Bytes(), err
}

func (f *githubFiles) copy(ctx context.Context, name string, dst io.Writer) error {
	return f.download(ctx, name, dst, maxReleaseBytes)
}

func (f *githubFiles) download(ctx context.Context, name string, dst io.Writer, limit int64) error {
	address, ok := f.urls[name]
	if !ok {
		return errFileMissing
	}
	if safeName(name) == "" || !reDownloadURL.MatchString(address) {
		return errors.New("generic_agent_release_asset_invalid")
	}
	res, err := f.s.get(ctx, address, "application/octet-stream", 0, dst, limit)
	if err != nil {
		return err
	}
	if res.status != http.StatusOK || res.tooLarge {
		return errors.New("generic_agent_release_asset_download_failed:" + name)
	}
	return nil
}

// --- Folder ---

type folderSource struct{ base string }

func (f *folderSource) requiresVersion() bool { return true }

type folderRelease struct {
	tag, version, dir string
}

func (f *folderSource) list(ctx context.Context) ([]Available, error) {
	rels, err := f.releases()
	if err != nil {
		return nil, err
	}
	out := make([]Available, 0, len(rels))
	for _, r := range rels {
		out = append(out, Available{Tag: r.tag, Version: r.version})
	}
	sortAvailable(out)
	return out, nil
}

func (f *folderSource) open(ctx context.Context, tag string) (releaseFiles, error) {
	rels, err := f.releases()
	if err != nil {
		return nil, err
	}
	for _, r := range rels {
		if r.tag == tag {
			return &folderFiles{dir: r.dir}, nil
		}
	}
	return nil, errors.New("generic_agent_release_not_found")
}

// releases reads the folder's layout: a single release when the base holds
// a manifest.json, else one release per subfolder that holds one.
func (f *folderSource) releases() ([]folderRelease, error) {
	if _, err := os.Stat(filepath.Join(f.base, ManifestFile)); err == nil {
		if tag, version, ok := folderReleaseTag(f.base, ""); ok {
			return []folderRelease{{tag: tag, version: version, dir: f.base}}, nil
		}
		return nil, errors.New("generic_agent_release_manifest_invalid")
	}
	entries, err := os.ReadDir(f.base)
	if err != nil {
		if os.IsNotExist(err) {
			return []folderRelease{}, nil
		}
		return nil, errFolderUnreadable
	}
	out := []folderRelease{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(f.base, entry.Name())
		if _, err := os.Stat(filepath.Join(dir, ManifestFile)); err != nil {
			continue
		}
		if tag, version, ok := folderReleaseTag(dir, entry.Name()); ok {
			out = append(out, folderRelease{tag: tag, version: version, dir: dir})
		}
	}
	return out, nil
}

// folderReleaseTag derives a release's tag from its manifest's version
// (companion-v<version>); the subfolder name wins only when the version is
// missing and the name is itself a release tag.
func folderReleaseTag(dir, subName string) (tag, version string, ok bool) {
	raw, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return "", "", false
	}
	manifest, err := goapi.Parse([]byte(string(bytes.Runes(raw))))
	if err == nil && manifest != nil {
		if v := httpx.TrimJS(jsString(goapi.Dig(manifest, "version"), "")); v != "" && isReleaseTag(releasePrefix+v) {
			return releasePrefix + v, v, true
		}
	}
	if isReleaseTag(subName) {
		return subName, tagVersion(subName), true
	}
	return "", "", false
}

type folderFiles struct{ dir string }

func (f *folderFiles) file(ctx context.Context, name string) ([]byte, error) {
	path, err := f.path(name, maxMetaBytes)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

func (f *folderFiles) copy(ctx context.Context, name string, dst io.Writer) error {
	path, err := f.path(name, maxReleaseBytes)
	if err != nil {
		return err
	}
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	_, err = io.Copy(dst, src)
	return err
}

// path is the file of the release with that name, at most limit bytes
// large, after links; one that leads out of the release's folder is
// missing.
func (f *folderFiles) path(name string, limit int64) (string, error) {
	if safeName(name) == "" {
		return "", errFileMissing
	}
	full := filepath.Join(f.dir, name)
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil {
		if os.IsNotExist(err) {
			return "", errFileMissing
		}
		return "", err
	}
	base, err := filepath.EvalSymlinks(f.dir)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(base, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errFileMissing
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", errFileMissing
	}
	if info.Size() > limit {
		return "", errors.New("generic_agent_release_asset_invalid")
	}
	return resolved, nil
}

// --- HTTPS mirror ---

type httpsSource struct {
	s     *Service
	base  string
	guard *integrations.Guard
}

func (h *httpsSource) requiresVersion() bool { return true }

func newHTTPSSource(s *Service, raw string) (*httpsSource, error) {
	guard := s.opts.Guard
	if guard == nil {
		guard = integrations.DefaultGuard
	}
	u, err := guard.CheckURL(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" {
		return nil, errors.New("generic_agent_release_mirror_insecure")
	}
	return &httpsSource{s: s, base: strings.TrimRight(u.String(), "/"), guard: guard}, nil
}

func (h *httpsSource) client() *http.Client {
	if h.s.opts.MirrorClient != nil {
		return h.s.opts.MirrorClient
	}
	return h.guard.HTTPClient(mirrorTimeout)
}

// mirrorRelease is a release the index lists, or the single top-level one.
type mirrorRelease struct {
	tag, version string
	top          bool
}

// resolve reads the mirror's layout: index.json when present, else the
// single release at the base's manifest.json.
func (h *httpsSource) resolve(ctx context.Context) ([]mirrorRelease, error) {
	body, err := h.fetch(ctx, h.base+"/"+indexFile, maxMetaBytes)
	if err == nil {
		var entries []struct {
			Tag     string `json:"tag"`
			Version string `json:"version"`
		}
		if err := json.Unmarshal(body, &entries); err != nil {
			return nil, errMirrorUnreachable
		}
		out := []mirrorRelease{}
		for _, e := range entries {
			tag := strings.TrimSpace(e.Tag)
			version := strings.TrimSpace(e.Version)
			if tag == "" && version != "" {
				tag = releasePrefix + version
			}
			if version == "" {
				version = tagVersion(tag)
			}
			if isReleaseTag(tag) {
				out = append(out, mirrorRelease{tag: tag, version: version})
			}
		}
		return out, nil
	}
	if !errors.Is(err, errFileMissing) {
		return nil, err
	}
	// No index: the single release at the top.
	manifestBody, err := h.fetch(ctx, h.base+"/"+ManifestFile, maxMetaBytes)
	if err != nil {
		if errors.Is(err, errFileMissing) {
			return []mirrorRelease{}, nil
		}
		return nil, err
	}
	manifest, err := goapi.Parse([]byte(string(bytes.Runes(manifestBody))))
	if err != nil || manifest == nil {
		return nil, errMirrorUnreachable
	}
	version := httpx.TrimJS(jsString(goapi.Dig(manifest, "version"), ""))
	if !isReleaseTag(releasePrefix + version) {
		return []mirrorRelease{}, nil
	}
	return []mirrorRelease{{tag: releasePrefix + version, version: version, top: true}}, nil
}

func (h *httpsSource) list(ctx context.Context) ([]Available, error) {
	rels, err := h.resolve(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Available, 0, len(rels))
	for _, r := range rels {
		out = append(out, Available{Tag: r.tag, Version: r.version})
	}
	sortAvailable(out)
	return out, nil
}

func (h *httpsSource) open(ctx context.Context, tag string) (releaseFiles, error) {
	rels, err := h.resolve(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range rels {
		if r.tag == tag {
			base := h.base
			if !r.top {
				base = h.base + "/" + tag
			}
			return &httpsFiles{h: h, base: base}, nil
		}
	}
	return nil, errors.New("generic_agent_release_not_found")
}

// fetch reads one small mirror file of at most limit bytes.
func (h *httpsSource) fetch(ctx context.Context, address string, limit int64) ([]byte, error) {
	var body bytes.Buffer
	if err := h.download(ctx, address, &body, limit); err != nil {
		return nil, err
	}
	return body.Bytes(), nil
}

// download GETs one mirror file into dst and refuses one larger than limit
// bytes. A 404 is errFileMissing; every other failure is
// errMirrorUnreachable, never the upstream body.
func (h *httpsSource) download(ctx context.Context, address string, dst io.Writer, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return errMirrorUnreachable
	}
	req.Header.Set("User-Agent", userAgent)
	res, err := h.client().Do(req)
	if err != nil {
		return errMirrorUnreachable
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return errFileMissing
	}
	if res.StatusCode != http.StatusOK {
		return errMirrorUnreachable
	}
	n, err := io.Copy(dst, io.LimitReader(res.Body, limit+1))
	if err != nil || n > limit {
		return errMirrorUnreachable
	}
	return nil
}

type httpsFiles struct {
	h    *httpsSource
	base string
}

func (f *httpsFiles) file(ctx context.Context, name string) ([]byte, error) {
	if safeName(name) == "" {
		return nil, errFileMissing
	}
	return f.h.fetch(ctx, f.base+"/"+name, maxMetaBytes)
}

func (f *httpsFiles) copy(ctx context.Context, name string, dst io.Writer) error {
	if safeName(name) == "" {
		return errFileMissing
	}
	return f.h.download(ctx, f.base+"/"+name, dst, maxReleaseBytes)
}

func listFailed(status int) error {
	return fmt.Errorf("generic_agent_release_list_failed:%d", status)
}

// MirrorURLHost is the host of a mirror URL for the source page, "" when
// the URL is empty or cannot be parsed. The raw URL and its query never
// leave the server.
func MirrorURLHost(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return u.Host
}

// CheckMirrorURL validates an HTTPS mirror address an admin typed: a full
// https URL, with no user name or password (it would sit readable in the
// database and its backups), whose host the outgoing-address guard allows.
func CheckMirrorURL(raw string) error {
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.User != nil {
		return errors.New("Leave the user name and password out of the mirror address; it would be stored on the server. Use a mirror that needs none.")
	}
	u, err := integrations.DefaultGuard.CheckURL(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "https" {
		return errors.New("Enter an https:// mirror address.")
	}
	return nil
}
