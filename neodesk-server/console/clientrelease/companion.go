package clientrelease

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
)

// Invites (join codes) and quick support both hand out NeoDesk Companion
// by default: started without being installed it runs the quick support
// session, and for invites (or when kept afterwards) it installs and joins
// the server. Its packages come from the Companion's releases
// of the client fork (tag companion-v<version>, support-v<version> before
// the rename), whose manifest.json lists every file with its SHA-256 and
// is signed with the key the console's Companion release import checks
// (manifest.sig; NEODESK_COMPANION_RELEASE_PUBLIC_KEY, else the built-in
// one). A system the Companion's release has no package for gets the
// package of NeoDesk Desktop's release, as before, and so does every
// system while no Companion release can be used. Callers can pass
// AppDesktop to request NeoDesk Desktop directly.
//
// On Linux an invite installs NeoDesk Desktop from its package, and the
// Companion is for quick support only (companionFor).

// App tracks accepted by OffersForApp and OpenForApp.
const (
	AppCompanion = "companion"
	AppDesktop   = "desktop"
)

// track is one line of releases the cache follows: Desktop's, checked
// with SHA256SUMS and its signature, or the Companion's, checked with its
// signed manifest.
type track struct {
	name string
	// dir is the cache's folder below the data folder.
	dir string
	// meta and sig are the release's files that list the checksums and
	// sign them.
	meta, sig string
}

var (
	desktopTrack   = &track{name: "client", dir: "client-releases", meta: SumsFile, sig: SignatureFile}
	companionTrack = &track{name: "Companion", dir: "companion-releases", meta: "manifest.json", sig: "manifest.sig"}
)

// companionNames are the file names of the Companion's release files, for
// a release whose manifest does not say what a file is:
// neodesk-(companion|support)-generic-<windows|macos|linux>-<x86_64|aarch64>.<ext>
// (support-v0.0.11 and older), and
// NeoDesk-(Companion|Support)-<version>-[macOS-|Linux-]<x64|arm64>.<ext>
// (support-v0.0.12 on; a name without macOS- or Linux- is Windows's).
var (
	genericName = regexp.MustCompile(`^neodesk-(?:companion|support)-generic-(windows|macos|linux)-(x86_64|aarch64)\.(exe|dmg|tar\.gz|msi|zip)$`)
	versionName = regexp.MustCompile(`^NeoDesk-(?:Companion|Support)-([0-9][0-9A-Za-z.+_-]*?)-(?:(macOS|Linux)-)?(x64|arm64)\.(exe|dmg|tar\.gz|msi|zip)$`)
)

// manifestAsset is what a Companion release's manifest says about a file.
type manifestAsset struct {
	Name     string `json:"name"`
	SHA256   string `json:"sha256"`
	Platform string `json:"platform"`
	Arch     string `json:"arch"`
	Format   string `json:"format"`
}

// companionPkg is the Companion package for a code kind, system, processor
// and file extension: the Windows exe, the macOS dmg and the Linux tar.gz.
// Other files (MSI, zip, the macOS tar.gz) are none.
func companionPkg(kind, osName, arch, ext string) (Package, bool) {
	switch osName {
	case "win", "windows":
		osName = "windows"
	case "mac", "macos", "darwin", "macOS":
		osName = "macos"
	case "linux", "Linux":
		osName = "linux"
	}
	switch arch {
	case "x86_64", "amd64", "x64":
		arch = "x64"
	case "aarch64", "arm64":
		arch = "arm64"
	}
	format := map[string]string{"windows/exe": "exe", "macos/dmg": "dmg", "linux/tar.gz": "tar.gz"}[osName+"/"+ext]
	if format == "" {
		return Package{}, false
	}
	return FindPackage(kind, osName, arch, format)
}

// extOf is a file name's extension as the packages name it.
func extOf(name string) string {
	if strings.HasSuffix(strings.ToLower(name), ".tar.gz") {
		return "tar.gz"
	}
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return strings.ToLower(name[i+1:])
	}
	return ""
}

