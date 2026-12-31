package wazuh

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The agent packages NeoDesk names to a device (docs/wazuh-agent-job.md).
//
// A package is named only with a SHA-512 the server read itself over TLS
// from packages.wazuh.com: for the Windows MSI and the rpm packages from
// Wazuh's checksum files (4.x/checksums/wazuh/<version>/<file>.sha512),
// for the deb packages from Wazuh's apt index
// (4.x/apt/dists/stable/main/binary-<arch>/Packages.gz), which is what
// apt itself checks a package against. The checksum files of the 4.10.5
// rpm and macOS packages don't match the files Wazuh serves since it
// uploaded them again (measured on 2026-12-23), and there is no other
// SHA-512 to read: Wazuh's yum index has a SHA-256 only, macOS has no
// index. Those four are left out of the table (unmatchedPackages), so a
// device that needs one on a 4.10.5 manager is told there is no package
// rather than failing its download. The apt index matches the deb.
// A package whose hash the server could not read is not named, and the
// device can't install that version.
//
// What Wazuh's checksum files look like (read on 2026-12-08 for 4.14.11
// and 4.10.5): one line, the SHA-512 in hex, two spaces and the name the
// file was hashed under, which is the package's own name for the deb and
// rpm packages and for the 4.14.11 pkg, "dist/<name>" for the 4.14.11
// MSI, "/tmp/<name>" for the 4.10.5 MSI and a build machine's path for
// the 4.10.5 pkg. So the last part of that path must be the package's
// name (checksumOf). The checksum files carry no size: the size of a
// package hashed there comes from Wazuh's answer to a HEAD request for
// the package itself (packageSizeOf), and stays out when that fails.
//
// A server without a way to packages.wazuh.com names its packages by
// hand in <data dir>/wazuh/agent-packages.json, a list of
// {"os", "arch", "format", "version", "url", "sha512", "size"}: the
// address is then a mirror of the admin's (https). When the file exists
// the server reads nothing from Wazuh.

// AgentPackage is one agent package of the job's package list.
type AgentPackage struct {
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	Format  string `json:"format"`
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA512  string `json:"sha512"`
	Size    int64  `json:"size,omitempty"`
}

const (
	// packagesBase is where Wazuh 4.x keeps its packages.
	packagesBase = "https://packages.wazuh.com/4.x/"
	// packagesTTL is how long a version's package list is kept,
	// shortPackagesTTL how long one that lacks a package whose hash could
	// not be read.
	packagesTTL      = 24 * time.Hour
	shortPackagesTTL = 2 * time.Minute
	// maxChecksumFile and maxAptIndex bound what is read from Wazuh.
	maxChecksumFile = 4 << 10
	maxAptIndex     = 4 << 20
	maxAptIndexText = 64 << 20
	// HandPackagesFile is the hand-named list in the data folder.
	HandPackagesFile = "agent-packages.json"
)

var sha512Pattern = regexp.MustCompile(`^[0-9a-f]{128}$`)

// packageFile is a package of a version on packages.wazuh.com and how
// its hash is read.
type packageFile struct {
	AgentPackage
	// path below packagesBase
	path string
	// aptArch is the apt index's architecture for a deb, "" otherwise
	aptArch string
	file    string
}

// unmatchedPackages are the files whose checksum file on packages.wazuh.com
// doesn't match the file Wazuh serves, with no other source of a hash.
var unmatchedPackages = map[string]bool{"wazuh-agent-4.10.5-1.intel64.pkg": true, "wazuh-agent-4.10.5-1.arm64.pkg": true,
	"wazuh-agent-4.10.5-1.x86_64.rpm": true, "wazuh-agent-4.10.5-1.aarch64.rpm": true}

