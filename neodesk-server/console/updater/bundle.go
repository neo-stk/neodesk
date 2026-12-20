package updater

import (
	"archive/tar"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// An appliance bundle packs everything one version of the NeoDesk VM appliance
// installs: install/neodesk.sh, dist/neodesk-server-VERSION-linux-ARCH (+ .sha256),
// appliance/apply.sh, and appliance/rootfs/. Its first tar member is bundle.json,
// its second is bundle.json.sig (ed25519 signature over bundle.json), and every
// remaining member is a regular file listed in bundle.json with exact size and
// SHA-256. No traversal, symlinks, or unlisted entries are permitted.
const (
	BundleProduct    = "neodesk-appliance"
	BundleManifest   = "bundle.json"
	BundleSignature  = "bundle.json.sig"
	MaxBundleBytes   = 2 << 30
	maxBundleMembers = 4096
)

// bundleFileLimit caps the overall tar size (content plus tar headers).
var bundleFileLimit int64 = MaxBundleBytes + 1<<20

// Errors returned by bundle verification and extraction.
var (
	ErrNoKey        = errors.New("no release public key is configured")
	ErrBadSignature = errors.New("the bundle signature does not verify against the release key")
	ErrBadBundle    = errors.New("the update bundle does not check")
)

// BundleManifestData is bundle.json inside an appliance bundle.
type BundleManifestData struct {
	SchemaVersion int          `json:"schema_version"`
	Product       string       `json:"product"`
	Version       string       `json:"version"`
	Commit        string       `json:"commit"`
	Arch          string       `json:"arch"`
	CreatedAt     time.Time    `json:"created_at"`
	Files         []BundleFile `json:"files"`
}

// BundleFile describes one regular file entry inside a bundle.
type BundleFile struct {
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// BundleName returns the release asset filename of a version's appliance bundle.
func BundleName(version, arch string) string {
	return BundleProduct + "-" + version + "-linux-" + arch + ".tar"
}

// bundlePath allows clean relative slash-separated paths up to 10 segments deep,
// with no leading slash, no dot segments, and only safe filename characters.
var bundlePath = regexp.MustCompile(`^[A-Za-z0-9_+-][A-Za-z0-9._+-]*(/[A-Za-z0-9_+-][A-Za-z0-9._+-]*){0,9}$`)

// ParsePrivateKey reads an ed25519 signing key in PKCS#8 PEM format, or a raw
// 32-byte seed or 64-byte private key encoded in base64.
func ParsePrivateKey(raw []byte) (ed25519.PrivateKey, error) {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return nil, errors.New("signing key is empty")
	}
	if block, _ := pem.Decode([]byte(text)); block != nil {
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("signing key is a PEM block but not a PKCS#8 private key")
		}
		key, ok := parsed.(ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("signing key is not an ed25519 key")
		}
		return key, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, errors.New("signing key is neither PKCS#8 PEM nor base64")
	}
	switch len(decoded) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(decoded), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(decoded), nil
	default:
		return nil, fmt.Errorf("signing key has %d bytes, expected 32 or 64", len(decoded))
	}
}

// PrivateKeyPEM encodes an ed25519 private key as PKCS#8 PEM.
func PrivateKeyPEM(key ed25519.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// PublicKeyBase64 encodes an ed25519 public key in the raw 32-byte base64
// format used by updater.CompiledKeys and UPDATE_MANIFEST_PUBLIC_KEY.
func PublicKeyBase64(pub ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub)
}

func verifyBundleSignature(data, sig []byte, keys Keys) bool {
	if len(sig) == ed25519.SignatureSize {
		for _, k := range keys {
			if ed25519.Verify(k, data, sig) {
				return true
			}
		}
		return false
	}
	return VerifySignature(data, sig, keys)
}

func parseBundleManifest(data []byte, arch string) (*BundleManifestData, error) {
	var m BundleManifestData
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%w: bundle.json: %v", ErrBadBundle, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("%w: trailing data after bundle.json", ErrBadBundle)
	}
	switch {
	case m.SchemaVersion != 1:
		return nil, fmt.Errorf("%w: schema_version %d", ErrBadBundle, m.SchemaVersion)
	case m.Product != BundleProduct:
		return nil, fmt.Errorf("%w: product %q", ErrBadBundle, m.Product)
	case !reVersion.MatchString(m.Version):
		return nil, fmt.Errorf("%w: version %q", ErrBadBundle, m.Version)
	case arch != "" && m.Arch != arch:
		return nil, fmt.Errorf("%w: bundle is for %s, this machine is %s", ErrBadBundle, m.Arch, arch)
	case len(m.Files) == 0 || len(m.Files) > maxBundleMembers:
		return nil, fmt.Errorf("%w: %d files", ErrBadBundle, len(m.Files))
	}
	seen := map[string]bool{}
	var total int64
	for _, f := range m.Files {
		if !bundlePath.MatchString(f.Name) || strings.Contains(f.Name, "..") ||
			f.Name == BundleManifest || f.Name == BundleSignature ||
			seen[f.Name] || !reSHA256.MatchString(f.SHA256) || f.SizeBytes < 0 {
			return nil, fmt.Errorf("%w: file %q", ErrBadBundle, f.Name)
		}
		seen[f.Name] = true
		total += f.SizeBytes
	}
	if total > MaxBundleBytes {
		return nil, fmt.Errorf("%w: %d bytes exceeds limit", ErrBadBundle, total)
	}
	return &m, nil
}

