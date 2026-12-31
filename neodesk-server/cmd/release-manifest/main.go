// Command release-manifest writes the files that make a folder of
// neodesk-server binaries a release the in-app updater installs
// (console/updater): manifest.json, manifest.sig when a signing key is
// given, and SHA256SUMS in the form "sha256sum -c" reads.
//
//	go run ./cmd/release-manifest -dir dist -version 3.6.0 -commit <sha> -branch main
//
// The signing key is in NEODESK_RELEASE_SIGNING_KEY: a PKCS#8 PEM
// private key, as "openssl genpkey -algorithm ed25519" writes it, or the
// ed25519 seed (32 bytes) or private key (64 bytes) in base64; it is never
// taken from the command line. The written signature must verify against
// the release keys compiled into the updater (updater.CompiledKeys) and
// -verify-key (public keys in base64, comma separated), as the updater
// checks it. While a key is compiled in, a release without a signing key
// is refused: no install would take it.
//
// The installers and compose files the release workflow puts into the
// folder (installerFiles) are release files too: SHA256SUMS lists them
// with the binaries and the manifest, and SHA256SUMS.sig is the release
// key's signature of that list (updater.SumsPayload), which the scripts
// check before they update themselves from a release. So are the source
// archive with the shared UI kit (scripts/source-archive.sh), for
// packagers, and docker-images.txt, the digests of the release's Docker
// images, by which neodesk-docker.sh pulls them. The manifest names the
// binaries only, as installed updaters read it.
//
// With -check the command writes nothing: it checks an existing release
// folder (the manifest's form, every binary's SHA-256 and size, the
// signature against the compiled keys and -verify-key, and SHA256SUMS
// with its signature).
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
)

var reBinary = regexp.MustCompile(`^neodesk-server-([a-z0-9]+)-([a-z0-9]+)(\.exe)?$`)

// reSource is the source archive of scripts/source-archive.sh.
var reSource = regexp.MustCompile(`^neodesk-[0-9][0-9A-Za-z.+-]*-source\.tar\.gz$`)

// reVMImage matches the VM appliance image formats and package list.
var reVMImage = regexp.MustCompile(`^neodesk-[0-9][0-9A-Za-z.+-]*-amd64\.(qcow2|raw\.xz|ova|vhdx\.zip|packages\.txt)$`)

// reApplianceBundle matches signed VM appliance update bundles.
var reApplianceBundle = regexp.MustCompile(`^neodesk-appliance-[0-9][0-9A-Za-z.+-]*-linux-(amd64|arm64)\.tar$`)

func main() {
	if err := run(os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "release-manifest:", err)
		os.Exit(1)
	}
}