// packageFiles are the agent packages of version v NeoDesk installs: the
// MSI for Windows (32-bit, for both architectures), the pkg for macOS on
// Intel and Apple silicon, deb and rpm for Linux on x86_64 and aarch64;
// without unmatchedPackages.
func packageFiles(v Version) []packageFile {
	ver := v.String()
	mk := func(os, arch, format, path, aptArch string) packageFile {
		return packageFile{AgentPackage: AgentPackage{OS: os, Arch: arch, Format: format, Version: ver, URL: packagesBase + path},
			path: path, aptArch: aptArch, file: path[strings.LastIndex(path, "/")+1:]}
	}
	all := []packageFile{
		mk("windows", "any", "msi", "windows/wazuh-agent-"+ver+"-1.msi", ""),
		mk("macos", "x86_64", "pkg", "macos/wazuh-agent-"+ver+"-1.intel64.pkg", ""),
		mk("macos", "aarch64", "pkg", "macos/wazuh-agent-"+ver+"-1.arm64.pkg", ""),
		mk("linux", "x86_64", "deb", "apt/pool/main/w/wazuh-agent/wazuh-agent_"+ver+"-1_amd64.deb", "amd64"),
		mk("linux", "aarch64", "deb", "apt/pool/main/w/wazuh-agent/wazuh-agent_"+ver+"-1_arm64.deb", "arm64"),
		mk("linux", "x86_64", "rpm", "yum/wazuh-agent-"+ver+"-1.x86_64.rpm", ""),
		mk("linux", "aarch64", "rpm", "yum/wazuh-agent-"+ver+"-1.aarch64.rpm", ""),
	}
	out := all[:0]
	for _, f := range all {
		if !unmatchedPackages[f.file] {
			out = append(out, f)
		}
	}
	return out
}

// packageCache keeps each version's list for a while (packagesTTL).
type packageCache struct {
	mu   sync.Mutex
	list map[string]cachedPackages
}

type cachedPackages struct {
	until time.Time
	list  []AgentPackage
}

// ErrNoAgentPackage is a device for which NeoDesk can name no package.
var ErrNoAgentPackage = errors.New("wazuh: no agent package with a checked hash for this device")

// AgentPackages is the package list of version v for a device on os
// ("windows", "macos" or "linux"): every package whose hash the server read, or
// the hand-named ones.
func (s *Service) AgentPackages(ctx context.Context, v Version, os string) ([]AgentPackage, error) {
	all, err := s.agentPackages(ctx, v)
	if err != nil {
		return nil, err
	}
	out := []AgentPackage{}
	for _, p := range all {
		if p.OS == os && p.Version == v.String() {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, ErrNoAgentPackage
	}
	return out, nil
}

func (s *Service) agentPackages(ctx context.Context, v Version) ([]AgentPackage, error) {
	if hand, ok, err := s.handPackages(); ok || err != nil {
		return hand, err
	}
	key := v.String()
	s.packages.mu.Lock()
	if c, ok := s.packages.list[key]; ok && s.o.Now().Before(c.until) {
		s.packages.mu.Unlock()
		return c.list, nil
	}
	s.packages.mu.Unlock()
	list := s.readPackages(ctx, v)
	if len(list) == 0 {
		return nil, ErrNoAgentPackage
	}
	ttl := packagesTTL
	if len(list) < len(packageFiles(v)) {
		ttl = shortPackagesTTL
	}
	s.packages.mu.Lock()
	if s.packages.list == nil {
		s.packages.list = map[string]cachedPackages{}
	}
	s.packages.list[key] = cachedPackages{until: s.o.Now().Add(ttl), list: list}
	s.packages.mu.Unlock()
	return list, nil
}

// handPackages reads the hand-named list; ok is false when there is none.
func (s *Service) handPackages() ([]AgentPackage, bool, error) {
	if s.o.DataDir == "" {
		return nil, false, nil
	}
	raw, err := readHandFile(filepath.Join(s.o.DataDir, "wazuh", HandPackagesFile), maxHandFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, fmt.Errorf("wazuh: %s can't be used: %w", HandPackagesFile, err)
	}
	var list []AgentPackage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, true, fmt.Errorf("wazuh: %s is not a list of packages", HandPackagesFile)
	}
	for i, p := range list {
		if err := checkHandPackage(p); err != nil {
			return nil, true, fmt.Errorf("wazuh: %s, package %d: %w", HandPackagesFile, i+1, err)
		}
		list[i].SHA512 = strings.ToLower(p.SHA512)
	}
	return list, true, nil
}

