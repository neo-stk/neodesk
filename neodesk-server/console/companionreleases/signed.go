package companionreleases

import (
	"crypto/ed25519"
	"os"
	"path/filepath"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// VerifySigned checks a cached manifest with the same key as the importer.
func (s *Service) VerifySigned(release Signed) bool {
	return VerifyManifest(s.opts.PublicKey, release.Manifest, release.Signature)
}

// VerifyManifest checks a release's manifest against its manifest.sig with
// publicKey, NEODESK_COMPANION_RELEASE_PUBLIC_KEY as set ("" for the
// built-in key), read the way the import reads it.
func VerifyManifest(publicKey string, manifest, sig []byte) bool {
	if publicKey == "" {
		publicKey = DefaultPublicKey
	}
	key, signature := decodeBase64(httpx.TrimJS(publicKey)), decodeBase64(httpx.TrimJS(string(sig)))
	return len(key) == ed25519.PublicKeySize && len(signature) == ed25519.SignatureSize &&
		ed25519.Verify(ed25519.PublicKey(key), manifest, signature)
}

// The files the import writes next to a release's packages: the manifest
// with release_tag and imported_at added (manifest.json), the manifest as
// it was signed and its signature. No package of a release may carry one
// of these names.
const (
	ManifestFile       = "manifest.json"
	SignedManifestFile = "signed-manifest.json"
	SignatureFile      = "manifest.sig"
)

var reservedNames = map[string]bool{ManifestFile: true, SignedManifestFile: true, SignatureFile: true}

// Signed is a cached release's manifest as it was signed, with its
// signature: what an installed Companion checks with the Companion release
// key before it takes an update.
type Signed struct {
	Tag       string
	Manifest  []byte
	Signature []byte
}

// SignedRelease returns the signed manifest of a cached release, and false
// when the tag names no release or the release was imported before the
// import kept these files.
func (s *Service) SignedRelease(tag string) (Signed, bool) {
	if s.ResolveAsset(tag, ManifestFile) == "" {
		return Signed{}, false
	}
	manifest, err := os.ReadFile(filepath.Join(s.root, tag, SignedManifestFile))
	if err != nil {
		return Signed{}, false
	}
	signature, err := os.ReadFile(filepath.Join(s.root, tag, SignatureFile))
	if err != nil {
		return Signed{}, false
	}
	return Signed{Tag: tag, Manifest: manifest, Signature: signature}, true
}

// LatestSigned is the highest cached release that has its signed manifest
// (ListCached's order), and false when none has.
func (s *Service) LatestSigned() (Signed, bool) {
	for _, release := range s.ListCached() {
		if !isReleaseTag(release.Tag) {
			continue
		}
		if signed, ok := s.SignedRelease(release.Tag); ok {
			return signed, true
		}
	}
	return Signed{}, false
}

// TagVersion is the version of a release tag (companion-v0.0.15 is
// 0.0.15), "" for a tag of another form.
func TagVersion(tag string) string { return tagVersion(tag) }

// CompareVersions compares two versions the way release tags are ordered:
// below zero when a is lower, zero when equal, above zero when higher.
// An empty version is lower than every other.
func CompareVersions(a, b string) int {
	switch {
	case a == "" && b == "":
		return 0
	case a == "":
		return -1
	case b == "":
		return 1
	}
	return compareTags(releasePrefix+a, releasePrefix+b)
}