func run(args []string, getenv func(string) string, out io.Writer) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "keygen":
			return runKeygen(args[1:], out)
		case "bundle":
			return runBundle(args[1:], getenv, out)
		case "bundle-verify":
			return runBundleVerify(args[1:], out)
		default:
			return fmt.Errorf("unknown subcommand %q (expected keygen, bundle, or bundle-verify)", args[0])
		}
	}
	fs := flag.NewFlagSet("release-manifest", flag.ContinueOnError)
	dir := fs.String("dir", "dist", "folder with the binaries; the files are written there")
	version := fs.String("version", "", "version of the release, X.Y.Z")
	commit := fs.String("commit", "", "commit the binaries were built from, 40 hex digits")
	branch := fs.String("branch", "main", "branch of the channel: main (stable) or dev (development)")
	owner := fs.String("owner", "neo-stk", "GitHub owner the release is published under")
	repo := fs.String("repo", "neodesk", "GitHub repository the release is published in")
	minRollback := fs.String("min-rollback", "", "oldest version this release can be rolled back to (optional)")
	created := fs.String("created", "", "time of the release, RFC 3339 (default: now)")
	verifyKey := fs.String("verify-key", "", "public keys to check the signature against, base64, comma separated")
	check := fs.Bool("check", false, "check the release folder instead of writing it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *check {
		return checkRelease(*dir, *owner, *repo, *branch, *verifyKey, out)
	}
	if *created == "" {
		*created = time.Now().UTC().Format(time.RFC3339)
	}
	manifest := updater.Manifest{
		SchemaVersion: 1, Product: updater.Product, Version: *version, Channel: updater.ChannelOf(*branch),
		Created: *created, MinRollbackVersion: *minRollback, Owner: *owner, Repo: *repo, Branch: *branch,
		SHA: strings.ToLower(*commit),
	}
	entries, err := os.ReadDir(*dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		m := reBinary.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		sum, size, err := hashFile(filepath.Join(*dir, e.Name()))
		if err != nil {
			return err
		}
		manifest.Files = append(manifest.Files, updater.ManifestFile{Path: e.Name(), SHA256: sum, Size: size, OS: m[1], Arch: m[2]})
	}
	sort.Slice(manifest.Files, func(i, j int) bool { return manifest.Files[i].Path < manifest.Files[j].Path })
	text, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	text = append(text, '\n')
	if _, err := updater.ParseManifest(text, updater.ManifestRules{Owner: *owner, Repo: *repo, Branch: *branch}); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*dir, "manifest.json"), text, 0o644); err != nil {
		return err
	}
	written := []string{"manifest.json"}

	var key ed25519.PrivateKey
	payload := updater.CanonicalPayload(manifest.Signed())
	compiled, extra := updater.CompiledKeys(), updater.ParseKeys(*verifyKey)
	if seed := strings.TrimSpace(getenv("NEODESK_RELEASE_SIGNING_KEY")); seed != "" {
		key, err = privateKey(seed)
		if err != nil {
			return err
		}
		sig := base64.StdEncoding.EncodeToString(ed25519.Sign(key, payload)) + "\n"
		if len(compiled) > 0 && !updater.VerifySignature(payload, []byte(sig), compiled) {
			return errors.New("the signature does not verify against the release key compiled into the updater: the signing key is not the release key")
		}
		if *verifyKey != "" && !updater.VerifySignature(payload, []byte(sig), extra) {
			return errors.New("the signature does not verify against -verify-key")
		}
		if err := os.WriteFile(filepath.Join(*dir, "manifest.sig"), []byte(sig), 0o644); err != nil {
			return err
		}
		written = append(written, "manifest.sig")
		fmt.Fprintf(out, "signed with the key %s\n", base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
	} else if len(compiled) > 0 || *verifyKey != "" {
		return errors.New("NEODESK_RELEASE_SIGNING_KEY is not set, and the updater refuses a release without a signature")
	} else {
		fmt.Fprintln(out, "NEODESK_RELEASE_SIGNING_KEY is not set: the release is not signed")
	}

	names := append([]string{}, written...)
	for _, f := range manifest.Files {
		names = append(names, f.Path)
	}
	if err := writeFileList(*dir, names, key); err != nil {
		return err
	}
	fmt.Fprintf(out, "wrote manifest.json (%d binaries), SHA256SUMS%s\n", len(manifest.Files),
		map[bool]string{true: ", manifest.sig, SHA256SUMS.sig"}[len(written) > 1])
	return nil
}

// installerFiles are the files of install/ that the release workflow puts
// next to the binaries, for the scripts to take from the release, and the
// list of the release's Docker images it writes there.
var installerFiles = []string{
	"install.sh", "neodesk.sh", "neodesk.ps1", "neodesk-docker.sh",
	"docker-compose.single.yml", "docker-compose.quick.single.yml", "docker-compose.quick.single.macvlan.yml",
	"docker-compose.relay-node.yml", "docker-images.txt",
}