func checkHandPackage(p AgentPackage) error {
	switch {
	case p.OS != "windows" && p.OS != "linux" && p.OS != "macos":
		return errors.New("os is windows, linux or macos")
	case p.Arch != "x86_64" && p.Arch != "aarch64" && p.Arch != "any":
		return errors.New("arch is x86_64, aarch64 or any")
	case p.Format != "msi" && p.Format != "deb" && p.Format != "rpm" && p.Format != "pkg":
		return errors.New("format is msi, deb, rpm or pkg")
	case !mirrorURL(p.URL):
		return errors.New("url is an https address with a host name and nothing else before the path")
	case !sha512Pattern.MatchString(strings.ToLower(p.SHA512)):
		return errors.New("sha512 is 128 hex digits")
	case p.Size < 0:
		return errors.New("size is a number of bytes")
	}
	if _, ok := ParseVersion(p.Version); !ok {
		return errors.New("version is X.Y.Z")
	}
	return nil
}

// readPackages reads the hashes of version v from packages.wazuh.com.
// A package whose hash can't be read is left out.
func (s *Service) readPackages(ctx context.Context, v Version) []AgentPackage {
	out := []AgentPackage{}
	indexes := map[string]map[string]aptEntry{}
	for _, f := range packageFiles(v) {
		hash, size := "", int64(0)
		if f.aptArch != "" {
			index, ok := indexes[f.aptArch]
			if !ok {
				index = s.readAptIndex(ctx, f.aptArch)
				indexes[f.aptArch] = index
			}
			if e, ok := index[f.file]; ok {
				hash, size = e.sha512, e.size
			}
		}
		if hash == "" {
			if hash = s.readChecksum(ctx, v, f.file); hash != "" {
				size = s.packageSizeOf(ctx, f.URL)
			}
		}
		if hash == "" {
			continue
		}
		p := f.AgentPackage
		p.SHA512, p.Size = hash, size
		out = append(out, p)
	}
	return out
}

// mirrorURL is an https address with a host, no user, no fragment, at
// most 2048 characters: what a package's address may be.
func mirrorURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= 2048 && u.Scheme == "https" && u.Host != "" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

// packagesHost is the only host the server reads Wazuh's metadata from,
// on every hop.
const packagesHost = "packages.wazuh.com"

// packagesHop checks one hop of a metadata read: https to
// packagesHost, on the standard port, nothing else.
func packagesHop(u *url.URL) error {
	if u.Scheme != "https" || u.Hostname() != packagesHost || (u.Port() != "" && u.Port() != "443") || u.User != nil {
		return errors.New("wazuh: package metadata is read from https://" + packagesHost + " only, on every hop")
	}
	return nil
}

// pinRedirects follows a redirect only to packagesHost over https,
// then asks next.
func pinRedirects(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(r *http.Request, via []*http.Request) error {
		if err := packagesHop(r.URL); err != nil {
			return err
		}
		if next == nil {
			return nil
		}
		return next(r, via)
	}
}

// maxHandFile bounds the hand-named list.
const maxHandFile = 64 << 10

