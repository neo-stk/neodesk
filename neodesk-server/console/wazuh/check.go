package wazuh

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The stages of a test, in their order. A permission and an index pattern
// stage appear once per permission and pattern, Subject naming which.
const (
	StageAPIReachable     = "api.reachable"
	StageAPITLS           = "api.tls"
	StageAPILogin         = "api.login"
	StageAPIVersion       = "api.version"
	StageAPIPermission    = "api.permission"
	StageAPIRoleScope     = "api.role_scope"
	StageIndexerReachable = "indexer.reachable"
	StageIndexerTLS       = "indexer.tls"
	StageIndexerLogin     = "indexer.login"
	StageIndexerHealth    = "indexer.health"
	StageIndexerIndex     = "indexer.index"
)

// States of a stage.
const (
	StateOK      = "ok"
	StateFailed  = "failed"
	StateWarning = "warning"
	// StateSkipped: an earlier stage failed, or the stage does not apply
	// to this server; Message says which.
	StateSkipped = "skipped"
)

// Stage is one step of a test and how it went.
type Stage struct {
	ID      string `json:"id"`
	Subject string `json:"subject,omitempty"`
	State   string `json:"state"`
	Message string `json:"message"`
}

// TestResult is a connection test: every stage, and what it found. OK
// is true when no stage failed; skipped stages and warnings don't count
// against it.
type TestResult struct {
	stateManager *string
	// certSHA256 is the fingerprint of the API's certificate the test saw.
	certSHA256 string
	OK         bool `json:"ok"`
	// Stored is false when the connection changed or went away while the
	// test ran: the findings were then not kept.
	Stored   bool            `json:"stored"`
	TestedAt httpx.MilliTime `json:"tested_at"`
	Version  string          `json:"version"`
	Hostname string          `json:"hostname"`
	Cluster  Cluster         `json:"cluster"`
	Indexer  *IndexerHealth  `json:"indexer"`
	// Capabilities are empty while the version is not known.
	Capabilities []Capability `json:"capabilities"`
	Stages       []Stage      `json:"stages"`
	// MissingPermissions and UnreadableIndices name what the users lack.
	MissingPermissions []Permission `json:"missing_permissions"`
	UnreadableIndices  []string     `json:"unreadable_indices"`
	// HiddenValues names the values Wazuh gave that NeoDesk doesn't show
	// because they aren't names Wazuh allows: "hostname", "cluster name".
	HiddenValues []string `json:"hidden_values"`
}

func (r *TestResult) add(st Stage) {
	r.Stages = append(r.Stages, st)
	if st.State == StateFailed {
		r.OK = false
	}
}

// Test checks the connection stage by stage, keeps what it found (the
// version, the cluster, the result) with the connection, and answers it.
// It signs in afresh with a token of its own: one Wazuh issued before
// someone changed the user's role can still answer with the old
// permissions. The findings are kept only when the connection is as the
// test found it, so a test of an old address never lands on a new one.
func (s *Service) Test(ctx context.Context, id string) (*TestResult, error) {
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil {
		return nil, err
	}
	client, err := s.privateClient(c)
	if err != nil {
		return nil, err
	}
	res := s.check(ctx, c, client)
	now := s.o.Now()
	res.TestedAt = httpx.MilliTimeOf(now)
	if res.Version != "" {
		c.Version, c.ClusterName, c.DetectedMS = res.Version, res.Cluster.Name, now.UnixMilli()
		c.ManagerHost, c.APICertSHA256 = res.Hostname, res.certSHA256
	}
	c.LastTestMS, c.LastTestOK = now.UnixMilli(), res.OK
	// Signed in under its own login: the connection counts on its manager
	// The identity read in this test counts only with its proof
	c.ProvenMS, c.IndexerProvenMS = 0, 0
	for _, st := range res.Stages {
		if st.ID == StageAPILogin && st.State == StateOK {
			c.ProvenMS = now.UnixMilli()
		}
		if st.ID == StageIndexerLogin && st.State == StateOK {
			c.IndexerProvenMS = now.UnixMilli()
		}
	}
	if c.ProvenMS == 0 {
		c.ManagerHost, c.APICertSHA256 = "", ""
	}
	res.Stored = true
	raw, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	c.LastTest = string(raw)
	err = s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := updateFindings(ctx, tx, c); err != nil {
			return err
		}
		if res.stateManager != nil {
			return s.changeStateManager(ctx, tx, c, *res.stateManager, "")
		}
		return nil
	})
	switch {
	case errors.Is(err, ErrChanged):
		res.Stored = false
	case err != nil:
		return nil, err
	}
	return res, nil
}

