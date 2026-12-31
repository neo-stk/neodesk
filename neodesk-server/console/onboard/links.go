package onboard

import (
	"crypto/ed25519"
	"encoding/base64"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// hostName is a host name of letters, digits and inner hyphens in labels
// joined by dots, in lower case. Links, file names and the shell scripts
// carry it as it is.
var hostName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

// Console is the console's address as a code's links name it: the scheme
// and the host with its port, as people reach the console.
type Console struct {
	// HTTPS is false for a console on plain HTTP, which the pages and the
	// client warn about.
	HTTPS bool
	// Host is the host name or address, without brackets.
	Host string
	// Port is the port, 0 for the scheme's own.
	Port int
}

// ParseConsole reads a base address (https://desk.example.com:8443).
func ParseConsole(base string) (Console, bool) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return Console{}, false
	}
	c := Console{HTTPS: u.Scheme == "https", Host: strings.ToLower(u.Hostname())}
	if net.ParseIP(c.Host) == nil && !hostName.MatchString(c.Host) {
		return Console{}, false
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return Console{}, false
		}
		if !(c.HTTPS && n == 443) && !(!c.HTTPS && n == 80) {
			c.Port = n
		}
	}
	return c, true
}

// Base is the address: https://host[:port], without a slash at the end.
func (c Console) Base() string {
	scheme := "https"
	if !c.HTTPS {
		scheme = "http"
	}
	return scheme + "://" + c.hostPort()
}

func (c Console) hostPort() string {
	host := c.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if c.Port != 0 {
		host += ":" + strconv.Itoa(c.Port)
	}
	return host
}

// JoinLink is the link of a join code: <base>/join/<code>.
func (c Console) JoinLink(code string) string { return c.Base() + "/join/" + Normalize(code) }

// JoinServer is what a command that joins with a link names beside it: the
// server's key for --key and its API address for --api, each "" for none.
type JoinServer struct {
	Key string
	API string
}

// JoinServer is what the commands with a link of this console name: with an http
// link the server's key, and the API address when it is on another host than the
// link. With an https link, or a text that is no key, they name nothing. An API
// address with more than a host and a port is left out.
func (c Console) JoinServer(key, api string) JoinServer {
	raw, err := base64.StdEncoding.DecodeString(key)
	if c.HTTPS || err != nil || len(raw) != ed25519.PublicKeySize || len(key) != base64.StdEncoding.EncodedLen(len(raw)) {
		return JoinServer{}
	}
	at, ok := ParseConsole(api)
	if u, err := url.Parse(strings.TrimSpace(api)); !ok || err != nil || at.Host == c.Host ||
		u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return JoinServer{Key: key}
	}
	return JoinServer{Key: key, API: at.Base()}
}

// SupportLink is the link of a support code: <base>/s/<code>.
func (c Console) SupportLink(code string) string { return c.Base() + "/s/" + Normalize(code) }

// Link is the link of a code of the kind.
func (c Console) Link(kind, code string) string {
	if kind == KindSupport {
		return c.SupportLink(code)
	}
	return c.JoinLink(code)
}

// DeepLink is the link NeoDesk Desktop takes:
// neodesk://join/<host[:port]>/<code>, or support instead of join,
// with ?http=1 for a console on plain HTTP.
func (c Console) DeepLink(kind, code string) string {
	verb := "join"
	if kind == KindSupport {
		verb = "support"
	}
	link := "neodesk://" + verb + "/" + c.hostPort() + "/" + Normalize(code)
	if !c.HTTPS {
		link += "?http=1"
	}
	return link
}

// FileHost is the console as a file name carries it: the host, then
// _<port> when there is one, then _http for plain HTTP
// (desk.example.com, desk.example.com_8443, desk.lan_3375_http). A host
// name never has "_". An IPv6 address has no form there: "".
func (c Console) FileHost() string {
	if net.ParseIP(c.Host) != nil && strings.Contains(c.Host, ":") {
		return ""
	}
	out := c.Host
	if c.Port != 0 {
		out += "_" + strconv.Itoa(c.Port)
	}
	if !c.HTTPS {
		out += "_http"
	}
	return out
}

// FileName is the name a client package is served under for a code:
// NeoDesk-Setup-<host>-<code><ext> for join codes,
// NeoDesk-QuickSupport-<host>-<code><ext> for support codes. Without a
// host form (FileHost) the host part is left out.
func (c Console) FileName(kind, code, ext string) string {
	prefix := "NeoDesk-Setup-"
	if kind == KindSupport {
		prefix = "NeoDesk-QuickSupport-"
	}
	if host := c.FileHost(); host != "" {
		return prefix + host + "-" + Normalize(code) + ext
	}
	return prefix + Normalize(code) + ext
}
