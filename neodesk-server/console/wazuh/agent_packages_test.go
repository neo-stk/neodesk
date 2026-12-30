package wazuh

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// testHash is a stand-in SHA-512 per file name.
func testHash(file string) string {
	sum := sha512.Sum512([]byte(file))
	return hex.EncodeToString(sum[:])
}

func gzipped(text string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(text))
	_ = w.Close()
	return b.Bytes()
}

// aptIndexFor is an apt index with the stanzas of three versions of the
// agent and another package, for the architecture in url.
func aptIndexFor(url string) string {
	arch := "amd64"
	if strings.Contains(url, "binary-arm64") {
		arch = "arm64"
	}
	var b strings.Builder
	for _, v := range []string{"4.10.5", "4.13.1", "4.14.11"} {
		file := "wazuh-agent_" + v + "-1_" + arch + ".deb"
		b.WriteString("Package: wazuh-agent\nVersion: " + v + "-1\nArchitecture: " + arch + "\nFilename: pool/main/w/wazuh-agent/" + file +
			"\nSize: 13673850\nSHA256: 00\nSHA512: " + testHash(file) + "\nDescription: x\n\n")
	}
	b.WriteString("Package: wazuh-manager\nFilename: pool/main/w/wazuh-manager/wazuh-manager_4.14.11-1_" + arch + ".deb\nSHA512: " +
		testHash("manager") + "\n")
	return b.String()
}

// The package list names each package with the hash the server read:
// MSI and rpm from Wazuh's checksum files, deb from the apt index, which
// wins over a checksum file that disagrees (Wazuh's 4.10.5 deb, measured
// 2026-12-06). A package whose hash can't be read is left out; a list is
// read once a day.
func TestAgentPackagesCarryTheHashTheServerRead(t *testing.T) {
	s := testService(t, nil)
	var fetches atomic.Int32
	stale := strings.Repeat("0", 128) + "  wazuh-agent_4.13.1-1_amd64.deb"
	inner := fakePackageFiles(map[string]string{
		"4.13.1/wazuh-agent_4.13.1-1_amd64.deb.sha512":   stale,
		"4.13.1/wazuh-agent-4.13.1-1.aarch64.rpm.sha512": "",
		"4.13.1/wazuh-agent-4.13.1-1.x86_64.rpm.sha512":  testHash("wazuh-agent-4.13.1-1.x86_64.rpm") + "  some-other-file.rpm",
	})
	s.fetchPackageFile = func(ctx context.Context, url string, max int64) ([]byte, error) {
		fetches.Add(1)
		if !strings.HasPrefix(url, packagesBase) {
			t.Errorf("fetched %s", url)
		}
		return inner(ctx, url, max)
	}
	ctx := t.Context()
	linux, err := s.AgentPackages(ctx, Version{4, 13, 1}, "linux")
	if err != nil {
		t.Fatal(err)
	}
	byFile := map[string]AgentPackage{}
	for _, p := range linux {
		byFile[p.URL[strings.LastIndex(p.URL, "/")+1:]] = p
	}
	deb := byFile["wazuh-agent_4.13.1-1_amd64.deb"]
	if deb.SHA512 != testHash("wazuh-agent_4.13.1-1_amd64.deb") || deb.Size != 13673850 || deb.Arch != "x86_64" ||
		deb.URL != packagesBase+"apt/pool/main/w/wazuh-agent/wazuh-agent_4.13.1-1_amd64.deb" {
		t.Errorf("deb %+v", deb)
	}
	if p := byFile["wazuh-agent_4.13.1-1_arm64.deb"]; p.Arch != "aarch64" || p.SHA512 != testHash("wazuh-agent_4.13.1-1_arm64.deb") {
		t.Errorf("arm64 deb %+v", p)
	}
	if _, ok := byFile["wazuh-agent-4.13.1-1.aarch64.rpm"]; ok {
		t.Error("a package without a checksum is named")
	}
	if _, ok := byFile["wazuh-agent-4.13.1-1.x86_64.rpm"]; ok {
		t.Error("a checksum file for another file is taken")
	}
	if len(linux) != 2 {
		t.Errorf("%d linux packages", len(linux))
	}
	win, err := s.AgentPackages(ctx, Version{4, 13, 1}, "windows")
	if err != nil || len(win) != 1 || win[0].Format != "msi" || win[0].Arch != "any" || win[0].SHA512 != testHash("wazuh-agent-4.13.1-1.msi") {
		t.Fatalf("windows %+v %v", win, err)
	}
	before := fetches.Load()
	if _, err := s.AgentPackages(ctx, Version{4, 13, 1}, "linux"); err != nil || fetches.Load() != before {
		t.Errorf("the list was read again (%d fetches)", fetches.Load()-before)
	}
	// macOS has its pkg for both architectures (the table carries it
	// before any client runs the job there), except for 4.10.5, whose
	// checksum files don't match Wazuh's files
	mac, err := s.AgentPackages(ctx, Version{4, 14, 11}, "macos")
	if err != nil || len(mac) != 2 || mac[0].Format != "pkg" || mac[0].Arch != "x86_64" || mac[1].Arch != "aarch64" ||
		mac[0].URL != packagesBase+"macos/wazuh-agent-4.14.11-1.intel64.pkg" || mac[1].SHA512 != testHash("wazuh-agent-4.14.11-1.arm64.pkg") {
		t.Errorf("macos %+v %v", mac, err)
	}
	if mac, err := s.AgentPackages(ctx, Version{4, 10, 5}, "macos"); !errors.Is(err, ErrNoAgentPackage) {
		t.Errorf("macos 4.10.5 %+v %v", mac, err)
	}
	// Neither do those of its rpm packages; its deb is in the apt index
	old, err := s.AgentPackages(ctx, Version{4, 10, 5}, "linux")
	if err != nil || len(old) != 2 || old[0].Format != "deb" || old[1].Format != "deb" {
		t.Errorf("linux 4.10.5 %+v %v", old, err)
	}
	if _, err := s.AgentPackages(ctx, Version{4, 10, 5}, "freebsd"); !errors.Is(err, ErrNoAgentPackage) {
		t.Errorf("freebsd: %v", err)
	}
}