// fetch reads a file of packages.wazuh.com through the guard, at most max
// bytes, over https on every hop: a redirect to another scheme or host
// is refused.
func (s *Service) fetch(ctx context.Context, rawURL string, max int64) ([]byte, error) {
	if s.fetchPackageFile != nil {
		return s.fetchPackageFile(ctx, rawURL, max)
	}
	if u, err := url.Parse(rawURL); err != nil || packagesHop(u) != nil {
		return nil, errors.New("wazuh: package metadata is read from https://" + packagesHost + " only")
	}
	if _, err := s.o.Guard().CheckURL(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	client := s.o.Guard().HTTPClient(30 * time.Second)
	client.CheckRedirect = pinRedirects(client.CheckRedirect)
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Request.URL.Scheme != "https" || res.Request.URL.Hostname() != packagesHost {
		return nil, fmt.Errorf("wazuh: %s answered %d", rawURL, res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > max {
		return nil, fmt.Errorf("wazuh: %s is larger than expected", rawURL)
	}
	return body, nil
}

// packageSizeOf is the size Wazuh answers for a package's HEAD request,
// over https to packagesHost on every hop; 0 when it can't be read. The
// size only bounds the device's download: the hash is the check.
func (s *Service) packageSizeOf(ctx context.Context, rawURL string) int64 {
	if s.packageSize != nil || s.fetchPackageFile != nil {
		if s.packageSize == nil {
			return 0
		}
		n, err := s.packageSize(ctx, rawURL)
		if err != nil {
			return 0
		}
		return sizeWithinLimit(n)
	}
	if u, err := url.Parse(rawURL); err != nil || packagesHop(u) != nil {
		return 0
	}
	if _, err := s.o.Guard().CheckURL(rawURL); err != nil {
		return 0
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return 0
	}
	client := s.o.Guard().HTTPClient(30 * time.Second)
	client.CheckRedirect = pinRedirects(client.CheckRedirect)
	res, err := client.Do(req)
	if err != nil {
		return 0
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Request.URL.Scheme != "https" || res.Request.URL.Hostname() != packagesHost || res.ContentLength <= 0 {
		return 0
	}
	return sizeWithinLimit(res.ContentLength)
}

// maxPackageSize is the largest package the client downloads (200 MiB):
// it refuses a job that names a larger size, so a larger one Wazuh
// answers is left out and the client keeps its own limit.
const maxPackageSize = 200 << 20

func sizeWithinLimit(n int64) int64 {
	if n <= 0 || n > maxPackageSize {
		return 0
	}
	return n
}

// readChecksum reads "<sha512>  <file>" of Wazuh's checksum file.
func (s *Service) readChecksum(ctx context.Context, v Version, file string) string {
	body, err := s.fetch(ctx, packagesBase+"checksums/wazuh/"+v.String()+"/"+file+".sha512", maxChecksumFile)
	if err != nil {
		return ""
	}
	return checksumOf(body, file)
}

// checksumOf reads a checksum file of one line for file: one hash and
// one name, the name's last part (after a slash or a backslash) exactly
// file. Wazuh writes the MSI's name with a path ("dist/…", "/tmp/…").
func checksumOf(body []byte, file string) string {
	fields := strings.Fields(string(body))
	if len(fields) != 2 {
		return ""
	}
	name := strings.TrimPrefix(fields[1], "*")
	if name[strings.LastIndexAny(name, `/\`)+1:] != file {
		return ""
	}
	hash := strings.ToLower(fields[0])
	if !sha512Pattern.MatchString(hash) {
		return ""
	}
	return hash
}

type aptEntry struct {
	sha512 string
	size   int64
}

// readAptIndex reads the wazuh-agent stanzas of Wazuh's apt index for one
// architecture, by file name.
func (s *Service) readAptIndex(ctx context.Context, arch string) map[string]aptEntry {
	body, err := s.fetch(ctx, packagesBase+"apt/dists/stable/main/binary-"+arch+"/Packages.gz", maxAptIndex)
	if err != nil {
		return nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	text, err := io.ReadAll(io.LimitReader(zr, maxAptIndexText))
	if err != nil {
		return nil
	}
	return aptIndexOf(text)
}

// aptIndexOf reads the stanzas of package wazuh-agent of an apt index:
// the SHA-512 and size by the file name of their Filename.
func aptIndexOf(text []byte) map[string]aptEntry {
	out := map[string]aptEntry{}
	sc := bufio.NewScanner(bytes.NewReader(text))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var pkg, filename, hash string
	var size int64
	flush := func() {
		if pkg == "wazuh-agent" && filename != "" && sha512Pattern.MatchString(hash) {
			name := filename[strings.LastIndex(filename, "/")+1:]
			if _, dup := out[name]; dup {
				// Two stanzas for one file: neither is trusted
				out[name] = aptEntry{}
			} else {
				out[name] = aptEntry{sha512: hash, size: size}
			}
		}
		pkg, filename, hash, size = "", "", "", 0
	}
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "Package":
			pkg = value
		case "Filename":
			filename = value
		case "SHA512":
			hash = strings.ToLower(value)
		case "Size":
			_, _ = fmt.Sscan(value, &size)
		}
	}
	flush()
	for name, e := range out {
		if e.sha512 == "" {
			delete(out, name)
		}
	}
	return out
}
