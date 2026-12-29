// Package companionreleases keeps local copies of the releases of the
// generic NeoDesk Companion. The console never builds that app: it
// imports a release from GitHub, checks the signed manifest and the
// checksums of every file, stores it below the data folder and serves only
// that checked copy (GET /downloads/companion/{tag}/{name}, and the
// installer list of the public portal).
//
// A release is a folder named after its tag in
// <DATA_DIR>/modules/neodesk-companion-releases with the release's files
// and its manifest.json, to which the import adds release_tag and
// imported_at. Releases are tagged companion-v<version>; the ones from
// before the rename are tagged support-v<version>, carry the sku
// neodesk-support and were kept in modules/neodesk-support-releases,
// which New moves to the new name.
package companionreleases

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
)

const (
	// DefaultRepo is the GitHub repository releases come from: the
	// client fork, which the invites download from too.
	DefaultRepo = "neo-stk/neodesk-client"
	// DefaultPublicKey is the public half of the key the client fork's
	// release workflow signs manifests with, in base64.
	DefaultPublicKey = "q/rt2VD4w5uQuSMp4C02Q+dHKfICxbEvsDPHYFPqV34="

	maxReleaseBytes = 2 * 1024 * 1024 * 1024
	// maxMetaBytes caps the small files that describe a release: the index,
	// the manifest, the checksums and the signature. They are kilobytes in
	// practice, so a mirror can't make the console read a huge body by
	// serving a giant one in their place.
	maxMetaBytes = 1 * 1024 * 1024
	// maxListBytes caps GitHub's answers about releases, which name every
	// file of up to 30 of them.
	maxListBytes = 32 * 1024 * 1024
	// idleTimeout ends a request to GitHub that has been silent this long.
	idleTimeout = 30 * time.Second
	userAgent   = "NeoDesk-Console-Companion-Releases"
)

// githubHosts are the hosts a request may be redirected to: the API, the
// site and the two hosts GitHub serves release files from.
var githubHosts = map[string]string{
	"api.github.com":                       "api.github.com",
	"github.com":                           "github.com",
	"objects.githubusercontent.com":        "objects.githubusercontent.com",
	"release-assets.githubusercontent.com": "release-assets.githubusercontent.com",
}

// ResolveAllowedGithubHost returns the host when a redirect may go there,
// and "" otherwise. The host is looked up in lower case.
func ResolveAllowedGithubHost(host string) string {
	if allowed, ok := githubHosts[strings.ToLower(host)]; ok {
		return allowed
	}
	return ""
}

// GithubHosts lists the hosts of ResolveAllowedGithubHost.
func GithubHosts() []string {
	out := make([]string, 0, len(githubHosts))
	for host := range githubHosts {
		out = append(out, host)
	}
	sort.Strings(out)
	return out
}

// Options are the settings of a Service.
type Options struct {
	// DataDir is the console's data folder (DATA_DIR). Releases are kept
	// in DataDir/modules/neodesk-companion-releases.
	DataDir string
	// Repo is NEODESK_COMPANION_RELEASE_REPO as set (EnvRepo): empty
	// means DefaultRepo, anything else is trimmed.
	Repo string
	// PublicKey is NEODESK_COMPANION_RELEASE_PUBLIC_KEY as set
	// (EnvPublicKey): empty means DefaultPublicKey, anything else is
	// trimmed.
	PublicKey string
	// HTTP sends the requests to GitHub. Nil means a direct HTTPS
	// connection without a proxy and without transparent compression.
	HTTP http.RoundTripper
	// ListTar lists the entries of the .tar.gz file at a path, one per
	// line, as "tar -tzf" does. Nil runs tar.
	ListTar func(ctx context.Context, file string) (string, error)
	// Now is the clock. time.Now when nil.
	Now func() time.Time
	// PID names the folder an import is staged in. os.Getpid when 0.
	PID int
	// FolderDir is NEODESK_COMPANION_RELEASE_DIR as set (EnvReleaseDir):
	// the folder a folder import reads from. Empty means
	// <DataDir>/companion-import.
	FolderDir string
	// ImportSourceFunc returns the configured import source. Nil always
	// imports from GitHub.
	ImportSourceFunc func(ctx context.Context) (ImportSource, error)
	// Guard decides which HTTPS mirror addresses may be reached. Nil uses
	// integrations.DefaultGuard.
	Guard *integrations.Guard
	// MirrorClient sends the HTTPS mirror's requests. Nil uses the guard's
	// client. Tests set it to reach an httptest server.
	MirrorClient *http.Client
}