func (s *Service) check(ctx context.Context, c *Connection, client Client) *TestResult {
	res := &TestResult{OK: true, Capabilities: []Capability{}, Stages: []Stage{}, MissingPermissions: []Permission{}, UnreadableIndices: []string{},
		HiddenValues: []string{}}
	roots, _ := CertPool(c.CACerts)
	guard := s.o.Guard()

	// The API
	var version Version
	apiUp := s.reach(ctx, res, guard, roots, c.APIURL, StageAPIReachable, StageAPITLS)
	if !apiUp {
		res.add(Stage{ID: StageAPILogin, State: StateSkipped, Message: "Wazuh's API can't be reached."})
	} else if err := client.Login(ctx); err != nil {
		res.add(Stage{ID: StageAPILogin, State: StateFailed, Message: loginMessage(err, c.APIUser)})
		apiUp = false
	} else {
		res.add(Stage{ID: StageAPILogin, State: StateOK, Message: "Signed in as " + c.APIUser + "."})
	}
	if apiUp {
		// The client for the version the server answers now, whatever the
		// last test found
		var info Info
		var err error
		client, info, err = clientAndInfo(ctx, client)
		switch {
		case err != nil:
			res.add(Stage{ID: StageAPIVersion, State: StateFailed, Message: err.Error()})
		case client.Supported(info.Version) != "":
			res.Version = info.Version.String()
			res.add(Stage{ID: StageAPIVersion, State: StateFailed, Message: client.Supported(info.Version)})
		default:
			version = info.Version
			res.Version, res.Hostname, res.Cluster, res.certSHA256 = info.Version.String(), info.Hostname, info.Cluster, info.CertSHA256
			name := stateManagerName(info)
			res.stateManager = &name
			res.HiddenValues = append(res.HiddenValues, info.Hidden...)
			msg := "Wazuh " + info.Version.String()
			if info.Cluster.Running && info.Cluster.Name != "" {
				msg += ", cluster " + info.Cluster.Name
			}
			if warn := client.Untested(info.Version); warn != "" {
				res.add(Stage{ID: StageAPIVersion, State: StateWarning, Message: warn})
			} else {
				res.add(Stage{ID: StageAPIVersion, State: StateOK, Message: msg + "."})
			}
			res.Capabilities = client.Capabilities(version)
		}
	} else {
		res.add(Stage{ID: StageAPIVersion, State: StateSkipped, Message: "The API user could not sign in."})
	}

	roles := client.Roles(version, RoleGroup(c))
	if version.IsZero() {
		for _, p := range roles.API.Permissions {
			res.add(Stage{ID: StageAPIPermission, Subject: p.String(), State: StateSkipped, Message: "The version is not known."})
		}
	} else {
		grants, err := client.OwnPermissions(ctx)
		var wide []string
		for _, p := range roles.API.Permissions {
			if err == nil {
				for _, res := range grants.Wider(p) {
					if w := p.Action + " on " + res; !slices.Contains(wide, w) {
						wide = append(wide, w)
					}
				}
			}
			if err != nil {
				res.add(Stage{ID: StageAPIPermission, Subject: p.String(), State: StateFailed, Message: "The permissions could not be read: " + err.Error()})
				continue
			}
			ok, denied := grants.Check(p)
			// A role NeoDesk's setup made gets what a newer NeoDesk needs
			// from the setup run again
			again := ""
			if c.Owned.API != nil {
				again = " Run the connection's setup again: it adds the permission."
			}
			switch {
			case ok:
				res.add(Stage{ID: StageAPIPermission, Subject: p.String(), State: StateOK, Message: strings.TrimRight(p.Purpose, ".") + "."})
			case len(denied) > 0:
				p.Denied = denied
				res.MissingPermissions = append(res.MissingPermissions, p)
				res.add(Stage{ID: StageAPIPermission, Subject: p.String(), State: StateFailed,
					Message: "The role of " + c.APIUser + " denies " + p.Action + " on " + strings.Join(denied, ", ") +
						": NeoDesk needs it on " + p.Resource + " to " + lowerFirst(strings.TrimRight(p.Purpose, ".")) + "." + again})
			default:
				res.MissingPermissions = append(res.MissingPermissions, p)
				res.add(Stage{ID: StageAPIPermission, Subject: p.String(), State: StateFailed,
					Message: "The role of " + c.APIUser + " lacks " + p.Action + " on " + p.Resource + ": NeoDesk needs it to " + lowerFirst(strings.TrimRight(p.Purpose, ".")) + "." + again})
			}
		}
		// A role wider than the one NeoDesk needs: the one of an older
		// setup, or one made by hand
		switch {
		case err != nil:
			res.add(Stage{ID: StageAPIRoleScope, State: StateSkipped, Message: "The permissions could not be read."})
		case len(wide) > 0:
			res.add(Stage{ID: StageAPIRoleScope, State: StateWarning,
				Message: "The role of " + c.APIUser + " allows more than NeoDesk needs: " + strings.Join(wide, ", ") +
					". NeoDesk needs these only on its own files; run the setup again to narrow the role, or narrow it by hand."})
		default:
			res.add(Stage{ID: StageAPIRoleScope, State: StateOK, Message: "The role allows NeoDesk's file actions only on its own files."})
		}
	}

	// The indexer
	if c.IndexerURL == "" {
		for _, id := range []string{StageIndexerReachable, StageIndexerTLS, StageIndexerLogin, StageIndexerHealth} {
			res.add(Stage{ID: id, State: StateSkipped, Message: "The connection has no indexer address."})
		}
		for _, p := range roles.Indexer.Indices {
			res.add(Stage{ID: StageIndexerIndex, Subject: p.Pattern, State: StateSkipped, Message: "The connection has no indexer address."})
		}
		return res
	}
	up := s.reach(ctx, res, guard, roots, c.IndexerURL, StageIndexerReachable, StageIndexerTLS)
	if !up {
		res.add(Stage{ID: StageIndexerLogin, State: StateSkipped, Message: "Wazuh's indexer can't be reached."})
	} else if _, err := client.IndexerLogin(ctx); errors.Is(err, ErrNotInWazuh5) {
		// The version stage said why; nothing more of the indexer is
		// tried on a version NeoDesk doesn't support
		for _, id := range []string{StageIndexerLogin, StageIndexerHealth} {
			res.add(Stage{ID: id, State: StateSkipped, Message: "NeoDesk doesn't support this version of Wazuh."})
		}
		return res
	} else if err != nil {
		res.add(Stage{ID: StageIndexerLogin, State: StateFailed, Message: loginMessage(err, c.IndexerUser)})
		up = false
	} else {
		res.add(Stage{ID: StageIndexerLogin, State: StateOK, Message: "Signed in as " + c.IndexerUser + "."})
	}
	if up {
		h, err := client.IndexerHealth(ctx)
		switch {
		case err != nil && Denied(err):
			res.add(Stage{ID: StageIndexerHealth, State: StateFailed, Message: "The role of " + c.IndexerUser + " lacks a cluster permission of " +
				strings.Join(roles.Indexer.Cluster, ", ") + ": " + err.Error()})
		case err != nil:
			res.add(Stage{ID: StageIndexerHealth, State: StateFailed, Message: err.Error()})
		case h.Status == "red":
			res.Indexer = &h
			res.add(Stage{ID: StageIndexerHealth, State: StateFailed, Message: "The indexer cluster is red: some data can't be read."})
		case h.Status == "yellow":
			res.Indexer = &h
			res.add(Stage{ID: StageIndexerHealth, State: StateWarning, Message: "The indexer cluster is yellow: every index can be read, some have no replica."})
		case h.Status == "":
			res.Indexer = &h
			res.add(Stage{ID: StageIndexerHealth, State: StateWarning, Message: "The indexer answered with a health NeoDesk doesn't know."})
		default:
			res.Indexer = &h
			res.add(Stage{ID: StageIndexerHealth, State: StateOK, Message: fmt.Sprintf("The indexer cluster is %s, %s.", h.Status, englishCount(h.Nodes, "node", "nodes"))})
		}
	} else {
		res.add(Stage{ID: StageIndexerHealth, State: StateSkipped, Message: "The indexer user could not sign in."})
	}
	for _, p := range roles.Indexer.Indices {
		if !up {
			res.add(Stage{ID: StageIndexerIndex, Subject: p.Pattern, State: StateSkipped, Message: "The indexer user could not sign in."})
			continue
		}
		if ok, why := client.PatternAvailable(p, version); !ok {
			res.add(Stage{ID: StageIndexerIndex, Subject: p.Pattern, State: StateSkipped, Message: why})
			continue
		}
		acc, err := client.ReadIndex(ctx, p)
		switch {
		case err != nil:
			res.add(Stage{ID: StageIndexerIndex, Subject: p.Pattern, State: StateFailed, Message: err.Error()})
		case !acc.Readable:
			res.UnreadableIndices = append(res.UnreadableIndices, p.Pattern)
			res.add(Stage{ID: StageIndexerIndex, Subject: p.Pattern, State: StateFailed,
				Message: "The role of " + c.IndexerUser + " can't read " + p.Pattern + ": NeoDesk reads " + strings.ToLower(p.Purpose) + " there."})
		case acc.Incomplete:
			res.add(Stage{ID: StageIndexerIndex, Subject: p.Pattern, State: StateWarning,
				Message: "The search over " + p.Pattern + " was incomplete (timed out or shards failed): read works on part of the indices that exist today."})
		case !acc.Indices:
			res.add(Stage{ID: StageIndexerIndex, Subject: p.Pattern, State: StateWarning,
				Message: "Nothing to read yet: no index of " + p.Pattern + " exists."})
		default:
			res.add(Stage{ID: StageIndexerIndex, Subject: p.Pattern, State: StateOK,
				Message: fmt.Sprintf("Read works on the indices of %s that exist today (%s).", p.Pattern, englishCount(acc.Documents, "document", "documents"))})
		}
	}
	return res
}