// matchCompanionAsset returns the package a file of a Companion release is
// (shared by join and support for windows/exe, macos/dmg and linux/tar.gz),
// by the manifest's platform and arch where it has them (with the file's
// extension, since the manifest calls the zip and both tar.gz "portable"),
// else by the file's name. Its version is the release tag's, in a folder
// (tag "local") the one in the file's name.
func matchCompanionAsset(name, tag string, manifest map[string]manifestAsset) (Package, string, bool) {
	ext := extOf(name)
	if m, ok := manifest[name]; ok && m.Platform != "" && m.Arch != "" {
		if m.Format != "" && m.Format != "portable" && m.Format != ext {
			return Package{}, "", false
		}
		p, ok := companionPkg(KindSupport, m.Platform, m.Arch, ext)
		return p, companionVersion(tag), ok
	}
	if m := genericName.FindStringSubmatch(name); m != nil {
		p, ok := companionPkg(KindSupport, m[1], m[2], m[3])
		return p, companionVersion(tag), ok
	}
	if m := versionName.FindStringSubmatch(name); m != nil {
		version, osName := companionVersion(tag), m[2]
		if !companionTag(tag) {
			version = m[1]
		}
		if osName == "" {
			osName = "windows"
		}
		p, ok := companionPkg(KindSupport, osName, m[3], m[4])
		return p, version, ok
	}
	return Package{}, "", false
}

// companionVersion is the version a Companion release's tag names.
func companionVersion(tag string) string {
	for _, prefix := range []string{"companion-v", "support-v"} {
		if v, ok := strings.CutPrefix(tag, prefix); ok {
			return v
		}
	}
	return tag
}

// isCompanionRelease reports whether a tag names a Companion release.
func isCompanionRelease(tag string) bool { return companionTag(tag) && companionVersion(tag) != "" }

// matchAsset returns the package a file of the track's release is and its
// version.
func (s *Service) matchAsset(rel *release, name string) (Package, string, bool) {
	if s.track == companionTrack {
		return matchCompanionAsset(name, rel.tag, rel.manifest)
	}
	return matchAsset(name)
}

// companionSettings are the repository and the key the Companion's
// releases come with, the settings the console's release import reads.
func (s *Service) companionSettings() companionreleases.Options {
	return companionreleases.OptionsFrom("", s.opts.Getenv)
}

// EnvCompanionTag picks the Companion release quick support hands out.
const EnvCompanionTag = "NEODESK_COMPANION_RELEASE_TAG"

// readCompanionRelease reads the JSON of the Companion release to use: the
// tag EnvCompanionTag names, else the first of the repository's last 30
// releases that is no draft and no pre-release and whose tag names a
// Companion release. A server whose Desktop release is pinned
// (NEODESK_CLIENT_RELEASE_TAG) and whose Companion release is not hands
// out the pinned Desktop packages instead, and asks GitHub for no
// Companion release.
func (s *Service) readCompanionRelease(ctx context.Context, repo string) ([]byte, error) {
	if tag := strings.TrimSpace(s.opts.Getenv(EnvCompanionTag)); tag != "" {
		return s.get(ctx, s.opts.APIBase+"/repos/"+repo+"/releases/tags/"+url.PathEscape(tag), maxMetadata, true)
	}
	if strings.TrimSpace(s.opts.Getenv(EnvTag)) != "" {
		return nil, fmt.Errorf("%s is pinned and %s is not set", EnvTag, EnvCompanionTag)
	}
	list, err := s.get(ctx, s.opts.APIBase+"/repos/"+repo+"/releases?per_page=30", maxReleaseList, true)
	if err != nil {
		return nil, err
	}
	var releases []json.RawMessage
	if err := json.Unmarshal(list, &releases); err != nil {
		return nil, fmt.Errorf("the release list: %w", err)
	}
	for _, r := range releases {
		var head struct {
			TagName    string `json:"tag_name"`
			Draft      bool   `json:"draft"`
			Prerelease bool   `json:"prerelease"`
		}
		if json.Unmarshal(r, &head) == nil && !head.Draft && !head.Prerelease && isCompanionRelease(head.TagName) && tagPattern.MatchString(head.TagName) {
			return r, nil
		}
	}
	return nil, fmt.Errorf("%s has no published NeoDesk Companion release", repo)
}

