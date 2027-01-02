package generator

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/jsjson"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/updater"
)

// reSafeFileName is a public id, a generation or a file name that may go
// into a path: letters, digits, dots, dashes and underscores, not starting
// with a dot.
var reSafeFileName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,199}$`)

// Updates of embedded Companions. When the console imports a new Companion
// release, the generator builds each embedded profile that installed
// Companions still use again, at the release's tag. The signed config of
// such a build carries two more keys: companion-version, the release's
// version, and companion-bundle, the profile's id. The app reports
// both in its heartbeat and takes an update only for its own profile and
// only to a higher version.
//
// Each build of a generation gets a manifest (EmbeddedManifest) next to
// its files, signed with the custom.txt seed as a detached Ed25519
// signature in base64: the installed app checks it with the public key
// compiled into it, which is this console's.

// The keys of the signed config that carry the release and the profile.
const (
	ConfigCompanionVersion = "companion-version"
	ConfigCompanionBundle  = "companion-bundle"
)

// companionReleasePrefix is the tag prefix of the Companion's releases.
const companionReleasePrefix = "companion-v"

// EmbeddedManifestSKU is the sku of an embedded build's update manifest.
const EmbeddedManifestSKU = "neodesk-companion-embedded"

// The files of an embedded generation's update, in
// <ArtifactDir>/companion-updates/<generation>/.
const (
	updatesDirName       = "companion-updates"
	UpdateManifestFile   = "manifest.json"
	UpdateSignatureFile  = "manifest.sig"
	companionVersionFile = "companion-versions.json"
)

// EmbeddedManifest is what an embedded generation's update manifest says.
type EmbeddedManifest struct {
	SchemaVersion   int             `json:"schema_version"`
	SKU             string          `json:"sku"`
	Kind            string          `json:"kind"`
	Version         string          `json:"version"`
	Bundle          string          `json:"bundle"`
	Generation      string          `json:"generation"`
	ClientCommit    string          `json:"client_commit,omitempty"`
	RolloutProtocol int             `json:"rollout_protocol,omitempty"`
	Assets          []ManifestAsset `json:"assets"`
}

// ManifestAsset is one file of an update manifest.
type ManifestAsset struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Arch     string `json:"arch"`
	Format   string `json:"format"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
}

// EmbeddedRelease is the update a profile's installed Companions get: its
// manifest as signed, the signature, and where each file is.
type EmbeddedRelease struct {
	Bundle     string
	Version    string
	Generation string
	Manifest   []byte
	Signature  []byte
	Files      map[string]string
}

var versionsMu sync.Mutex

func (s *Service) companionVersionsPath() string {
	return filepath.Join(s.builderRoot(), companionVersionFile)
}

// companionVersions maps client commits to the Companion release they are
// the tag of.
func (s *Service) companionVersions() map[string]string {
	out := map[string]string{}
	if raw, err := os.ReadFile(s.companionVersionsPath()); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

// rememberCompanionVersion notes that commit is the tag of the release
// version. It keeps the notes of the 50 newest versions at most.
func (s *Service) rememberCompanionVersion(commit, version string) error {
	versionsMu.Lock()
	defer versionsMu.Unlock()
	versions := s.companionVersions()
	versions[commit] = version
	for len(versions) > 50 {
		oldest := ""
		for c, v := range versions {
			if c != commit && (oldest == "" || updater.CompareVersions(v, versions[oldest]) < 0) {
				oldest = c
			}
		}
		delete(versions, oldest)
	}
	raw, err := json.Marshal(versions)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.builderRoot(), 0o777); err != nil {
		return nodeFSError(err, "mkdir", s.builderRoot())
	}
	return writeFileMode(s.companionVersionsPath(), raw, 0o644)
}

// CompanionVersionFor is the Companion release whose tag is commit, "" when
// the commit is no release's tag the console built from.
func (s *Service) CompanionVersionFor(commit string) string {
	if commit == "" {
		return ""
	}
	versionsMu.Lock()
	defer versionsMu.Unlock()
	return s.companionVersions()[commit]
}

// embeddedConfigExtras are the keys an embedded build of a bundle adds to
// its signed config: the profile's id always, the release version
// when the build is of a release's tag.
func (s *Service) embeddedConfigExtras(b *Bundle) [][2]string {
	extras := [][2]string{{ConfigCompanionBundle, b.BundleID}}
	if version := s.CompanionVersionFor(b.ClientCommit.String); version != "" {
		extras = append(extras, [2]string{ConfigCompanionVersion, version})
	}
	return extras
}

