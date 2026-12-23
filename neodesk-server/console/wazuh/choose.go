package wazuh

import "context"

// The client of a Wazuh server is chosen here, and only here, by the
// manager's major version: a v4 for Wazuh 4.x and for a server whose
// version is not known yet, a v5 for Wazuh 5.x. No file but v4.go and
// this one makes a v4 (TestOnlyTheChooserMakesV4), so no caller can walk
// around the choice.

// chooseClient is the client for a manager of version v, on base's
// addresses and users.
func chooseClient(v Version, base *v4) Client {
	if v.Major == wazuh5 {
		return &v5{base: base}
	}
	return base
}

// clientAndInfo reads the API's root once and answers the client for the
// version it names, with what the server says: a 4.x client reads the
// cluster on top, the Wazuh 5 one nothing more. A client of no connection
// of this package (a test's) reads its Info itself. The connection test
// uses it before it trusts what the last test stored.
func clientAndInfo(ctx context.Context, cl Client) (Client, Info, error) {
	base, ok := cl.(*v4)
	if !ok {
		info, err := cl.Info(ctx)
		return cl, info, err
	}
	v, host, err := base.apiVersion(ctx)
	if err != nil {
		return cl, Info{}, err
	}
	chosen := chooseClient(v, base)
	if chosen != Client(base) {
		return chosen, rootInfo(v, host), nil
	}
	info, err := base.infoAfterRoot(ctx, v, host)
	return chosen, info, err
}

// answeredClient reads the version the manager answers now with cl's
// base and answers it with the client for it, and what the root said: the
// version, the host name and the API certificate's fingerprint (the
// manager's identity, shared.go). ok is false for a client of no base (a
// test's), or when the root can't be read.
func answeredClient(ctx context.Context, cl Client) (Client, Info, bool) {
	var base *v4
	switch x := cl.(type) {
	case *v4:
		base = x
	case *v5:
		base = x.base
	}
	if base == nil {
		return cl, Info{}, false
	}
	v, host, err := base.apiVersion(ctx)
	if err != nil {
		return cl, Info{}, false
	}
	info := rootInfo(v, host)
	info.CertSHA256 = base.api.certFingerprint()
	return chooseClient(v, base), info, true
}

// storedVersion is the version the connection's last test found; zero
// when none did.
func storedVersion(c *Connection) Version {
	v, _ := ParseVersion(c.Version)
	return v
}

// newV4 makes the 4.x client on a connection's addresses and users. It is
// the transport of every client: chooseClient decides whether it is also
// the connection's client.
func newV4(api *endpoint, tokens *tokenCache, creds credentials) *v4 {
	return &v4{api: api, tokens: tokens, creds: creds}
}

// newestClient is a client of no connection, for what doesn't depend on
// one: the newest version NeoDesk supports.
func newestClient() Client { return &v4{} }

// clientForVersion is a client of no connection for version v, for what
// depends only on the version.
func clientForVersion(v Version) Client { return chooseClient(v, &v4{}) }

// UnsupportedVersionError is a request refused before anything was sent to
// a Wazuh version NeoDesk doesn't work with.
type UnsupportedVersionError struct {
	// Version is what the manager runs, Min the oldest one NeoDesk works
	// with; TooOld says that Version is older, else it is newer.
	Version, Min Version
	TooOld       bool
	why          string
}

func (e *UnsupportedVersionError) Error() string { return "wazuh: " + e.why }

// versionRefusal is why a client doesn't work with the manager's version,
// nil when it does.
func versionRefusal(cl Client, v Version) error {
	why := cl.Supported(v)
	if why == "" {
		return nil
	}
	return &UnsupportedVersionError{Version: v, Min: v4Min, TooOld: v4Min.AtLeast(v), why: why}
}