// releaseFiles are the installer files and source archives in dir.
func releaseFiles(dir string) ([]string, error) {
	var names []string
	for _, name := range installerFiles {
		if st, err := os.Stat(filepath.Join(dir, name)); err == nil && st.Mode().IsRegular() {
			names = append(names, name)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		if reSource.MatchString(name) || reVMImage.MatchString(name) || reApplianceBundle.MatchString(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// writeFileList writes SHA256SUMS for names and the release files in dir
// (releaseFiles), and SHA256SUMS.sig, the signature of the list with key,
// unless key is nil.
func writeFileList(dir string, names []string, key ed25519.PrivateKey) error {
	files, err := releaseFiles(dir)
	if err != nil {
		return err
	}
	names = append(append([]string{}, names...), files...)
	sort.Strings(names)
	var sums strings.Builder
	for _, name := range names {
		sum, _, err := hashFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		sums.WriteString(sum + "  " + name + "\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o644); err != nil {
		return err
	}
	sigPath := filepath.Join(dir, "SHA256SUMS.sig")
	if key == nil {
		if err := os.Remove(sigPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(key, updater.SumsPayload([]byte(sums.String())))) + "\n"
	return os.WriteFile(sigPath, []byte(sig), 0o644)
}

// checkFileList checks the folder's SHA256SUMS: it lists every installer
// file and source archive in dir with the file's SHA-256, and
// SHA256SUMS.sig verifies against one of the keys (with no keys, the
// signature is not checked).
func checkFileList(dir string, keys updater.Keys) error {
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		return err
	}
	files, err := releaseFiles(dir)
	if err != nil {
		return err
	}
	for _, name := range files {
		want := updater.SumOf(sums, name)
		if want == "" {
			return fmt.Errorf("SHA256SUMS does not list %s", name)
		}
		if got, _, err := hashFile(filepath.Join(dir, name)); err != nil || got != want {
			return fmt.Errorf("%s does not match SHA256SUMS", name)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	sig, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS.sig"))
	if err != nil {
		return fmt.Errorf("the release has no SHA256SUMS.sig: %w", err)
	}
	if !updater.VerifySignature(updater.SumsPayload(sums), sig, keys) {
		return errors.New("SHA256SUMS.sig does not verify against the release key")
	}
	return nil
}

// privateKey reads the signing key: an ed25519 key in a PKCS#8 PEM block,
// or a seed of 32 bytes or a private key of 64 bytes in base64.
func privateKey(text string) (ed25519.PrivateKey, error) {
	if block, _ := pem.Decode([]byte(text)); block != nil {
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("NEODESK_RELEASE_SIGNING_KEY is a PEM block but no PKCS#8 private key")
		}
		key, ok := parsed.(ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("NEODESK_RELEASE_SIGNING_KEY is no ed25519 key")
		}
		return key, nil
	}
	raw, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, errors.New("NEODESK_RELEASE_SIGNING_KEY is not base64")
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(raw), nil
	}
	return nil, fmt.Errorf("NEODESK_RELEASE_SIGNING_KEY has %d bytes, expected 32 or 64", len(raw))
}

func hashFile(path string) (string, int64, error) {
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

// checkRelease checks a release folder as the updater would.
func checkRelease(dir, owner, repo, branch, keys string, out io.Writer) error {
	text, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return err
	}
	m, err := updater.ParseManifest(text, updater.ManifestRules{Owner: owner, Repo: repo, Branch: branch})
	if err != nil {
		return err
	}
	for _, f := range m.Files {
		sum, size, err := hashFile(filepath.Join(dir, f.Path))
		if err != nil {
			return err
		}
		if sum != f.SHA256 || (f.Size != 0 && size != f.Size) {
			return fmt.Errorf("%s does not match the manifest", f.Path)
		}
	}
	var sig []byte
	if data, err := os.ReadFile(filepath.Join(dir, "manifest.sig")); err == nil {
		sig = data
	}
	payload := updater.CanonicalPayload(m.Signed())
	trust := updater.EvaluateTrust(payload, sig, updater.CompiledKeys(), false)
	if !trust.OK {
		return errors.New(trust.Reason)
	}
	if keys != "" && (sig == nil || !updater.VerifySignature(payload, sig, updater.ParseKeys(keys))) {
		return errors.New("the signature does not verify against -verify-key")
	}
	listKeys := updater.CompiledKeys()
	if keys != "" {
		listKeys = append(listKeys, updater.ParseKeys(keys)...)
	}
	if err := checkFileList(dir, listKeys); err != nil {
		return err
	}
	fmt.Fprintf(out, "release %s (%s) of %s/%s: %d binaries match, signature: %s\n", m.Version, m.SHA[:7], owner, repo, len(m.Files),
		map[bool]string{true: "verified", false: "not verified (" + trust.Code + ")"}[trust.Verified])
	return nil
}

// runKeygen writes a fresh Ed25519 signing key pair to -out:
// release-signing-key.pem (PKCS#8 PEM, mode 0600) and release-key.pub (raw
// 32-byte base64, matching updater.CompiledKeys).
func runKeygen(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	outDir := fs.String("out", "", "folder for release-signing-key.pem and release-key.pub")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *outDir == "" {
		return errors.New("-out is required")
	}
	if err := os.MkdirAll(*outDir, 0o700); err != nil {
		return err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	privPEM, err := updater.PrivateKeyPEM(priv)
	if err != nil {
		return err
	}
	pubText := updater.PublicKeyBase64(pub) + "\n"
	keyPath := filepath.Join(*outDir, "release-signing-key.pem")
	f, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(privPEM); err != nil {
		f.Close()
		_ = os.Remove(keyPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(keyPath)
		return err
	}
	pubPath := filepath.Join(*outDir, "release-key.pub")
	if err := os.WriteFile(pubPath, []byte(pubText), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s\n", strings.TrimSpace(pubText))
	return nil
}

// runBundle packs and signs an appliance bundle from -dir into -out using
// NEODESK_RELEASE_SIGNING_KEY (or RELEASE_SIGNING_KEY as fallback).
func runBundle(args []string, getenv func(string) string, out io.Writer) error {
	fs := flag.NewFlagSet("bundle", flag.ContinueOnError)
	dir := fs.String("dir", "", "staged folder containing install/, dist/, appliance/")
	version := fs.String("version", "", "release version, e.g. 4.1.0")
	commit := fs.String("commit", "", "git commit SHA")
	arch := fs.String("arch", "amd64", "target architecture: amd64 or arm64")
	outFile := fs.String("out", "", "output tar file path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" || *version == "" || *outFile == "" {
		return errors.New("-dir, -version, and -out are required")
	}
	if *arch != "amd64" && *arch != "arm64" {
		return fmt.Errorf("-arch %q must be amd64 or arm64", *arch)
	}
	rawKey := strings.TrimSpace(getenv("NEODESK_RELEASE_SIGNING_KEY"))
	if rawKey == "" {
		rawKey = strings.TrimSpace(getenv("RELEASE_SIGNING_KEY"))
	}
	if rawKey == "" {
		return errors.New("NEODESK_RELEASE_SIGNING_KEY is empty: refusing to build an unsigned bundle")
	}
	key, err := privateKey(rawKey)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(*outFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	m := updater.BundleManifestData{
		Version:   *version,
		Commit:    *commit,
		Arch:      *arch,
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	err = updater.WriteBundle(f, *dir, m, key)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(*outFile)
		return err
	}
	fmt.Fprintf(out, "wrote %s (%s, %s)\n", *outFile, *version, *arch)
	return nil
}

// runBundleVerify checks a signed appliance bundle's signature, manifest, and
// member hashes against -key (path or base64 public key) or updater.CompiledKeys.
func runBundleVerify(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("bundle-verify", flag.ContinueOnError)
	file := fs.String("file", "", "bundle tar file to verify")
	arch := fs.String("arch", "", "expected architecture (optional)")
	keyArg := fs.String("key", "", "public key file or base64 key (default: compiled release keys)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *file == "" {
		return errors.New("-file is required")
	}
	keys := updater.CompiledKeys()
	if strings.TrimSpace(*keyArg) != "" {
		raw := strings.TrimSpace(*keyArg)
		if data, err := os.ReadFile(raw); err == nil {
			raw = string(data)
		}
		keys = updater.ParseKeys(raw)
	}
	m, err := updater.CheckBundle(*file, keys, *arch)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "verified %s %s (%s): %d files\n", m.Product, m.Version, m.Arch, len(m.Files))
	return nil
}
