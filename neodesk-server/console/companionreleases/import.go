package companionreleases

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
)

// Imported is a release ImportLatest stored.
type Imported struct {
	Tag string
	// Manifest is the release's manifest as it was signed.
	Manifest any
	Path     string
}

// ImportLatest imports the newest release the configured source offers
// whose tag starts with companion-v (or support-v, from before the rename)
// and that is no draft and no pre-release. It is Import with an empty tag.
func (s *Service) ImportLatest(ctx context.Context) (Imported, error) {
	return s.Import(ctx, "")
}

// Import imports a release of the configured source: the newest one when
// tag is empty (pre-releases skipped), or the named tag, which may be older
// than the cache. Before anything is downloaded it checks the tag
// (checkReleaseTag). It checks the manifest's signature with the signing
// key, the manifest itself, and the size and SHA-256 of every file against
// the manifest and SHA256SUMS, and refuses archives that carry a custom.txt.
// The packages are downloaded into a staging folder, which is renamed to the
// tag's folder at the end and removed when anything before fails; only the
// manifest and its small files are kept in memory. The errors carry the
// codes the console's answer shows (generic_agent_release_...).
func (s *Service) Import(ctx context.Context, tag string) (Imported, error) {
	pending, err := s.Begin(ctx, tag)
	if err != nil {
		return Imported{}, err
	}
	defer pending.Done()
	return pending.Finish(ctx)
}

// ErrImportRunning refuses an import while another import of the same
// cache runs: by hand or the automatic one. Two imports of one release
// would collide on its folder.
var ErrImportRunning = errors.New("generic_agent_release_import_running")

// Pending is an import whose release passed the tag check (Begin): Finish
// fetches, checks and stores it. It holds the cache's import until Done,
// which the caller calls once it recorded the result, so nobody sees the
// import ended before its result is there.
type Pending struct {
	s   *Service
	src source
	tag string
}

// Tag is the release the import takes.
func (p *Pending) Tag() string { return p.tag }

// BeginLatest starts an import of the newest release; it is Begin with an
// empty tag.
func (s *Service) BeginLatest(ctx context.Context) (*Pending, error) {
	return s.Begin(ctx, "")
}

// Begin starts an import: it takes the cache's import (none other runs
// until Finish), chooses the source, resolves the tag (the newest release
// when tag is empty) and checks it. The quick refusals come back here:
// ErrImportRunning, ErrAlreadyImported, ErrNotNewer, an unreachable source.
// On any of them nothing is held; otherwise the caller calls Done after
// Finish.
func (s *Service) Begin(ctx context.Context, tag string) (*Pending, error) {
	if !s.importing.CompareAndSwap(false, true) {
		return nil, ErrImportRunning
	}
	s.removeStaleStaging()
	src, err := s.chooseSource(ctx)
	if err == nil {
		tag, err = s.resolveTag(ctx, src, tag)
	}
	if err != nil {
		s.importing.Store(false)
		return nil, err
	}
	return &Pending{s: s, src: src, tag: tag}, nil
}

// resolveTag picks the newest release when tag is empty (pre-releases
// skipped) and checks it; a named tag is checked too, but may be older than
// the cache (an explicit downgrade).
func (s *Service) resolveTag(ctx context.Context, src source, tag string) (string, error) {
	if tag != "" {
		return s.checkReleaseTag(tag, false)
	}
	list, err := src.list(ctx)
	if err != nil {
		return "", err
	}
	for _, release := range list {
		if release.Prerelease {
			continue
		}
		return s.checkReleaseTag(release.Tag, true)
	}
	return "", errors.New("generic_agent_release_not_found")
}

// Importing reports whether an import of this cache runs.
func (s *Service) Importing() bool { return s.importing.Load() }