// A package whose checksum couldn't be read once is there a few minutes
// later; a complete list is kept for the day.
func TestAMissingAgentPackageIsReadAgain(t *testing.T) {
	s := testService(t, nil)
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	s.o.Now = clk.now
	whole, fetches, down := fakePackageFiles(nil), 0, true
	s.fetchPackageFile = func(ctx context.Context, url string, max int64) ([]byte, error) {
		fetches++
		if down && strings.HasSuffix(url, ".msi.sha512") {
			return nil, errors.New("timeout")
		}
		return whole(ctx, url, max)
	}
	v := Version{4, 14, 11}
	if _, err := s.AgentPackages(t.Context(), v, "windows"); !errors.Is(err, ErrNoAgentPackage) {
		t.Fatalf("without the checksum: %v", err)
	}
	down = false
	clk.add(shortPackagesTTL)
	if win, err := s.AgentPackages(t.Context(), v, "windows"); err != nil || len(win) != 1 {
		t.Fatalf("the next read: %+v %v", win, err)
	}
	before := fetches
	clk.add(packagesTTL - time.Minute)
	if _, err := s.AgentPackages(t.Context(), v, "windows"); err != nil || fetches != before {
		t.Errorf("a complete list was read again: %d fetches, %v", fetches-before, err)
	}
}