// englishCount is a count with its noun in English, "1 node", "3 nodes",
// for the messages that stay in the server's English.
func englishCount[N ~int | ~int64](count N, one, other string) string {
	if count == 1 {
		return fmt.Sprintf("%d %s", count, one)
	}
	return fmt.Sprintf("%d %s", count, other)
}

// filesSentence fills format with a count of files and the words that
// refer back to them, one or other by the count.
func filesSentence(format string, count int, one, other string) string {
	if count == 1 {
		return fmt.Sprintf(format, englishCount(count, "file", "files"), one)
	}
	return fmt.Sprintf(format, englishCount(count, "file", "files"), other)
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func loginMessage(err error, user string) string {
	var re *RequestError
	if errors.As(err, &re) && re.Status == 401 {
		return "Wrong user or password for " + user + "."
	}
	return err.Error()
}

// reach adds the stages of a target's address: a connection through the
// guard, then a TLS handshake checked against the connection's CA
// certificates. It reports whether both went through.
func (s *Service) reach(ctx context.Context, res *TestResult, guard *integrations.Guard, roots *x509.CertPool, raw, reachID, tlsID string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		res.add(Stage{ID: reachID, State: StateFailed, Message: "The address is not valid."})
		res.add(Stage{ID: tlsID, State: StateSkipped, Message: "The address is not valid."})
		return false
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	addr := net.JoinHostPort(u.Hostname(), port)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := guard.DialContext(ctx, "tcp", addr, 10*time.Second)
	if err != nil {
		res.add(Stage{ID: reachID, State: StateFailed, Message: "No connection to " + addr + ": " + plainNetError(err)})
		res.add(Stage{ID: tlsID, State: StateSkipped, Message: "No connection."})
		return false
	}
	defer conn.Close()
	res.add(Stage{ID: reachID, State: StateOK, Message: "Connected to " + addr + "."})
	tc := tls.Client(conn, &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: u.Hostname()})
	if err := tc.HandshakeContext(ctx); err != nil {
		res.add(Stage{ID: tlsID, State: StateFailed, Message: tlsMessage(err, u.Hostname(), roots != nil)})
		return false
	}
	// Nothing of the certificate's own text: its names are the peer's
	res.add(Stage{ID: tlsID, State: StateOK, Message: "The certificate is trusted for " + u.Hostname() + "."})
	return true
}

func tlsMessage(err error, host string, ownCA bool) string {
	switch plain := plainNetError(err); plain {
	case "the certificate is not trusted":
		if ownCA {
			return "The certificate is not signed by the connection's CA certificates."
		}
		return "The certificate is not signed by a CA the server trusts: add Wazuh's root CA (root-ca.pem) to the connection's CA certificates."
	case "the certificate is for another name":
		return "The certificate is not for " + host + "."
	default:
		return "The TLS handshake failed: " + plain + "."
	}
}