// Finish fetches the release's files, checks them and stores them.
func (p *Pending) Finish(ctx context.Context) (Imported, error) {
	files, err := p.src.open(ctx, p.tag)
	if err != nil {
		return Imported{}, err
	}
	return p.s.storeFrom(ctx, files, p.tag, p.src.requiresVersion())
}

// Done lets the next import start.
func (p *Pending) Done() { p.s.importing.Store(false) }

// metaFile fetches a manifest file (manifest.json, SHA256SUMS,
// manifest.sig); a missing one is generic_agent_release_manifest_missing.
func (s *Service) metaFile(ctx context.Context, files releaseFiles, name string) ([]byte, error) {
	body, err := files.file(ctx, name)
	if errors.Is(err, errFileMissing) {
		return nil, errors.New("generic_agent_release_manifest_missing")
	}
	if err != nil {
		return nil, err
	}
	return body, nil
}

// assetError turns a missing package into generic_agent_release_asset_invalid;
// other fetch errors keep their code.
func assetError(err error) error {
	if errors.Is(err, errFileMissing) {
		return errors.New("generic_agent_release_asset_invalid")
	}
	return err
}

// storeFrom fetches, checks and stores a release whose tag passed
// checkReleaseTag, from any source. requireVersion makes a manifest whose
// version is missing or not the tag's version refused (folder and mirror),
// so their names or index cannot offer one release's signed files under
// another's tag; GitHub (requireVersion false) still takes older manifests
// that name no version (neodeskapp/neodesk#1239).
func (s *Service) storeFrom(ctx context.Context, files releaseFiles, tag string, requireVersion bool) (Imported, error) {
	manifestBody, err := s.metaFile(ctx, files, ManifestFile)
	if err != nil {
		return Imported{}, err
	}
	sumsBody, err := s.metaFile(ctx, files, sumsFileName)
	if err != nil {
		return Imported{}, err
	}
	signatureBody, err := s.metaFile(ctx, files, SignatureFile)
	if err != nil {
		return Imported{}, err
	}
	keyText := s.publicKey()
	if keyText == "" {
		return Imported{}, errors.New("generic_agent_release_public_key_missing")
	}
	signature := decodeBase64(jsTrim(decodeUTF8(signatureBody)))
	key := decodeBase64(keyText)
	if len(key) != ed25519.PublicKeySize || len(signature) != ed25519.SignatureSize ||
		!ed25519.Verify(ed25519.PublicKey(key), manifestBody, signature) {
		return Imported{}, errors.New("generic_agent_release_signature_invalid")
	}
	manifest, err := parseJSON(manifestBody)
	if err != nil {
		return Imported{}, err
	}
	if manifest == nil {
		return Imported{}, errors.New("Cannot read properties of null (reading 'schema_version')")
	}
	manifestAssets, _ := goapi.Dig(manifest, "assets").([]any)
	if goapi.Dig(manifest, "schema_version") != float64(1) || !IsSKU(goapi.Dig(manifest, "sku")) ||
		goapi.Dig(manifest, "generic") != true || goapi.Dig(manifest, "external_config") != false ||
		len(manifestAssets) == 0 {
		return Imported{}, errors.New("generic_agent_release_manifest_invalid")
	}
	// The signed manifest's version must be the tag's, so no source can serve
	// one release's signed files under another tag (which would be taken as the
	// newest and make every later real release "not newer"). A folder or mirror
	// must name a version; GitHub may still omit it on older releases.
	switch version := jsTrim(jsString(goapi.Dig(manifest, "version"), "")); {
	case version != "" && version != tagVersion(tag):
		return Imported{}, errors.New("generic_agent_release_version_mismatch")
	case version == "" && requireVersion:
		return Imported{}, errors.New("generic_agent_release_version_missing")
	}

	checksums := map[string]string{}
	for _, line := range reLineBreak.Split(decodeUTF8(sumsBody), -1) {
		if m := reChecksumLine.FindStringSubmatch(jsTrim(line)); m != nil {
			checksums[m[2]] = m[1]
		}
	}

	destination := filepath.Join(s.root, tag)
	staging := destination + ".tmp-" + strconv.Itoa(s.opts.PID) + "-" + strconv.FormatInt(s.opts.Now().UnixMilli(), 10)
	_, rootErr := os.Lstat(s.root)
	renamed := false
	defer func() {
		if !renamed {
			_ = os.RemoveAll(staging)
			if rootErr != nil {
				// The cache's folder says that a release was imported
				// (CacheExists): one this import made goes when it is empty
				_ = os.Remove(s.root)
			}
		}
	}()
	if err := os.RemoveAll(staging); err != nil {
		return Imported{}, fsError(err, "rm", staging, "")
	}
	if err := os.MkdirAll(staging, 0o750); err != nil {
		return Imported{}, fsError(err, "mkdir", staging, "")
	}
	for _, asset := range manifestAssets {
		if asset == nil {
			return Imported{}, errors.New("Cannot read properties of null (reading 'name')")
		}
		name := safeName(goapi.Dig(asset, "name"))
		sha := jsString(goapi.Dig(asset, "sha256"), "")
		if name == "" || !reSHA256.MatchString(sha) || reservedNames[name] {
			return Imported{}, errors.New("generic_agent_release_asset_invalid")
		}
		target := filepath.Join(staging, name)
		digest, size, err := fetchPackage(ctx, files, name, target)
		if err != nil {
			return Imported{}, err
		}
		if digest != strings.ToLower(sha) || checksums[name] != digest || goapi.Dig(asset, "size") != float64(size) {
			return Imported{}, errors.New("generic_agent_release_checksum_mismatch:" + name)
		}
		if err := s.assertNoExternalConfig(ctx, target); err != nil {
			return Imported{}, err
		}
	}
	// The manifest as it was signed and its signature, which installed
	// Companions check before they take an update from this server
	for name, body := range map[string][]byte{SignedManifestFile: manifestBody, SignatureFile: signatureBody} {
		target := filepath.Join(staging, name)
		if err := os.WriteFile(target, body, 0o640); err != nil {
			return Imported{}, fsError(err, "open", target, "")
		}
	}
	stored := goapi.NewObject()
	if o, ok := manifest.(*goapi.Object); ok {
		stored = o.Clone()
	}
	stored.Set("release_tag", tag)
	stored.Set("imported_at", s.opts.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	compact, err := stored.MarshalJSON()
	if err != nil {
		return Imported{}, err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, compact, "", "  "); err != nil {
		return Imported{}, err
	}
	pretty.WriteByte('\n')
	manifestPath := filepath.Join(staging, "manifest.json")
	if err := os.WriteFile(manifestPath, pretty.Bytes(), 0o640); err != nil {
		return Imported{}, fsError(err, "open", manifestPath, "")
	}
	if err := os.Rename(staging, destination); err != nil {
		// Another server on the same data stored the release meanwhile
		if _, statErr := os.Lstat(destination); statErr == nil {
			return Imported{}, fmt.Errorf("%w:%s", ErrAlreadyImported, tag)
		}
		return Imported{}, fsError(err, "rename", staging, destination)
	}
	renamed = true
	return Imported{Tag: tag, Manifest: manifest, Path: destination}, nil
}

// fetchPackage downloads a package into the file target and returns its
// SHA-256 and size, both counted on the way.
func fetchPackage(ctx context.Context, files releaseFiles, name, target string) (digest string, size int64, err error) {
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return "", 0, fsError(err, "open", target, "")
	}
	out := &packageWriter{file: f, sum: sha256.New()}
	err = files.copy(ctx, name, out)
	if closeErr := f.Close(); out.err == nil {
		out.err = closeErr
	}
	switch {
	case out.err != nil:
		return "", 0, fsError(out.err, "write", target, "")
	case err != nil:
		return "", 0, assetError(err)
	}
	return hex.EncodeToString(out.sum.Sum(nil)), out.size, nil
}