// SetReleaseTag names where the newest imported Companion release's tag
// comes from. Embedded mode then builds from that tag instead of
// NEODESK_CLIENT_REF's default (main) when that setting is not set.
func (s *Service) SetReleaseTag(tag func() string) {
	s.releaseTagMu.Lock()
	s.releaseTag = tag
	s.releaseTagMu.Unlock()
}

// defaultSyncRef is the ref the start-up sync builds from: nil (the
// setting, else main) when NEODESK_CLIENT_REF is set or no release was
// imported, else the newest release's tag.
func (s *Service) defaultSyncRef() any {
	if httpx.TrimJS(s.getenv("NEODESK_CLIENT_REF")) != "" {
		return nil
	}
	s.releaseTagMu.Lock()
	tag := s.releaseTag
	s.releaseTagMu.Unlock()
	if tag == nil {
		return nil
	}
	if t := tag(); strings.HasPrefix(t, companionReleasePrefix) {
		return t
	}
	return nil
}

// syncRelease syncs the source to ref and, for a Companion release's tag,
// notes the commit's version.
func (s *Service) syncRelease(ctx context.Context, ref any, force bool) (SyncResult, error) {
	result, err := s.SyncSource(ctx, nil, ref, force)
	if err != nil {
		return result, err
	}
	if version, ok := strings.CutPrefix(result.Remote.Ref, companionReleasePrefix); ok && version != "" {
		if err := s.rememberCompanionVersion(result.Remote.SHA, version); err != nil {
			return result, err
		}
	}
	return result, nil
}

// InstallSource syncs the source to what the host set: the repository of
// NEODESK_CLIENT_REPO at NEODESK_CLIENT_REF, else at the newest imported
// Companion release, else its main branch.
func (s *Service) InstallSource(ctx context.Context) (SyncResult, error) {
	return s.syncRelease(ctx, s.defaultSyncRef(), true)
}

// RebuildForRelease is what an imported Companion release starts in
// embedded mode: the source synced to the release's tag and a new
// generation queued for every live bundle that recent says installed
// Companions still use. It does nothing outside embedded mode. It returns
// the ids of the bundles it queued.
func (s *Service) RebuildForRelease(ctx context.Context, tag string, recent func(bundleID string) bool) ([]string, error) {
	if !s.opts.Embedded {
		return nil, nil
	}
	if !strings.HasPrefix(tag, companionReleasePrefix) {
		return nil, errors.New("companion_release_tag_invalid")
	}
	if httpx.TrimJS(s.getenv("NEODESK_CLIENT_REF")) != "" {
		// The admin pinned the source; the release changes nothing
		return nil, nil
	}
	result, err := s.syncRelease(ctx, tag, false)
	if err != nil {
		return nil, err
	}
	rebuild, err := s.rebuildForCommit(ctx, result.Remote.SHA, false, func(b *Bundle) bool {
		return recent != nil && recent(b.BundleID)
	})
	if err != nil {
		return nil, err
	}
	return rebuild, nil
}

// writeEmbeddedManifest writes and signs the update manifest of a
// generation whose builds are ready. A build of no release's tag gets none:
// its version is unknown, so no app could compare it.
func (s *Service) writeEmbeddedManifest(b *Bundle, generation string, assets []ManifestAsset, rolloutProtocol int) error {
	version := s.CompanionVersionFor(b.ClientCommit.String)
	if version == "" || len(assets) == 0 {
		return nil
	}
	seed := decodeSigningSeed(s.SigningSeed())
	if seed == nil {
		return ErrSigningSeedInvalid
	}
	manifest := EmbeddedManifest{
		SchemaVersion: 1, SKU: EmbeddedManifestSKU, Kind: "embedded",
		Version: version, Bundle: b.BundleID, Generation: generation,
		ClientCommit: b.ClientCommit.String, Assets: assets, RolloutProtocol: rolloutProtocol,
	}
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(ed25519.NewKeyFromSeed(seed), body))
	dir := filepath.Join(s.opts.ArtifactDir, updatesDirName, generation)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nodeFSError(err, "mkdir", dir)
	}
	if err := writeFileMode(filepath.Join(dir, UpdateManifestFile), body, 0o644); err != nil {
		return err
	}
	return writeFileMode(filepath.Join(dir, UpdateSignatureFile), []byte(signature+"\n"), 0o644)
}