// Service reads and imports the release cache. It is safe for concurrent
// use.
type Service struct {
	opts Options
	root string
	// stateFile names the automatic import's state file, autoImportFile
	// when empty.
	stateFile string

	officialOnce sync.Once
	official     *Service
	// importing is held by the one import of this cache that runs
	// (BeginLatest to Pending.Finish)
	importing atomic.Bool
}

// New returns a Service.
func New(opts Options) *Service {
	if opts.HTTP == nil {
		opts.HTTP = &http.Transport{
			DisableCompression:    true,
			TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
			ResponseHeaderTimeout: idleTimeout,
		}
	}
	if opts.ListTar == nil {
		opts.ListTar = listTar
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.PID == 0 {
		opts.PID = os.Getpid()
	}
	s := &Service{opts: opts, root: moveOldRoot(opts.DataDir)}
	s.makeImportDir()
	return s
}

// SetImportSourceFunc sets how the service reads the configured import
// source, after New (server wiring that has the store).
func (s *Service) SetImportSourceFunc(fn func(ctx context.Context) (ImportSource, error)) {
	s.opts.ImportSourceFunc = fn
}

// The folders below DataDir/modules the releases are kept in, after and
// before the rename of the app.
const (
	rootName    = "neodesk-companion-releases"
	oldRootName = "neodesk-support-releases"
)

// moveOldRoot returns the folder the releases are kept in. The folder of
// the releases imported before the rename is moved to the new name when
// there is no new folder yet; when it can't be moved, it stays in use.
func moveOldRoot(dataDir string) string {
	root := filepath.Join(dataDir, "modules", rootName)
	old := filepath.Join(dataDir, "modules", oldRootName)
	if _, err := os.Lstat(root); err == nil {
		return root
	}
	info, err := os.Lstat(old)
	if err != nil || !info.IsDir() {
		return root
	}
	if err := os.Rename(old, root); err != nil {
		return old
	}
	return root
}

// The settings that name the repository and the signing key, and their
// names from before the rename, which are read when the new ones are not
// set.
const (
	EnvRepo         = "NEODESK_COMPANION_RELEASE_REPO"
	EnvPublicKey    = "NEODESK_COMPANION_RELEASE_PUBLIC_KEY"
	OldEnvRepo      = "NEODESK_SUPPORT_RELEASE_REPO"
	OldEnvPublicKey = "NEODESK_SUPPORT_RELEASE_PUBLIC_KEY"
)

// OptionsFrom fills Repo and PublicKey from the settings getenv reads,
// the new names first.
func OptionsFrom(dataDir string, getenv func(string) string) Options {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	either := func(name, old string) string {
		if v := getenv(name); v != "" {
			return v
		}
		return getenv(old)
	}
	return Options{DataDir: dataDir, Repo: either(EnvRepo, OldEnvRepo), PublicKey: either(EnvPublicKey, OldEnvPublicKey),
		FolderDir: getenv(EnvReleaseDir)}
}

// listTar runs tar -tzf - with the file as its standard input: a path with
// a colon, as on Windows, would name another machine to GNU tar.
func listTar(ctx context.Context, file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	cmd := exec.CommandContext(ctx, "tar", "-tzf", "-")
	cmd.Stdin = f
	out, err := cmd.Output()
	return string(out), err
}

// Root is the folder the releases are kept in.
func (s *Service) Root() string { return s.root }

func (s *Service) repo() string {
	if s.opts.Repo == "" {
		return DefaultRepo
	}
	return CurrentRepo(strings.TrimSpace(s.opts.Repo))
}

// formerRepo is DefaultRepo's name before the GitHub organization was
// renamed. Settings and the builder's state of servers up to 4.2.1 name it.
const formerRepo = "neodeskapp/neodesk-client"

// CurrentRepo is repo, with the client repository's former name replaced:
// it only works as long as GitHub redirects it.
func CurrentRepo(repo string) string {
	if strings.EqualFold(repo, formerRepo) {
		return DefaultRepo
	}
	return repo
}

func (s *Service) publicKey() string {
	if s.opts.PublicKey == "" {
		return DefaultPublicKey
	}
	return jsTrim(s.opts.PublicKey)
}

// SigningKeyFingerprint names the key manifests must be signed with: the
// first 16 hex digits of the SHA-256 of its base64 text.
func (s *Service) SigningKeyFingerprint() string {
	sum := sha256.Sum256([]byte(s.publicKey()))
	return hex.EncodeToString(sum[:])[:16]
}

// KeyFromEnvironment reports whether the signing key was set in the
// environment rather than built in.
func (s *Service) KeyFromEnvironment() bool { return s.opts.PublicKey != "" }

var reSafeName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// safeName is a value that may be a file name: text of letters, digits,
// dots, dashes and underscores, else "".
func safeName(v any) string {
	if name, ok := v.(string); ok && reSafeName.MatchString(name) {
		return name
	}
	return ""
}

// Release is a release in the cache, newest tag first in a list.
type Release struct {
	Tag string
	// ImportedAt is the manifest's imported_at, Undefined (left out of
	// the JSON) when it has none.
	ImportedAt any
	Manifest   any
}

// MarshalJSON writes {tag, imported_at, manifest}.
func (r Release) MarshalJSON() ([]byte, error) {
	o := goapi.NewObject("tag", r.Tag)
	if r.ImportedAt != undefined {
		o.Set("imported_at", r.ImportedAt)
	}
	o.Set("manifest", r.Manifest)
	return o.MarshalJSON()
}

// undefined marks a value JavaScript left undefined.
var undefined = &struct{ undefined bool }{true}

// reStagingName is the name of an import's staging folder: the tag,
// ".tmp-", the process id, "-" and the time in milliseconds.
var reStagingName = regexp.MustCompile(`\.tmp-[0-9]+-[0-9]+$`)

// ListCached returns the releases in the cache: every folder with a
// manifest.json that can be read, highest first. Release tags
// (companion-v*, support-v*) are ordered by their versions across both
// names (compareTags), above every other folder; those are sorted by
// name as text. Staging folders of imports are no releases. A cache that
// cannot be read is empty.
func (s *Service) ListCached() []Release {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return []Release{}
	}
	releases := []Release{}
	for _, entry := range entries {
		if !entry.IsDir() || reStagingName.MatchString(entry.Name()) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.root, entry.Name(), "manifest.json"))
		if err != nil {
			continue
		}
		manifest, err := goapi.Parse([]byte(decodeUTF8(raw)))
		if err != nil || manifest == nil {
			// a manifest of null has no imported_at to read
			continue
		}
		var importedAt any = undefined
		if o, ok := manifest.(*goapi.Object); ok && o.Has("imported_at") {
			importedAt = o.Get("imported_at")
		}
		releases = append(releases, Release{Tag: entry.Name(), ImportedAt: importedAt, Manifest: manifest})
	}
	// String.prototype.localeCompare: the default collation of the root locale
	collator := collate.New(language.Und)
	sort.SliceStable(releases, func(i, j int) bool {
		a, b := releases[i].Tag, releases[j].Tag
		switch ta, tb := isReleaseTag(a), isReleaseTag(b); {
		case ta && tb:
			if c := compareTags(a, b); c != 0 {
				return c > 0
			}
		case ta != tb:
			return ta
		}
		return collator.CompareString(b, a) < 0
	})
	return releases
}

// CacheExists reports whether the cache folder exists and holds more than
// the first import that still runs.
func (s *Service) CacheExists() bool {
	if _, err := os.Stat(s.root); err != nil {
		return false
	}
	entries, _ := os.ReadDir(s.root)
	return len(entries) == 0 || len(entries) > len(s.stagingFolders())
}

// ResolveAsset returns the path of a file of a cached release, or "" when
// the tag or the name is no plain file name, the tag names a staging
// folder, or there is no such file. A link is none.
func (s *Service) ResolveAsset(tag, name string) string {
	safeTag, safeAsset := safeName(tag), safeName(name)
	if safeTag == "" || safeAsset == "" || reStagingName.MatchString(safeTag) {
		return ""
	}
	candidate := filepath.Join(s.root, safeTag, safeAsset)
	rel, err := filepath.Rel(s.root, candidate)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return ""
	}
	info, err := os.Lstat(candidate)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return candidate
}