// packageWriter writes a package to its file, counts its size and SHA-256
// and keeps the file's own error, which the source would report as a
// failed download.
type packageWriter struct {
	file *os.File
	sum  hash.Hash
	size int64
	err  error
}

func (w *packageWriter) Write(p []byte) (int, error) {
	n, err := w.file.Write(p)
	w.sum.Write(p[:n])
	w.size += int64(n)
	if err != nil {
		w.err = err
	}
	return n, err
}

// staleStaging is how long nothing may have been written into a staging
// folder before an import removes it: a running download writes all the
// time, so it is one a stopped process left, never one another server
// writes into.
const staleStaging = time.Hour

// removeStaleStaging removes the staging folders of imports that ended
// without cleaning up (the process stopped mid-import).
func (s *Service) removeStaleStaging() {
	for _, name := range s.stagingFolders() {
		dir := filepath.Join(s.root, name)
		if s.opts.Now().Sub(lastWrite(dir)) > staleStaging {
			_ = os.RemoveAll(dir)
		}
	}
}

// stagingFolders are the names of the staging folders in the cache.
func (s *Service) stagingFolders() []string {
	entries, _ := os.ReadDir(s.root)
	var names []string
	for _, e := range entries {
		if e.IsDir() && reStagingName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

// lastWrite is when a folder or a file in it was last written to.
func lastWrite(dir string) time.Time {
	var newest time.Time
	if info, err := os.Stat(dir); err == nil {
		newest = info.ModTime()
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	return newest
}

// Unfinished is the tag of a release whose import ended in the middle, for
// the start of the server: its staging folder is still there. "" when there
// is none.
func (s *Service) Unfinished() string {
	for _, name := range s.stagingFolders() {
		return reStagingName.ReplaceAllString(name, "")
	}
	if updates := s.Updates(); updates != s {
		return updates.Unfinished()
	}
	return ""
}

var (
	reLineBreak    = regexp.MustCompile(`\r?\n`)
	reChecksumLine = regexp.MustCompile(`^([a-f0-9]{64})\s+\*?([A-Za-z0-9._-]+)$`)
	reSHA256       = regexp.MustCompile(`^(?i)[a-f0-9]{64}$`)
	reDownloadURL  = regexp.MustCompile(`^https://api\.github\.com/|^https://github\.com/`)
)

// ErrAlreadyImported refuses a release whose folder is in the cache
// already, ErrNotNewer one whose tag is not higher than every release in
// the cache. The error text is the code, a colon and the tag.
var (
	ErrAlreadyImported = errors.New("generic_agent_release_already_imported")
	ErrNotNewer        = errors.New("generic_agent_release_not_newer")
)

// checkReleaseTag takes a release's tag as the name of its cache folder:
// a plain file name that is a release tag (companion-v or support-v and a
// version) and has no folder in the cache yet. When requireNewer is set
// (the newest-release import) it must also be higher than the tag of every
// release in the cache under either name (compareTags); an explicitly named
// tag may be older, an admin's deliberate downgrade. Only manifest.json is
// signed and it does not name its release, so the files of an older signed
// release published under a new tag would otherwise be offered as the
// newest Companion.
func (s *Service) checkReleaseTag(tag string, requireNewer bool) (string, error) {
	if safeName(tag) == "" || !isReleaseTag(tag) {
		return "", errors.New("generic_agent_release_tag_invalid")
	}
	if _, err := os.Lstat(filepath.Join(s.root, tag)); err == nil {
		return "", fmt.Errorf("%w:%s", ErrAlreadyImported, tag)
	}
	if requireNewer {
		for _, cached := range s.ListCached() {
			if isReleaseTag(cached.Tag) && compareTags(tag, cached.Tag) <= 0 {
				return "", fmt.Errorf("%w:%s", ErrNotNewer, tag)
			}
		}
	}
	return tag, nil
}

// OlderThanCached reports whether tag names a release older than one the
// cache holds.
func (s *Service) OlderThanCached(tag string) bool {
	return isReleaseTag(tag) && slices.ContainsFunc(s.ListCached(), func(c Release) bool {
		return isReleaseTag(c.Tag) && compareTags(tag, c.Tag) < 0
	})
}

// The tag prefixes of the Companion's releases: companion-v since the
// rename, support-v before. One version line runs through both, so
// companion-v0.0.13 follows support-v0.0.12.
const (
	releasePrefix    = "companion-v"
	oldReleasePrefix = "support-v"
)

// The manifest's sku of a Companion release, new and old.
const (
	SKU    = "neodesk-companion"
	OldSKU = "neodesk-support"
)

// IsSKU reports whether v is the sku of a Companion release, under either
// name.
func IsSKU(v any) bool { return v == SKU || v == OldSKU }

// isReleaseTag reports whether a tag names a Companion release: either
// prefix with something after it.
func isReleaseTag(tag string) bool { return tagVersion(tag) != "" }

// tagVersion is the version of a release tag, the text after its prefix,
// "" for a tag with neither prefix.
func tagVersion(tag string) string {
	if v, ok := strings.CutPrefix(tag, releasePrefix); ok {
		return v
	}
	if v, ok := strings.CutPrefix(tag, oldReleasePrefix); ok {
		return v
	}
	return ""
}

// compareTags orders two release tags by their versions as semantic
// versioning does, whichever prefix each has: the dotted parts before the
// first "-" one by one (numbers by value, a missing part as 0), then a
// version without a suffix after "-" above one with it, then the
// suffixes' dotted parts. It returns -1, 0 or 1.
func compareTags(a, b string) int {
	coreA, preA, hasPreA := strings.Cut(tagVersion(a), "-")
	coreB, preB, hasPreB := strings.Cut(tagVersion(b), "-")
	partsA, partsB := strings.Split(coreA, "."), strings.Split(coreB, ".")
	for i := 0; i < max(len(partsA), len(partsB)); i++ {
		x, y := "0", "0"
		if i < len(partsA) {
			x = partsA[i]
		}
		if i < len(partsB) {
			y = partsB[i]
		}
		if c := comparePart(x, y); c != 0 {
			return c
		}
	}
	switch {
	case hasPreA != hasPreB:
		if hasPreA {
			return -1
		}
		return 1
	case !hasPreA:
		return 0
	}
	partsA, partsB = strings.Split(preA, "."), strings.Split(preB, ".")
	for i := 0; i < min(len(partsA), len(partsB)); i++ {
		if c := comparePart(partsA[i], partsB[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(partsA) < len(partsB):
		return -1
	case len(partsA) > len(partsB):
		return 1
	}
	return 0
}

// comparePart orders two version parts: numbers by value and below
// text, text by its bytes.
func comparePart(x, y string) int {
	numX, numY := isDigits(x), isDigits(y)
	switch {
	case numX && numY:
		x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
		if len(x) != len(y) {
			if len(x) < len(y) {
				return -1
			}
			return 1
		}
	case numX:
		return -1
	case numY:
		return 1
	}
	return strings.Compare(x, y)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// assertNoExternalConfig refuses an archive that carries a custom.txt (or
// the marker that one belongs there): the generic Companion must take no
// configuration from its files.
func (s *Service) assertNoExternalConfig(ctx context.Context, file string) error {
	carries := func(entry string) bool {
		base := path.Base(strings.ToLower(strings.ReplaceAll(entry, `\`, "/")))
		return base == "custom.txt" || base == ".custom-txt-here"
	}
	switch {
	case strings.HasSuffix(file, ".zip"):
		archive, err := zip.OpenReader(file)
		if err != nil {
			return errors.New("ADM-ZIP: Invalid or unsupported zip format. No END header found")
		}
		defer archive.Close()
		seen := map[string]bool{}
		for _, f := range archive.File {
			if seen[f.Name] {
				return errors.New(`ADM-ZIP: Duplicate entry name "` + f.Name + `"`)
			}
			seen[f.Name] = true
		}
		for _, f := range archive.File {
			if carries(f.Name) {
				return errors.New("generic_agent_release_external_config")
			}
		}
	case strings.HasSuffix(file, ".tar.gz"):
		listed, err := s.opts.ListTar(ctx, file)
		if err != nil {
			return errors.New("generic_agent_release_archive_invalid")
		}
		for _, line := range reLineBreak.Split(listed, -1) {
			if carries(line) {
				return errors.New("generic_agent_release_external_config")
			}
		}
	}
	return nil
}

// response is what a request to GitHub got: the status, and whether the
// body was larger than asked for.
type response struct {
	status   int
	tooLarge bool
}

// getSmall is get for a body of at most limit bytes that is kept in memory.
func (s *Service) getSmall(ctx context.Context, address, accept string, limit int64) (response, []byte, error) {
	var body bytes.Buffer
	res, err := s.get(ctx, address, accept, 0, &body, limit)
	return res, body.Bytes(), err
}

// get fetches address over HTTPS, writes the body of a 200 into dst, at
// most limit bytes of it, and follows up to three redirects
// (301, 302, 307, 308) to GitHub's hosts. accept replaces the Accept
// header of the API when it is not empty. A request that has been silent
// for 30 seconds ends with generic_agent_release_timeout.
func (s *Service) get(ctx context.Context, address, accept string, redirects int, dst io.Writer, limit int64) (response, error) {
	target, err := url.Parse(address)
	if err != nil {
		return response{}, errors.New("Invalid URL")
	}
	if target.Scheme != "https" {
		return response{}, fmt.Errorf("Protocol %q not supported. Expected \"https:\"", target.Scheme+":")
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return response{}, errors.New("Invalid URL")
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/vnd.github+json")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	res, err := s.opts.HTTP.RoundTrip(req)
	if err != nil {
		return response{}, requestError(err, target)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		if location := res.Header.Get("Location"); location != "" {
			if redirects >= 3 {
				return response{}, errors.New("generic_agent_release_redirect_limit")
			}
			next, err := target.Parse(location)
			if err != nil {
				return response{}, errors.New("Invalid URL")
			}
			allowed := ResolveAllowedGithubHost(next.Hostname())
			if allowed == "" {
				return response{}, errors.New("generic_agent_release_redirect_host_invalid")
			}
			if port := next.Port(); port != "" {
				next.Host = allowed + ":" + port
			} else {
				next.Host = allowed
			}
			return s.get(ctx, next.String(), accept, redirects+1, dst, limit)
		}
	}
	if res.StatusCode != http.StatusOK {
		return response{status: res.StatusCode}, nil
	}
	timer := time.AfterFunc(idleTimeout, func() { cancel(errTimeout) })
	defer timer.Stop()
	size := int64(0)
	buf := make([]byte, 64*1024)
	for {
		n, err := res.Body.Read(buf)
		if n > 0 {
			timer.Reset(idleTimeout)
			if size += int64(n); size > limit {
				return response{status: res.StatusCode, tooLarge: true}, nil
			}
			if _, err := dst.Write(buf[:n]); err != nil {
				return response{}, err
			}
		}
		if errors.Is(err, io.EOF) {
			return response{status: res.StatusCode}, nil
		}
		if err != nil {
			if errors.Is(context.Cause(ctx), errTimeout) {
				return response{}, errTimeout
			}
			return response{}, requestError(err, target)
		}
	}
}

var errTimeout = errors.New("generic_agent_release_timeout")

// requestError words a failed request the way Node's https module did
// where the cause is common: a name that does not resolve and a refused
// connection. Other errors keep Go's text.
func requestError(err error, target *url.URL) error {
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return fmt.Errorf("getaddrinfo ENOTFOUND %s", target.Hostname())
	case errors.Is(err, syscall.ECONNREFUSED):
		var opErr *net.OpError
		if errors.As(err, &opErr) && opErr.Addr != nil {
			return fmt.Errorf("connect ECONNREFUSED %s", opErr.Addr.String())
		}
		return errors.New("connect ECONNREFUSED")
	case errors.Is(err, context.DeadlineExceeded):
		return errTimeout
	}
	return err
}

// parseJSON is JSON.parse of a downloaded file, with V8's message for
// text that is no JSON.
func parseJSON(body []byte) (any, error) {
	text := []byte(decodeUTF8(body))
	v, err := goapi.Parse(text)
	if err != nil {
		if _, jsErr := branding.ParseJSON(text); jsErr != nil {
			return nil, errors.New(branding.Message(jsErr))
		}
		return nil, err
	}
	return v, nil
}

// jsString is String(v || fallback).
func jsString(v any, fallback string) string {
	if !goapi.Truthy(v) {
		return fallback
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	case []any:
		parts := make([]string, len(t))
		for i, el := range t {
			if el != nil {
				parts[i] = jsString(el, "")
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// jsTrim is String.prototype.trim.
func jsTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		switch r {
		case '\t', '\n', '\v', '\f', '\r', ' ', 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
			return true
		}
		return r >= 0x2000 && r <= 0x200A
	})
}

// decodeUTF8 reads bytes as UTF-8 text, each byte that is no part of a
// character becoming U+FFFD.
func decodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var out strings.Builder
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		out.WriteRune(r)
		b = b[size:]
	}
	return out.String()
}

// decodeBase64 is Buffer.from(text, 'base64'): both alphabets, everything
// that is no base64 character skipped, the end at the first "=", and a
// last group of two or three characters giving one or two bytes.
func decodeBase64(text string) []byte {
	var out []byte
	var group [4]byte
	n := 0
	for i := 0; i < len(text) && text[i] != '='; i++ {
		v, ok := base64Value(text[i])
		if !ok {
			continue
		}
		group[n] = v
		n++
		if n == 4 {
			out = append(out, group[0]<<2|group[1]>>4, group[1]<<4|group[2]>>2, group[2]<<6|group[3])
			n = 0
		}
	}
	switch n {
	case 2:
		out = append(out, group[0]<<2|group[1]>>4)
	case 3:
		out = append(out, group[0]<<2|group[1]>>4, group[1]<<4|group[2]>>2)
	}
	return out
}

func base64Value(c byte) (byte, bool) {
	switch {
	case c >= 'A' && c <= 'Z':
		return c - 'A', true
	case c >= 'a' && c <= 'z':
		return c - 'a' + 26, true
	case c >= '0' && c <= '9':
		return c - '0' + 52, true
	case c == '+' || c == '-':
		return 62, true
	case c == '/' || c == '_':
		return 63, true
	}
	return 0, false
}

// fsError words a file error as Node does: "EACCES: permission denied,
// mkdir '/x'".
func fsError(err error, call, path, dest string) error {
	code, text := "", ""
	switch {
	case errors.Is(err, os.ErrNotExist):
		code, text = "ENOENT", "no such file or directory"
	case errors.Is(err, syscall.ENOTEMPTY), errors.Is(err, syscall.EEXIST):
		code, text = "ENOTEMPTY", "directory not empty"
	case errors.Is(err, os.ErrPermission):
		code, text = "EACCES", "permission denied"
	case errors.Is(err, syscall.ENOSPC):
		code, text = "ENOSPC", "no space left on device"
	default:
		return err
	}
	message := code + ": " + text + ", " + call + " '" + path + "'"
	if dest != "" {
		message += " -> '" + dest + "'"
	}
	return errors.New(message)
}