// EmbeddedUpdate is the update of the profile bundleID (its id, which
// stays when the slug changes): the manifest of the generation the bundle
// hands out, and false when the bundle is unknown or revoked or its
// generation has no manifest.
func (s *Service) EmbeddedUpdate(ctx context.Context, bundleID string) (EmbeddedRelease, bool, error) {
	if bundleID == "" || !reSafeFileName.MatchString(bundleID) {
		return EmbeddedRelease{}, false, nil
	}
	b, err := s.GetBundle(ctx, bundleID)
	if err != nil || b == nil || b.IsRevoked() {
		return EmbeddedRelease{}, false, err
	}
	generation := jsjson.Slice(b.ActiveBuildHash(), 48)
	release, ok := s.readEmbeddedUpdate(b.BundleID, generation)
	return release, ok, nil
}

// EmbeddedUpdateGeneration looks up an immutable build of a live profile and
// verifies that its update manifest was signed with this console's key. It
// reads the profile with q, the database or the caller's transaction.
func (s *Service) EmbeddedUpdateGeneration(ctx context.Context, q store.Querier, bundleID, generation string) (EmbeddedRelease, bool, error) {
	b, err := bundleIn(ctx, q, bundleID)
	if err != nil || b == nil || b.IsRevoked() {
		return EmbeddedRelease{}, false, err
	}
	release, ok := s.readEmbeddedUpdate(bundleID, generation)
	if !ok {
		return EmbeddedRelease{}, false, nil
	}
	return release, s.verifyEmbeddedUpdate(release), nil
}

// EmbeddedUpdates returns signed generations for the named version of live
// profiles. A rollout stores the selected generation for each profile.
func (s *Service) EmbeddedUpdates(ctx context.Context, version string) (map[string]EmbeddedRelease, error) {
	dir := filepath.Join(s.opts.ArtifactDir, updatesDirName)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	bundles, err := s.ListBundles(ctx, false)
	if err != nil {
		return nil, err
	}
	active := make(map[string]string, len(bundles))
	for _, b := range bundles {
		active[b.BundleID] = jsjson.Slice(b.ActiveBuildHash(), 48)
	}
	out := map[string]EmbeddedRelease{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		release, ok := s.readEmbeddedUpdate("", entry.Name())
		current, live := active[release.Bundle]
		if !ok || !live || release.Version != version || len(release.Files) == 0 || !s.verifyEmbeddedUpdate(release) {
			continue
		}
		if _, exists := out[release.Bundle]; !exists || release.Generation == current {
			out[release.Bundle] = release
		}
	}
	return out, nil
}

func (s *Service) verifyEmbeddedUpdate(release EmbeddedRelease) bool {
	var manifest EmbeddedManifest
	if json.Unmarshal(release.Manifest, &manifest) != nil || manifest.Generation != release.Generation {
		return false
	}
	seed := decodeSigningSeed(s.SigningSeed())
	signature, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(release.Signature)))
	return seed != nil && err == nil && ed25519.Verify(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey),
		release.Manifest, signature)
}

func (s *Service) readEmbeddedUpdate(bundle, generation string) (EmbeddedRelease, bool) {
	if generation == "" || !reSafeFileName.MatchString(generation) {
		return EmbeddedRelease{}, false
	}
	dir := filepath.Join(s.opts.ArtifactDir, updatesDirName, generation)
	body, err := os.ReadFile(filepath.Join(dir, UpdateManifestFile))
	if err != nil {
		return EmbeddedRelease{}, false
	}
	signature, err := os.ReadFile(filepath.Join(dir, UpdateSignatureFile))
	if err != nil {
		return EmbeddedRelease{}, false
	}
	var manifest EmbeddedManifest
	if err := json.Unmarshal(body, &manifest); err != nil || manifest.Bundle == "" ||
		(bundle != "" && manifest.Bundle != bundle) || manifest.Version == "" {
		return EmbeddedRelease{}, false
	}
	files := map[string]string{}
	for _, a := range manifest.Assets {
		if !reSafeFileName.MatchString(a.Name) {
			continue
		}
		path := filepath.Join(s.opts.ArtifactDir, a.Name)
		if s.IsArtifactPathSafe(path) && isFile(path) {
			files[a.Name] = path
		}
	}
	return EmbeddedRelease{Bundle: manifest.Bundle, Version: manifest.Version, Generation: generation, Manifest: body, Signature: signature, Files: files}, true
}