// checkedCompanionRelease reads the manifest of a Companion release after
// its signature verified with the Companion's key: schema 1, the
// Companion's sku under either name, and a SHA-256 for each file.
func (s *Service) checkedCompanionRelease(tag string, manifest, sig []byte) (*release, error) {
	rel := &release{tag: tag, assets: map[string]asset{}, source: "github"}
	settings := s.companionSettings()
	keyText := strings.TrimSpace(settings.PublicKey)
	if keyText == "" {
		keyText = companionreleases.DefaultPublicKey
	}
	key, err := base64.StdEncoding.DecodeString(keyText)
	signature, sigErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || sigErr != nil || len(key) != ed25519.PublicKeySize || len(signature) != ed25519.SignatureSize ||
		!ed25519.Verify(ed25519.PublicKey(key), manifest, signature) {
		return nil, fmt.Errorf("the signature of the manifest of release %s does not verify", tag)
	}
	rel.verified = true
	var m struct {
		SchemaVersion int             `json:"schema_version"`
		SKU           string          `json:"sku"`
		Assets        []manifestAsset `json:"assets"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		return nil, fmt.Errorf("the manifest of release %s: %w", tag, err)
	}
	if m.SchemaVersion != 1 || !companionreleases.IsSKU(m.SKU) {
		return nil, fmt.Errorf("the manifest of release %s is no NeoDesk Companion manifest", tag)
	}
	rel.sums, rel.manifest = map[string]string{}, map[string]manifestAsset{}
	for _, a := range m.Assets {
		sum := strings.ToLower(a.SHA256)
		if _, err := hex.DecodeString(sum); err != nil || len(sum) != 64 || a.Name == "" || strings.ContainsAny(a.Name, `/\`) {
			continue
		}
		rel.sums[a.Name] = sum
		rel.manifest[a.Name] = a
	}
	return rel, nil
}

// checkedTrackRelease checks a release's checksum file against its
// signature the way its track does.
func (s *Service) checkedTrackRelease(tag string, meta, sig []byte) (*release, error) {
	if s.track == companionTrack {
		return s.checkedCompanionRelease(tag, meta, sig)
	}
	return s.checkedRelease(tag, meta, sig, true)
}

// companionFor reports whether codes of the kind get NeoDesk Companion on the
// system: an invite installs NeoDesk Desktop on Linux, from its package.
func companionFor(kind, osName string) bool {
	return kind == KindSupport || kind == KindJoin && osName != "linux"
}

// companionOffers are the packages for kind preferring the Companion's
// release where it has one, falling back to Desktop's for the others.
func (s *Service) companionOffers(ctx context.Context, kind string) ([]Offer, error) {
	companion, cErr := s.companion.release(ctx)
	desktop, dErr := s.release(ctx)
	if cErr != nil && dErr != nil {
		return nil, dErr
	}
	var out []Offer
	for _, p := range Packages {
		if !p.For(kind) {
			continue
		}
		if companion != nil && companionFor(kind, p.OS) {
			if a, ok := companion.assets[p.key()]; ok {
				out = append(out, Offer{Package: p, App: AppCompanion, Version: a.version, Size: a.size})
				continue
			}
		}
		if desktop != nil {
			if a, ok := desktop.assets[p.key()]; ok {
				out = append(out, Offer{Package: p, App: AppDesktop, Version: a.version, Size: a.size})
			}
		}
	}
	return out, nil
}

// companionPackage is the Companion's copy of a package, "" when its
// release has none for that system or can't be used.
func (s *Service) companionPackage(ctx context.Context, pkg Package) (string, Offer, bool) {
	rel, err := s.companion.release(ctx)
	if err != nil {
		return "", Offer{}, false
	}
	a, ok := rel.assets[pkg.key()]
	if !ok {
		return "", Offer{}, false
	}
	path, err := s.companion.ensureFile(ctx, rel, a)
	if err != nil {
		return "", Offer{}, false
	}
	return path, Offer{Package: pkg, App: AppCompanion, Version: a.version, Size: a.size}, true
}