// A server without a way to packages.wazuh.com names its packages by
// hand; every entry is checked, and then nothing is read from Wazuh.
func TestHandNamedAgentPackages(t *testing.T) {
	s := testService(t, nil)
	s.o.DataDir = t.TempDir()
	s.fetchPackageFile = func(ctx context.Context, url string, max int64) ([]byte, error) {
		t.Errorf("fetched %s", url)
		return nil, errors.New("offline")
	}
	write := func(body string) {
		if err := os.MkdirAll(filepath.Join(s.o.DataDir, "wazuh"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.o.DataDir, "wazuh", HandPackagesFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hash := strings.Repeat("AB", 64)
	write(`[{"os":"linux","arch":"x86_64","format":"deb","version":"4.14.11","url":"https://mirror.lan/a.deb","sha512":"` + hash + `"}]`)
	list, err := s.AgentPackages(t.Context(), Version{4, 14, 11}, "linux")
	if err != nil || len(list) != 1 || list[0].SHA512 != strings.ToLower(hash) || list[0].URL != "https://mirror.lan/a.deb" {
		t.Fatalf("%+v %v", list, err)
	}
	for _, bad := range []string{
		`[{"os":"linux","arch":"x86_64","format":"deb","version":"4.14.11","url":"http://mirror.lan/a.deb","sha512":"` + hash + `"}]`,
		`[{"os":"linux","arch":"x86_64","format":"deb","version":"4.14.11","url":"https://mirror.lan/a.deb","sha512":"abc"}]`,
		`[{"os":"linux","arch":"x86_64","format":"exe","version":"4.14.11","url":"https://mirror.lan/a.deb","sha512":"` + hash + `"}]`,
		`{"not":"a list"}`,
	} {
		write(bad)
		if _, err := s.AgentPackages(t.Context(), Version{4, 14, 11}, "linux"); err == nil {
			t.Errorf("taken: %s", bad)
		}
	}
}

// Wazuh's registration answer is checked before NeoDesk keeps the key:
// the line must name the agent asked for, and nothing of it reaches the
// error.
func TestRegistrationLineIsChecked(t *testing.T) {
	key := strings.Repeat("9f", 32)
	enc := func(line string) string { return base64Std(line) }
	if r, err := registrationOf("017", "pc-1", enc("017 pc-1 any "+key)); err != nil || r.Key != key || r.ID != "017" {
		t.Fatalf("%+v %v", r, err)
	}
	for _, line := range []string{"018 pc-1 any " + key, "017 pc-2 any " + key, "017 pc-1 any " + key[:62], "017 pc-1 " + key, "garbage"} {
		_, err := registrationOf("017", "pc-1", enc(line))
		if err == nil {
			t.Errorf("taken: %q", line)
		} else if strings.Contains(err.Error(), key[:16]) {
			t.Errorf("the key is in the error %q", err)
		}
	}
	if _, err := registrationOf("017", "pc-1", "%%%"); err == nil {
		t.Error("not base64 is taken")
	}
}

func base64Std(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// Wazuh's metadata is read over https from packages.wazuh.com only, on
// every hop: a first request elsewhere and a redirect elsewhere are
// refused before anything is read.
func TestPackageMetadataStaysOnWazuhsHost(t *testing.T) {
	for _, raw := range []string{
		"https://packages.wazuh.com/4.x/checksums/wazuh/4.14.11/x.sha512",
		"https://packages.wazuh.com:443/4.x/a",
	} {
		u, _ := url.Parse(raw)
		if err := packagesHop(u); err != nil {
			t.Errorf("%s refused: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"http://packages.wazuh.com/4.x/a", "https://packages.wazuh.com.evil.example/4.x/a", "https://mirror.lan/4.x/a",
		"https://packages.wazuh.com:8443/4.x/a", "https://user@packages.wazuh.com/4.x/a",
	} {
		u, _ := url.Parse(raw)
		if err := packagesHop(u); err == nil {
			t.Errorf("%s taken", raw)
		}
	}
	asked := 0
	check := pinRedirects(func(*http.Request, []*http.Request) error { asked++; return nil })
	for raw, ok := range map[string]bool{
		"https://packages.wazuh.com/4.x/b": true, "http://packages.wazuh.com/4.x/b": false, "https://mirror.lan/4.x/b": false,
	} {
		r, _ := http.NewRequest(http.MethodGet, raw, nil)
		if err := check(r, nil); (err == nil) != ok {
			t.Errorf("redirect to %s: %v", raw, err)
		}
	}
	if asked != 1 {
		t.Errorf("the guard's own redirect check ran %d times, want 1", asked)
	}
}

// The hand-written list is read only as a small regular file with one
// link that the server's own account alone can write.
func TestHandListMustBeTheServersOwn(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.json")
	if err := os.WriteFile(good, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readHandFile(good, 100); err != nil {
		t.Fatalf("a good file: %v", err)
	}
	wide := filepath.Join(dir, "wide.json")
	_ = os.WriteFile(wide, []byte("[]"), 0o600)
	_ = os.Chmod(wide, 0o666)
	target := filepath.Join(dir, "target.json")
	_ = os.WriteFile(target, []byte("[]"), 0o600)
	link := filepath.Join(dir, "link.json")
	_ = os.Symlink(target, link)
	hard := filepath.Join(dir, "hard.json")
	_ = os.Link(good, hard)
	big := filepath.Join(dir, "big.json")
	_ = os.WriteFile(big, make([]byte, 200), 0o600)
	fifo := filepath.Join(dir, "fifo.json")
	_ = syscall.Mkfifo(fifo, 0o600)
	for name, path := range map[string]string{"writable by others": wide, "a link": link, "two links": hard, "too large": big, "a FIFO": fifo} {
		if _, err := readHandFile(path, 100); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}

// recordedChecksums are Wazuh's checksum files of 4.14.11 and 4.10.5 as
// packages.wazuh.com served them on 2026-12-08 (the lines' text, without
// the final line break). The deb, rpm and 4.14.11 pkg files name the
// package itself, the MSI files a path ("dist/…" for 4.14.11, "/tmp/…"
// for 4.10.5), the 4.10.5 pkg files a build machine's path; those two
// pkg hashes don't match the files Wazuh serves (unmatchedPackages). The
// two MSI hashes matched the MSIs downloaded the same day.
var recordedChecksums = map[string]string{
	"wazuh-agent-4.10.5-1.aarch64.rpm":  "a55112d1f8f1506713e01c7bef7af47d974331435bfb91592917313372a14061ae8ea3dc821bea0922ed0acab20fed2ed5ab12cb055963c121f3fc6b1925c938  wazuh-agent-4.10.5-1.aarch64.rpm",
	"wazuh-agent-4.10.5-1.arm64.pkg":    "1e4aa800d63e9e2f498367365912f03786ac47566a546fa0a7694886839a63300f16f7acc1cb41d6036a22ac513b7f430af54622dae60afc62fa7cbe188f984a  /Users/vagrant/wazuh/packages/macos/output/wazuh-agent-4.10.5-1.arm64.pkg",
	"wazuh-agent-4.10.5-1.intel64.pkg":  "3e7747fe7634a5c26034e96038ff867366bf28ee757a2f6ebd898872d1a62555a18c2a2f3fb88d5613afac08fa212fd43f1b269b43979b028635194bee08bbf6  /Users/vagrant/wazuh/packages/macos/output/wazuh-agent-4.10.5-1.intel64.pkg",
	"wazuh-agent-4.10.5-1.msi":          "e91adf2a0b3d2801f0fc9f61bc01fb342cace5a03598a9e2ed82f0bed3fed044e411e5214ac05d7ede7fd544cdb2a53a3520ba88ad210a14bb6ba8e3b7c6a215  /tmp/wazuh-agent-4.10.5-1.msi",
	"wazuh-agent-4.10.5-1.x86_64.rpm":   "b0d1983109b2df3609fa24833551bfe52d2651f5efb3968571d115b67b58d11e604b1715ebc2f04ba5f29f34608e07f81b609883b89fa711d1503766773ddbc8  wazuh-agent-4.10.5-1.x86_64.rpm",
	"wazuh-agent-4.14.11-1.aarch64.rpm": "2999a4e0f83269ed1f8ffd2e912cae5cccc97a0bf262edb4692c89ad731dc76cdcf5109849aed0054aab4dd1959ec6f9a80587c76e5c7943cffa9ebb39fb711d  wazuh-agent-4.14.11-1.aarch64.rpm",
	"wazuh-agent-4.14.11-1.arm64.pkg":   "39cc2478ea1423b6d7d0935d945d661d6326a3cba72491ef17b7804ce084d376478c6270d2feb3f59002f9212e25e5828df46d8d611ab969ae3ca75259a30e66  wazuh-agent-4.14.11-1.arm64.pkg",
	"wazuh-agent-4.14.11-1.intel64.pkg": "fd62e3af5a2b6cc710b4846a4e257790c60f2fb9ba2f09877cf2d66d6b48cbc783c0d86bfa1ab1ee4d3671bec86b19834fb4475988b716b37db0b5b30f885649  wazuh-agent-4.14.11-1.intel64.pkg",
	"wazuh-agent-4.14.11-1.msi":         "ef7416efc09b01267a9fbccb40b64512c57743aa1f7d41800148f61778b2c2757b44fbcc6ee8fe4ab1a4cb32a8fd31712f825f08b62d61ca56e490542072609e  dist/wazuh-agent-4.14.11-1.msi",
	"wazuh-agent-4.14.11-1.x86_64.rpm":  "7c7b4038ffce2b5b75c0623f4d9ac79eeaba5647f455939d20a2822fe9d22dcda88640e20cb046384aad8838cf8bfa4fc1f00f76922fdbf70cd201c9daf200a9  wazuh-agent-4.14.11-1.x86_64.rpm",
	"wazuh-agent_4.10.5-1_amd64.deb":    "d13535245876ad93f73bd8361befb29a3cd2ab5538e8a2e4b54195cf5a3d2c0e50b5f1d79953fdc1f05111c46d304518626fc22756cd7e90186b1b8b0d730519  wazuh-agent_4.10.5-1_amd64.deb",
	"wazuh-agent_4.10.5-1_arm64.deb":    "5bf9a7b172dc3228db68b77f9a5c166659d4ddec4aeada3f968c25148e4b7654a0391f63deef69243884f6e12f1f63e353513e5804e5d7b750313e0d10509a8b  wazuh-agent_4.10.5-1_arm64.deb",
	"wazuh-agent_4.14.11-1_amd64.deb":   "be316bf792cf03c5af52d82b989d73771c47d3aab3e847bd97d5bfe65903fb3d510d5959348d69a3d23ab8e648161c716dd07e1d261856538315918e8e370ca6  wazuh-agent_4.14.11-1_amd64.deb",
	"wazuh-agent_4.14.11-1_arm64.deb":   "4e22844696a1269cbbee20c2c322cf7ed68874dd3460add77afbdd2767be722f6c47ed6d0996cf6d1a925d4b0b6e1adf3d1df52ede63ffabc62402b1b9c50f67  wazuh-agent_4.14.11-1_arm64.deb",
}

// recordedMSISizes are the MSIs' sizes in bytes, as Wazuh answered them.
var recordedMSISizes = map[string]int64{"4.14.11": 6111232, "4.10.5": 5750784}

// Wazuh's checksum file names the MSI with a path, so the table compares
// the name's last part: a Windows device of either version gets the MSI
// with its hash and size. A checksum file naming another file, or the
// package's name with more after it, names nothing.
func TestTheTableNamesTheMSIOfWazuhsChecksumFiles(t *testing.T) {
	for _, version := range []Version{{4, 14, 11}, {4, 10, 5}} {
		t.Run(version.String(), func(t *testing.T) {
			s := testService(t, nil)
			var sized []string
			s.fetchPackageFile = func(ctx context.Context, url string, max int64) ([]byte, error) {
				file := strings.TrimSuffix(url[strings.LastIndex(url, "/")+1:], ".sha512")
				if line, ok := recordedChecksums[file]; ok && strings.Contains(url, "/checksums/wazuh/") {
					return []byte(line + "\n"), nil
				}
				return nil, errors.New("404")
			}
			s.packageSize = func(ctx context.Context, url string) (int64, error) {
				sized = append(sized, url)
				if strings.HasSuffix(url, ".msi") {
					return recordedMSISizes[version.String()], nil
				}
				return 0, errors.New("404")
			}
			win, err := s.AgentPackages(t.Context(), version, "windows")
			if err != nil {
				t.Fatal(err)
			}
			file := "wazuh-agent-" + version.String() + "-1.msi"
			want := strings.Fields(recordedChecksums[file])[0]
			if len(win) != 1 || win[0].Format != "msi" || win[0].Arch != "any" || win[0].SHA512 != want ||
				win[0].Size != recordedMSISizes[version.String()] || win[0].URL != packagesBase+"windows/"+file {
				t.Fatalf("windows %+v", win)
			}
			if len(sized) == 0 || sized[0] != packagesBase+"windows/"+file {
				t.Errorf("sizes read for %v", sized)
			}
			// The rpm packages come from their checksum files too
			linux, err := s.AgentPackages(t.Context(), version, "linux")
			if err != nil {
				t.Fatal(err)
			}
			rpms := 0
			for _, p := range linux {
				if p.Format == "rpm" {
					rpms++
					if p.SHA512 != strings.Fields(recordedChecksums[p.URL[strings.LastIndex(p.URL, "/")+1:]])[0] {
						t.Errorf("rpm %+v", p)
					}
				}
			}
			// Those of 4.10.5 don't match the files (unmatchedPackages)
			wantRPMs := map[Version]int{{4, 14, 11}: 2, {4, 10, 5}: 0}[version]
			if rpms != wantRPMs {
				t.Errorf("%d rpm packages, want %d", rpms, wantRPMs)
			}
		})
	}
	msi := "wazuh-agent-4.14.11-1.msi"
	hash := strings.Fields(recordedChecksums[msi])[0]
	for _, line := range []string{"dist/" + msi, "/tmp/" + msi, `C:\build\` + msi, msi, "*" + msi} {
		if got := checksumOf([]byte(hash+"  "+line+"\n"), msi); got != hash {
			t.Errorf("%q: %q", line, got)
		}
	}
	for _, line := range []string{"dist/wazuh-agent-4.14.10-1.msi", "dist/" + msi + ".old", "dist/x" + msi, msi + "/x",
		"dist/" + msi + " dist/" + msi, "", "dist/"} {
		if got := checksumOf([]byte(hash+"  "+line+"\n"), msi); got != "" {
			t.Errorf("%q names the MSI", line)
		}
	}
	if got := checksumOf([]byte(hash+"  "+msi+"\n"+hash+"  "+msi+"\n"), msi); got != "" {
		t.Error("two lines name the MSI")
	}
}