func readBundle(r io.Reader, keys Keys, arch string, put func(BundleFile, io.Reader) error) (*BundleManifestData, error) {
	if len(keys) == 0 {
		return nil, ErrNoKey
	}
	tr := tar.NewReader(io.LimitReader(r, bundleFileLimit))
	readMeta := func(want string) ([]byte, error) {
		h, err := tr.Next()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadBundle, err)
		}
		if h.Name != want || h.Typeflag != tar.TypeReg || h.Size < 0 || h.Size > maxManifestBytes {
			return nil, fmt.Errorf("%w: %s must come first", ErrBadBundle, want)
		}
		return io.ReadAll(io.LimitReader(tr, maxManifestBytes+1))
	}
	data, err := readMeta(BundleManifest)
	if err != nil {
		return nil, err
	}
	sig, err := readMeta(BundleSignature)
	if err != nil {
		return nil, err
	}
	if !verifyBundleSignature(data, sig, keys) {
		return nil, ErrBadSignature
	}
	m, err := parseBundleManifest(data, arch)
	if err != nil {
		return nil, err
	}
	want := make(map[string]BundleFile, len(m.Files))
	for _, f := range m.Files {
		want[f.Name] = f
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadBundle, err)
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		f, ok := want[h.Name]
		if !ok || h.Typeflag != tar.TypeReg || h.Size != f.SizeBytes {
			return nil, fmt.Errorf("%w: unexpected entry %q", ErrBadBundle, h.Name)
		}
		delete(want, h.Name)
		sum := sha256.New()
		body := io.TeeReader(tr, sum)
		if put != nil {
			if err := put(f, body); err != nil {
				return nil, err
			}
		}
		if _, err := io.Copy(io.Discard, body); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadBundle, err)
		}
		if hex.EncodeToString(sum.Sum(nil)) != f.SHA256 {
			return nil, fmt.Errorf("%w: %s does not match its SHA-256", ErrBadBundle, f.Name)
		}
	}
	if len(want) > 0 {
		missing := make([]string, 0, len(want))
		for n := range want {
			missing = append(missing, n)
		}
		sort.Strings(missing)
		return nil, fmt.Errorf("%w: missing %s", ErrBadBundle, strings.Join(missing, ", "))
	}
	return m, nil
}

// CheckBundle verifies the bundle file's signature, manifest, and every member's
// size and SHA-256 without extracting anything.
func CheckBundle(file string, keys Keys, arch string) (*BundleManifestData, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readBundle(f, keys, arch, nil)
}

// ExtractBundle verifies the bundle at file and extracts its members into dir,
// which must not exist yet. If any check fails, dir is removed.
func ExtractBundle(file, dir string, keys Keys, arch string) (*BundleManifestData, error) {
	in, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	cleanDir := filepath.Clean(dir)
	m, err := readBundle(in, keys, arch, func(f BundleFile, r io.Reader) error {
		target := filepath.Join(cleanDir, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(target, cleanDir+string(filepath.Separator)) {
			return fmt.Errorf("%w: %q escapes target folder", ErrBadBundle, f.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if path.Ext(f.Name) == "" || strings.HasSuffix(f.Name, ".sh") {
			mode = 0o700
		}
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, r); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return m, nil
}

// WriteBundle writes a signed appliance bundle containing every regular file
// under dir.
func WriteBundle(out io.Writer, dir string, m BundleManifestData, key ed25519.PrivateKey) error {
	var names []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		names = append(names, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(names)
	m.SchemaVersion, m.Product, m.Files = 1, BundleProduct, nil
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC().Truncate(time.Second)
	}
	for _, n := range names {
		full := filepath.Join(dir, filepath.FromSlash(n))
		sum, size, err := bundleFileSum(full)
		if err != nil {
			return err
		}
		m.Files = append(m.Files, BundleFile{Name: n, SizeBytes: size, SHA256: sum})
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if _, err := parseBundleManifest(data, ""); err != nil {
		return err
	}
	tw := tar.NewWriter(out)
	add := func(name string, size int64, body io.Reader) error {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     size,
			Typeflag: tar.TypeReg,
			ModTime:  m.CreatedAt,
			Format:   tar.FormatPAX,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := io.Copy(tw, body)
		return err
	}
	if err := add(BundleManifest, int64(len(data)), bytes.NewReader(data)); err != nil {
		return err
	}
	sig := ed25519.Sign(key, data)
	if err := add(BundleSignature, int64(len(sig)), bytes.NewReader(sig)); err != nil {
		return err
	}
	for _, f := range m.Files {
		in, err := os.Open(filepath.Join(dir, filepath.FromSlash(f.Name)))
		if err != nil {
			return err
		}
		err = add(f.Name, f.SizeBytes, in)
		in.Close()
		if err != nil {
			return err
		}
	}
	return tw.Close()
}

func bundleFileSum(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
